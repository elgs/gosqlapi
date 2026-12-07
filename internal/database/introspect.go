package database

import (
	"context"
	"fmt"
	"time"

	"github.com/elgs/gosqlcrud"
	"go.opentelemetry.io/otel/attribute"

	"github.com/elgs/gosqlapi/internal/config"
)

const introspectionTimeout = 2 * time.Second

// ColumnInfo describes a column discovered via SQL schema introspection.
type ColumnInfo struct {
	Name         string
	DatabaseType string
	GoType       string
	Nullable     bool
}

// IntrospectTable inspects column metadata for table via a zero-row SELECT query.
// Note: table.Name is validated at config load time via gosqlcrud.ValidIdentifier.
func (d *Database) IntrospectTable(ctx context.Context, table *config.TableConfig) (_ []ColumnInfo, err error) {
	if table == nil {
		return nil, nil
	}
	if !gosqlcrud.ValidIdentifier(table.Name) {
		return nil, fmt.Errorf("invalid table identifier %q", table.Name)
	}

	db, err := d.GetConn()
	if err != nil {
		return nil, err
	}

	// table.Name is validated by gosqlcrud.ValidIdentifier.
	query := fmt.Sprintf("SELECT * FROM %s WHERE 1=0", table.Name) // #nosec G201
	opCtx, endOp := d.startOp(ctx, "SELECT", table.Name, query, attribute.String("gosqlapi.operation", "introspect"))
	defer func() { endOp(err) }()

	qCtx, cancel := context.WithTimeout(opCtx, introspectionTimeout)
	defer cancel()

	rows, err := db.QueryContext(qCtx, query)
	if err != nil {
		return nil, fmt.Errorf("introspecting table %q: %w", table.Name, err)
	}
	defer func() {
		_ = rows.Close()
	}()

	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, fmt.Errorf("reading column types for %q: %w", table.Name, err)
	}

	cols := make([]ColumnInfo, 0, len(colTypes))
	for _, ct := range colTypes {
		nullable, _ := ct.Nullable()
		goType := ""
		if st := ct.ScanType(); st != nil {
			goType = st.String()
		}

		cols = append(cols, ColumnInfo{
			Name:         ct.Name(),
			DatabaseType: ct.DatabaseTypeName(),
			GoType:       goType,
			Nullable:     nullable,
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating metadata for %q: %w", table.Name, err)
	}

	return cols, nil
}

// IntrospectTable inspects table metadata on database dbID.
func (m *Manager) IntrospectTable(ctx context.Context, dbID string, table *config.TableConfig) ([]ColumnInfo, error) {
	db, err := m.Get(dbID)
	if err != nil {
		return nil, err
	}

	return db.IntrospectTable(ctx, table)
}
