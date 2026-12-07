package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/elgs/gosplitargs"
	"github.com/elgs/gosqlcrud"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/dbconv"
	"go.opentelemetry.io/otel/trace"

	"github.com/elgs/gosqlapi/internal/config"
)

var (
	// ErrDatabaseNotFound is returned when a requested database ID is not configured.
	ErrDatabaseNotFound = errors.New("database not found")
	// ErrRecordNotFound is returned when a CRUD target record does not exist.
	ErrRecordNotFound = errors.New("record not found")
	// ErrMethodNotSupported is returned for unsupported HTTP methods on a table.
	ErrMethodNotSupported = errors.New("method not supported")
	// ErrMissingParameter is returned when a script SQL parameter is missing from the request.
	ErrMissingParameter = errors.New("missing parameter")
	// ErrEmptyScript is returned when a script has neither SQL text nor a file path.
	ErrEmptyScript = errors.New("script is empty")
	// ErrInvalidInput is returned when request parameters (such as order_by or pagination) are invalid.
	ErrInvalidInput = errors.New("invalid input")
)

// Statement represents a single parsed SQL statement within a script.
type Statement struct {
	Label  string
	SQL    string
	Params []string
	Query  bool
	Export bool
}

// ScriptState caches parsed statements for a configured SQL script.
type ScriptState struct {
	Config     *config.ScriptConfig
	Statements []*Statement
	built      bool
	mu         sync.Mutex
}

// NewScriptState creates a ScriptState wrapping a script configuration.
func NewScriptState(cfg *config.ScriptConfig) *ScriptState {
	return &ScriptState{Config: cfg}
}

// StatementsFor returns the compiled SQL statements for the script, compiling
// and caching them on demand (or reloading on every call when devMode is true).
func (s *ScriptState) StatementsFor(db *Database, devMode bool) ([]*Statement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if devMode {
		s.built = false
	}

	if s.built {
		return s.Statements, nil
	}

	sqlText := strings.TrimSpace(s.Config.SQL)
	filePath := strings.TrimSpace(s.Config.Path)
	if sqlText == "" && filePath == "" {
		return nil, ErrEmptyScript
	}

	if filePath != "" {
		// #nosec G304 -- filePath comes from operator-configured script path
		content, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("reading script %q: %w", filePath, err)
		}
		sqlText = string(content)
	}

	stmts, err := db.BuildStatements(sqlText)
	if err != nil {
		return nil, err
	}

	s.Statements = stmts
	s.built = true

	return s.Statements, nil
}

// Database represents a configured SQL database connection.
type Database struct {
	name       string
	driverType string
	url        string
	dbType     gosqlcrud.DbType
	conn       *sql.DB
	tracer     trace.Tracer
	opDuration dbconv.ClientOperationDuration
	mu         sync.Mutex
}

// NewDatabase creates a lazy Database wrapper from configuration.
func NewDatabase(cfg *config.DatabaseConfig) *Database {
	d := &Database{
		driverType: cfg.Type,
		url:        cfg.URL,
	}
	d.configureTelemetry("", nil, nil)
	return d
}

// GetConn opens the database connection on first call and returns it on subsequent calls.
func (d *Database) GetConn() (*sql.DB, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.conn != nil {
		return d.conn, nil
	}

	if envName, ok := strings.CutPrefix(d.driverType, "env:"); ok {
		d.driverType = os.Getenv(envName)
	}
	if envName, ok := strings.CutPrefix(d.url, "env:"); ok {
		d.url = os.Getenv(envName)
	}

	conn, err := sql.Open(d.driverType, d.url)
	if err != nil {
		return nil, fmt.Errorf("opening database (%s): %w", d.driverType, err)
	}

	dbType := gosqlcrud.GetDbType(conn)
	if dbType == gosqlcrud.SQLite && (d.url == ":memory:" || strings.Contains(d.url, "mode=memory")) {
		// In-memory SQLite databases are per-connection unless pooled to a single connection.
		conn.SetMaxOpenConns(1)
	}

	d.conn = conn
	d.dbType = dbType

	return d.conn, nil
}

