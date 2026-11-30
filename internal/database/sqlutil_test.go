package database

import (
	"testing"

	"github.com/elgs/gosqlcrud"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractSQLParameters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		sql        string
		dbType     gosqlcrud.DbType
		wantParams []string
		wantSQL    string
	}{
		{
			name:       "two body params",
			sql:        "?var0? asdf  ?var3?",
			dbType:     gosqlcrud.PostgreSQL,
			wantParams: []string{"var0", "var3"},
			wantSQL:    "$1 asdf  $2",
		},
		{
			name:       "single body param",
			sql:        " ?var1?  ",
			dbType:     gosqlcrud.PostgreSQL,
			wantParams: []string{"var1"},
			wantSQL:    " $1  ",
		},
		{
			name:       "mixed metadata and body params in text order",
			sql:        "SELECT !host! FROM t WHERE a=?v0? AND b=!referer! AND c=?v1?",
			dbType:     gosqlcrud.PostgreSQL,
			wantParams: []string{"!host", "v0", "!referer", "v1"},
			wantSQL:    "SELECT $1 FROM t WHERE a=$2 AND b=$3 AND c=$4",
		},
		{
			name:       "sqlite placeholders",
			sql:        "SELECT * FROM t WHERE id > ?low? AND host = !host!",
			dbType:     gosqlcrud.SQLite,
			wantParams: []string{"low", "!host"},
			wantSQL:    "SELECT * FROM t WHERE id > ? AND host = ?",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotSQL, gotParams := ExtractSQLParameters(tt.sql, tt.dbType)
			assert.Equal(t, tt.wantParams, gotParams)
			assert.Equal(t, tt.wantSQL, gotSQL)
		})
	}
}

func TestBuildOrderBy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "single column", input: "name", want: "ORDER BY name"},
		{name: "single column desc", input: "name desc", want: "ORDER BY name DESC"},
		{name: "multiple columns", input: " a ASC , b desc ", want: "ORDER BY a ASC, b DESC"},
		{name: "table qualified", input: "s.col", want: "ORDER BY s.col"},
		{name: "empty", input: "", wantErr: true},
		{name: "sql injection", input: "name; DROP TABLE users", wantErr: true},
		{name: "extra token", input: "name desc extra", wantErr: true},
		{name: "case expression", input: "(CASE WHEN 1=1 THEN 1 ELSE 2 END)", wantErr: true},
		{name: "trailing comma", input: "name, ", wantErr: true},
		{name: "bad direction", input: "name up", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := BuildOrderBy(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSplitSQLLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		wantLabel string
		wantSQL   string
	}{
		{name: "standard label", input: "-- @label:insert\nSELECT 1", wantLabel: "insert", wantSQL: "SELECT 1"},
		{name: "compact label", input: " --@label: insert \nSELECT 2", wantLabel: "insert", wantSQL: "SELECT 2"},
		{name: "spaced colon", input: " --@label : insert \nSELECT 3", wantLabel: "insert", wantSQL: "SELECT 3"},
		{name: "no label", input: "SELECT 4", wantLabel: "", wantSQL: "SELECT 4"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			label, sqlBody := SplitSQLLabel(tt.input)
			assert.Equal(t, tt.wantLabel, label)
			assert.Equal(t, tt.wantSQL, sqlBody)
		})
	}
}

func TestHelpers(t *testing.T) {
	t.Parallel()

	assert.True(t, IsQuery("  select * from users"))
	assert.True(t, IsQuery("WITH cte AS (SELECT 1) SELECT * FROM cte"))
	assert.False(t, IsQuery("INSERT INTO users VALUES (1)"))

	assert.True(t, ShouldExport("SELECT * FROM users"))
	assert.False(t, ShouldExport("select * FROM users"))
	assert.False(t, ShouldExport(""))

	assert.Equal(t, "127.0.0.1", ExtractIPAddressFromHost("127.0.0.1:8080"))
	assert.Equal(t, "::1", ExtractIPAddressFromHost("[::1]:8080"))
	assert.Equal(t, "localhost", ExtractIPAddressFromHost("localhost"))

	mapped := ValuesToMap(false, "NULL", map[string][]string{
		"name": {"NULL"},
		"id":   {"5"},
	})
	assert.Nil(t, mapped["name"])
	assert.Equal(t, "5", mapped["id"])
}
