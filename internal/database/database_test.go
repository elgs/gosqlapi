package database

import (
	"context"
	"net/http"
	"testing"

	"github.com/elgs/gosqlcrud"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/elgs/gosqlapi/internal/config"
	_ "github.com/elgs/gosqlapi/internal/drivers"
)

func newTestSQLiteManager(t *testing.T) (*Manager, *Database) {
	t.Helper()

	mgr := NewManager(map[string]*config.DatabaseConfig{
		"test_db": {Type: "sqlite", URL: ":memory:"},
	})
	t.Cleanup(func() {
		_ = mgr.Close()
	})

	db, err := mgr.Get("test_db")
	require.NoError(t, err)

	return mgr, db
}

func TestManager_NotFound(t *testing.T) {
	t.Parallel()

	mgr := NewManager(map[string]*config.DatabaseConfig{})
	_, err := mgr.Get("missing")
	require.ErrorIs(t, err, ErrDatabaseNotFound)
}

func TestDatabase_CRUDAndIntrospection(t *testing.T) {
	t.Parallel()

	mgr, db := newTestSQLiteManager(t)
	ctx := t.Context()

	stmts, err := db.BuildStatements(`
		create TABLE items (ID INTEGER NOT NULL PRIMARY KEY, NAME VARCHAR(50));
		insert INTO items (ID, NAME) VALUES (1, 'Alpha');
		insert INTO items (ID, NAME) VALUES (2, 'Beta');
		-- @label: data
		SELECT * FROM items WHERE ID > ?low?;
	`)
	require.NoError(t, err)

	res, err := db.RunExec(ctx, stmts, map[string]any{"low": 0}, nil)
	require.NoError(t, err)
	resMap, ok := res.(map[string]any)
	require.True(t, ok)
	assert.Len(t, resMap["data"], 2)

	table := &config.TableConfig{
		Database:        "test_db",
		Name:            "items",
		PrimaryKey:      "ID",
		ExportedColumns: []string{"NAME"},
	}

	cols, err := mgr.IntrospectTable(ctx, "test_db", table)
	require.NoError(t, err)
	require.Len(t, cols, 2)
	assert.Equal(t, "ID", cols[0].Name)
	assert.Equal(t, "NAME", cols[1].Name)

	// Create
	created, err := db.RunTable(ctx, http.MethodPost, table, "", map[string]any{"id": 3, "name": "Gamma"})
	require.NoError(t, err)
	createdRes, ok := created.(*gosqlcrud.DBResult)
	require.True(t, ok)
	assert.Equal(t, int64(1), createdRes.RowsAffected)

	// Get one
	item, err := db.RunTable(ctx, http.MethodGet, table, "1", map[string]any{})
	require.NoError(t, err)
	itemMap, ok := item.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Alpha", itemMap["name"])

	// Get missing
	_, err = db.RunTable(ctx, http.MethodGet, table, "999", map[string]any{})
	require.ErrorIs(t, err, ErrRecordNotFound)

	// Paginated list with total
	listRes, err := db.RunTable(ctx, http.MethodGet, table, "", map[string]any{
		".page_size":  2,
		".offset":     1,
		".show_total": true,
	})
	require.NoError(t, err)
	page, ok := listRes.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 3, page["total"])
	assert.Len(t, page["data"], 2)

	// Update
	updated, err := db.RunTable(ctx, http.MethodPut, table, "3", map[string]any{"name": "Omega"})
	require.NoError(t, err)
	updatedRes, ok := updated.(*gosqlcrud.DBResult)
	require.True(t, ok)
	assert.Equal(t, int64(1), updatedRes.RowsAffected)

	// Delete
	deleted, err := db.RunTable(ctx, http.MethodDelete, table, "3", map[string]any{})
	require.NoError(t, err)
	deletedRes, ok := deleted.(*gosqlcrud.DBResult)
	require.True(t, ok)
	assert.Equal(t, int64(1), deletedRes.RowsAffected)

	// Delete missing
	_, err = db.RunTable(ctx, http.MethodDelete, table, "3", map[string]any{})
	require.ErrorIs(t, err, ErrRecordNotFound)
}