// DBType returns the detected gosqlcrud database dialect.
func (d *Database) DBType() gosqlcrud.DbType {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dbType
}

// DriverType returns the configured driver name.
func (d *Database) DriverType() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.driverType
}

func (d *Database) connSnapshot() (*sql.DB, gosqlcrud.DbType) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conn, d.dbType
}

// Close closes the underlying *sql.DB if initialized.
func (d *Database) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.conn == nil {
		return nil
	}

	err := d.conn.Close()
	d.conn = nil

	return err
}

// GetLimitClause formats a dialect-appropriate LIMIT/OFFSET clause.
func (d *Database) GetLimitClause(limit, offset int) string {
	switch d.DBType() {
	case gosqlcrud.PostgreSQL, gosqlcrud.MySQL, gosqlcrud.SQLite:
		return fmt.Sprintf("LIMIT %d OFFSET %d", limit, offset)
	case gosqlcrud.SQLServer, gosqlcrud.Oracle:
		return fmt.Sprintf("OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", offset, limit)
	default:
		return ""
	}
}

// BuildStatements splits and parses sqlText into parameterized Statement values.
func (d *Database) BuildStatements(sqlText string) ([]*Statement, error) {
	if _, err := d.GetConn(); err != nil {
		return nil, err
	}

	rawStatements, err := gosplitargs.SplitSQL(sqlText, ";", true)
	if err != nil {
		return nil, fmt.Errorf("splitting SQL statements: %w", err)
	}

	dbType := d.DBType()
	result := make([]*Statement, 0, len(rawStatements))

	for _, raw := range rawStatements {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}

		label, statementSQL := SplitSQLLabel(trimmed)
		if statementSQL == "" {
			continue
		}

		rewrittenSQL, params := ExtractSQLParameters(statementSQL, dbType)
		result = append(result, &Statement{
			Label:  label,
			SQL:    rewrittenSQL,
			Params: params,
			Query:  IsQuery(rewrittenSQL),
			Export: ShouldExport(rewrittenSQL),
		})
	}

	return result, nil
}

// RunTable executes a CRUD operation against a configured table.
func (d *Database) RunTable(ctx context.Context, method string, table *config.TableConfig, dataID string, params map[string]any) (any, error) {
	db, err := d.GetConn()
	if err != nil {
		return nil, err
	}

	dbType := d.DBType()

	switch method {
	case http.MethodGet:
		if dataID == "" {
			return d.queryTableList(ctx, db, dbType, table, params)
		}
		return d.queryTableItem(ctx, db, dbType, table, dataID)

	case http.MethodPost:
		return d.insertTableItem(ctx, db, dbType, table, params)

	case http.MethodPut:
		return d.updateTableItem(ctx, db, dbType, table, dataID, params)

	case http.MethodDelete:
		return d.deleteTableItem(ctx, db, dbType, table, dataID)

	default:
		return nil, fmt.Errorf("%w: %s", ErrMethodNotSupported, method)
	}
}

func (d *Database) insertTableItem(ctx context.Context, db *sql.DB, dbType gosqlcrud.DbType, table *config.TableConfig, params map[string]any) (_ any, err error) {
	qms, keys, values, err := gosqlcrud.MapForSqlInsert(params, dbType)
	if err != nil {
		return nil, fmt.Errorf("building insert statement: %w", err)
	}
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table.Name, keys, qms)
	_, endOp := d.startOp(ctx, "INSERT", table.Name, query)
	defer func() { endOp(err) }()

	return gosqlcrud.Exec(db, query, values...)
}

func (d *Database) updateTableItem(ctx context.Context, db *sql.DB, dbType gosqlcrud.DbType, table *config.TableConfig, dataID string, params map[string]any) (_ any, err error) {
	setClause, values, err := gosqlcrud.MapForSqlUpdate(params, dbType)
	if err != nil {
		return nil, fmt.Errorf("building update statement: %w", err)
	}
	placeholder := gosqlcrud.GetPlaceHolder(len(params), dbType)
	values = append(values, dataID)
	query := fmt.Sprintf("UPDATE %s SET %s WHERE %s=%s", table.Name, setClause, table.PrimaryKey, placeholder)
	_, endOp := d.startOp(ctx, "UPDATE", table.Name, query)
	defer func() { endOp(err) }()

	res, err := gosqlcrud.Exec(db, query, values...)
	if err != nil {
		return nil, err
	}
	if res == nil || res.RowsAffected == 0 {
		return nil, fmt.Errorf("%w: %s", ErrRecordNotFound, dataID)
	}
	return res, nil
}