func TestDatabase_RunExecRollbackAndMetadata(t *testing.T) {
	t.Parallel()

	_, db := newTestSQLiteManager(t)
	ctx := context.Background()

	stmts, err := db.BuildStatements(`
		create TABLE logs (MSG TEXT);
		insert INTO logs (MSG) VALUES (?msg?);
		SELECT !host! AS "HOST", ?msg? AS "MSG";
	`)
	require.NoError(t, err)

	// Missing parameter must fail and roll back.
	_, err = db.RunExec(ctx, stmts, map[string]any{}, func(string) string { return "localhost" })
	require.ErrorIs(t, err, ErrMissingParameter)

	// Succeeds when parameter is supplied.
	res, err := db.RunExec(ctx, stmts, map[string]any{"msg": "hello"}, func(k string) string {
		if k == "host" {
			return "example.com"
		}
		return ""
	})
	require.NoError(t, err)
	rows, ok := res.([]map[string]any)
	require.True(t, ok)
	require.Len(t, rows, 1)
	assert.Equal(t, "example.com", rows[0]["host"])
	assert.Equal(t, "hello", rows[0]["msg"])
}

func TestDatabase_TelemetrySpansAndMetrics(t *testing.T) {
	t.Parallel()

	spanExporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spanExporter))
	t.Cleanup(func() { _ = tp.Shutdown(t.Context()) })

	metricReader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader))
	t.Cleanup(func() { _ = mp.Shutdown(t.Context()) })

	mgr := NewManager(
		map[string]*config.DatabaseConfig{
			"test_db": {Type: "sqlite", URL: ":memory:"},
		},
		WithTracerProvider(tp),
		WithMeterProvider(mp),
	)
	t.Cleanup(func() { _ = mgr.Close() })

	db, err := mgr.Get("test_db")
	require.NoError(t, err)

	ctx := t.Context()
	stmts, err := db.BuildStatements(`
		create TABLE items (ID INTEGER NOT NULL PRIMARY KEY, NAME VARCHAR(50));
		-- @label: rows
		SELECT * FROM items;
	`)
	require.NoError(t, err)

	_, err = db.RunExec(ctx, stmts, map[string]any{}, nil)
	require.NoError(t, err)

	table := &config.TableConfig{Database: "test_db", Name: "items", PrimaryKey: "ID"}
	_, err = db.RunTable(ctx, http.MethodPost, table, "", map[string]any{"id": 1, "name": "Alpha"})
	require.NoError(t, err)

	_, err = db.RunTable(ctx, http.MethodGet, table, "999", map[string]any{})
	require.ErrorIs(t, err, ErrRecordNotFound)

	_, err = mgr.IntrospectTable(ctx, "test_db", table)
	require.NoError(t, err)

	// Bad SQL operation should mark span as Error.
	badTable := &config.TableConfig{Database: "test_db", Name: "nonexistent_table", PrimaryKey: "ID"}
	_, err = db.RunTable(ctx, http.MethodGet, badTable, "1", map[string]any{})
	require.Error(t, err)

	spans := spanExporter.GetSpans()
	spanNames := make(map[string]tracetest.SpanStub, len(spans))
	for _, s := range spans {
		spanNames[s.Name] = s
		assert.Equal(t, trace.SpanKindClient, s.SpanKind)
	}

	require.Contains(t, spanNames, "TRANSACTION")
	require.Contains(t, spanNames, "INSERT items")
	require.Contains(t, spanNames, "SELECT items")
	require.Contains(t, spanNames, "SELECT nonexistent_table")

	// ErrRecordNotFound is an expected 404 outcome, not a DB error span.
	assert.NotEqual(t, codes.Error, spanNames["SELECT items"].Status.Code)
	assert.Equal(t, codes.Error, spanNames["SELECT nonexistent_table"].Status.Code)

	var rm metricdata.ResourceMetrics
	require.NoError(t, metricReader.Collect(ctx, &rm))

	metricSet := make(map[string]bool)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			metricSet[m.Name] = true
		}
	}
	assert.True(t, metricSet["db.client.operation.duration"], "expected db.client.operation.duration metric")
	assert.True(t, metricSet["db.client.connection.count"], "expected db.client.connection.count metric")
}