func (d *Database) deleteTableItem(ctx context.Context, db *sql.DB, dbType gosqlcrud.DbType, table *config.TableConfig, dataID string) (_ any, err error) {
	placeholder := gosqlcrud.GetPlaceHolder(0, dbType)
	query := fmt.Sprintf("DELETE FROM %s WHERE %s=%s", table.Name, table.PrimaryKey, placeholder)
	_, endOp := d.startOp(ctx, "DELETE", table.Name, query)
	defer func() { endOp(err) }()

	res, err := gosqlcrud.Exec(db, query, dataID)
	if err != nil {
		return nil, err
	}
	if res == nil || res.RowsAffected == 0 {
		return nil, fmt.Errorf("%w: %s", ErrRecordNotFound, dataID)
	}
	return res, nil
}

func (d *Database) queryTableItem(ctx context.Context, db *sql.DB, dbType gosqlcrud.DbType, table *config.TableConfig, dataID string) (_ any, err error) {
	placeholder := gosqlcrud.GetPlaceHolder(0, dbType)
	query := fmt.Sprintf("SELECT * FROM %s WHERE %s=%s", table.Name, table.PrimaryKey, placeholder)
	_, endOp := d.startOp(ctx, "SELECT", table.Name, query)
	defer func() { endOp(err) }()

	rows, err := gosqlcrud.QueryToMaps(db, query, dataID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrRecordNotFound, dataID)
	}
	return rows[0], nil
}

func (d *Database) queryTableList(ctx context.Context, db *sql.DB, dbType gosqlcrud.DbType, table *config.TableConfig, params map[string]any) (any, error) {
	pageSize, offset, err := resolvePagination(table, params)
	if err != nil {
		return nil, err
	}

	limitClause := d.GetLimitClause(pageSize, offset)
	orderbyClause, err := d.resolveOrderByClause(table, params, limitClause)
	if err != nil {
		return nil, err
	}

	where, values, err := gosqlcrud.MapForSqlWhere(params, 0, dbType)
	if err != nil {
		return nil, err
	}

	columns := "*"
	if len(table.ExportedColumns) > 0 {
		columns = strings.Join(table.ExportedColumns, ", ")
	}

	q := fmt.Sprintf("SELECT %s FROM %s WHERE 1=1 %s %s %s", columns, table.Name, where, orderbyClause, limitClause)
	data, err := d.execSelectList(ctx, db, table.Name, q, values)
	if err != nil {
		return nil, err
	}

	if !parseBoolParam(params[".show_total"], table.ShowTotal) {
		return data, nil
	}

	total, err := d.queryTotalCount(ctx, db, table.Name, where, values)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"total":     total,
		"page_size": pageSize,
		"offset":    offset,
		"data":      data,
	}, nil
}

func (d *Database) execSelectList(ctx context.Context, db *sql.DB, tableName, query string, values []any) (_ []map[string]any, err error) {
	_, endOp := d.startOp(ctx, "SELECT", tableName, query)
	defer func() { endOp(err) }()

	return gosqlcrud.QueryToMaps(db, query, values...)
}

func resolvePagination(table *config.TableConfig, params map[string]any) (int, int, error) {
	pageSize, err := parseIntParam(params[".page_size"])
	if err != nil {
		return 0, 0, fmt.Errorf("%w: .page_size: %w", ErrInvalidInput, err)
	}
	if pageSize <= 0 {
		pageSize = table.PageSize
	}
	if pageSize <= 0 {
		pageSize = 100
	}

	offset, err := parseIntParam(params[".offset"])
	if err != nil {
		return 0, 0, fmt.Errorf("%w: .offset: %w", ErrInvalidInput, err)
	}
	if offset < 0 {
		offset = 0
	}

	return pageSize, offset, nil
}

func (d *Database) resolveOrderByClause(table *config.TableConfig, params map[string]any, limitClause string) (string, error) {
	orderBy := params[".order_by"]
	if orderBy == nil {
		orderBy = table.OrderBy
	}

	orderbyClause := ""
	if orderBy != nil && orderBy != "" {
		var err error
		orderbyClause, err = BuildOrderBy(fmt.Sprintf("%s", orderBy))
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidInput, err)
		}
	}

	if d.DriverType() == "sqlserver" && orderbyClause == "" && limitClause != "" {
		orderbyClause = "ORDER BY (SELECT NULL)"
	}

	return orderbyClause, nil
}

func (d *Database) queryTotalCount(ctx context.Context, db *sql.DB, tableName, where string, values []any) (_ int, err error) {
	qt := fmt.Sprintf(`SELECT COUNT(*) AS "total" FROM %s WHERE 1=1 %s`, tableName, where)
	_, endOp := d.startOp(ctx, "SELECT", tableName, qt, attribute.String("gosqlapi.operation", "count"))
	defer func() { endOp(err) }()

	totalRows, err := gosqlcrud.QueryToMaps(db, qt, values...)
	if err != nil {
		return 0, err
	}
	if len(totalRows) == 0 {
		return 0, errors.New("failed to get total count")
	}

	return parseIntParam(totalRows[0]["total"])
}

// RunExec executes a slice of script statements inside a single SQL transaction.
func (d *Database) RunExec(ctx context.Context, statements []*Statement, params map[string]any, metaGetter func(string) string) (_ any, err error) {
	txCtx, endTx := d.startOp(ctx, "TRANSACTION", "", "")
	defer func() { endTx(err) }()

	db, err := d.GetConn()
	if err != nil {
		return nil, err
	}

	tx, err := db.BeginTx(txCtx, nil)
	if err != nil {
		return nil, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	exportedResults := make(map[string]any)

	for _, stmt := range statements {
		if stmt.SQL == "" {
			continue
		}

		sqlParams, err := resolveStatementParams(stmt, params, metaGetter)
		if err != nil {
			return nil, err
		}

		result, err := d.execTxStatement(txCtx, tx, stmt, sqlParams)
		if err != nil {
			return nil, err
		}
		if stmt.Export {
			exportedResults[stmt.Label] = result
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing transaction: %w", err)
	}

	return collapseExportedResults(exportedResults), nil
}

func resolveStatementParams(stmt *Statement, params map[string]any, metaGetter func(string) string) ([]any, error) {
	sqlParams := make([]any, 0, len(stmt.Params))
	for _, param := range stmt.Params {
		if metaKey, isMeta := strings.CutPrefix(param, "!"); isMeta {
			var metaVal string
			if metaGetter != nil {
				metaVal = metaGetter(metaKey)
			}
			sqlParams = append(sqlParams, metaVal)
			continue
		}

		val, ok := params[param]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrMissingParameter, param)
		}
		sqlParams = append(sqlParams, val)
	}

	return sqlParams, nil
}

func (d *Database) execTxStatement(ctx context.Context, tx *sql.Tx, stmt *Statement, sqlParams []any) (_ any, err error) {
	var extra []attribute.KeyValue
	if stmt.Label != "" {
		extra = append(extra, attribute.String("gosqlapi.statement.label", stmt.Label))
	}
	_, endOp := d.startOp(ctx, sqlOperationName(stmt.SQL), "", stmt.SQL, extra...)
	defer func() { endOp(err) }()

	if stmt.Query {
		return gosqlcrud.QueryToMaps(tx, stmt.SQL, sqlParams...)
	}
	return gosqlcrud.Exec(tx, stmt.SQL, sqlParams...)
}

func collapseExportedResults(exportedResults map[string]any) any {
	if len(exportedResults) == 0 {
		return nil
	}
	if len(exportedResults) == 1 {
		if single, ok := exportedResults[""]; ok {
			return single
		}
	}
	return exportedResults
}

func parseIntParam(val any) (int, error) {
	switch v := val.(type) {
	case nil:
		return 0, nil
	case string:
		return strconv.Atoi(v)
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case uint64:
		if v > math.MaxInt {
			return 0, errors.New("integer overflow")
		}
		return int(v), nil
	case float64:
		return int(v), nil
	default:
		return 0, nil
	}
}

func parseBoolParam(val any, defaultVal bool) bool {
	switch v := val.(type) {
	case nil:
		return defaultVal
	case string:
		return v == "true" || v == "1" || v == "yes"
	case bool:
		return v
	case int:
		return v == 1
	case int64:
		return v == 1
	case float64:
		return v == 1
	default:
		return false
	}
}

// Option configures a database Manager.
type Option func(*managerOptions)

type managerOptions struct {
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
}

// WithTracerProvider sets the OpenTelemetry TracerProvider used by database operations.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(o *managerOptions) {
		if tp != nil {
			o.tracerProvider = tp
		}
	}
}

// WithMeterProvider sets the OpenTelemetry MeterProvider used by database metrics.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(o *managerOptions) {
		if mp != nil {
			o.meterProvider = mp
		}
	}
}

// Manager holds configured Database instances indexed by database ID.
type Manager struct {
	databases map[string]*Database
	connReg   metric.Registration
}

// NewManager constructs a Manager from database configurations.
func NewManager(cfg map[string]*config.DatabaseConfig, opts ...Option) *Manager {
	options := managerOptions{
		tracerProvider: otel.GetTracerProvider(),
		meterProvider:  otel.GetMeterProvider(),
	}
	for _, opt := range opts {
		opt(&options)
	}

	dbs := make(map[string]*Database, len(cfg))
	for id, dbCfg := range cfg {
		if dbCfg == nil {
			continue
		}
		db := NewDatabase(dbCfg)
		db.configureTelemetry(id, options.tracerProvider, options.meterProvider)
		dbs[id] = db
	}

	m := &Manager{databases: dbs}
	m.registerPoolMetrics(options.meterProvider)
	return m
}

func (m *Manager) registerPoolMetrics(mp metric.MeterProvider) {
	if mp == nil || len(m.databases) == 0 {
		return
	}

	meter := mp.Meter(instrumentationName, metric.WithSchemaURL(semconv.SchemaURL))
	connCount, err := dbconv.NewClientConnectionCountObservable(meter)
	if err != nil {
		return
	}

	reg, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for id, db := range m.databases {
			conn, dbType := db.connSnapshot()
			if conn == nil {
				continue
			}
			stats := conn.Stats()
			sysAttr := connCount.AttrSystemName(DBSystemName(dbType))
			nsAttr := connCount.AttrNamespace(id)
			poolAttr := connCount.AttrClientConnectionPoolName(id)

			o.ObserveInt64(connCount.Inst(), int64(stats.InUse),
				metric.WithAttributes(poolAttr, connCount.AttrClientConnectionState(dbconv.ClientConnectionStateUsed), nsAttr, sysAttr),
			)
			o.ObserveInt64(connCount.Inst(), int64(stats.Idle),
				metric.WithAttributes(poolAttr, connCount.AttrClientConnectionState(dbconv.ClientConnectionStateIdle), nsAttr, sysAttr),
			)
		}
		return nil
	}, connCount.Inst())
	if err == nil {
		m.connReg = reg
	}
}

// Get returns the Database for id and ensures its connection is open.
func (m *Manager) Get(id string) (*Database, error) {
	db, ok := m.databases[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrDatabaseNotFound, id)
	}

	if _, err := db.GetConn(); err != nil {
		return nil, err
	}

	return db, nil
}

// GetLazy returns the Database for id without opening a connection.
func (m *Manager) GetLazy(id string) (*Database, bool) {
	db, ok := m.databases[id]
	return db, ok
}

// Close closes all initialized database connections and unregisters pool metrics.
func (m *Manager) Close() error {
	var errs []error
	if m.connReg != nil {
		if err := m.connReg.Unregister(); err != nil {
			errs = append(errs, err)
		}
		m.connReg = nil
	}

	for _, db := range m.databases {
		if err := db.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
