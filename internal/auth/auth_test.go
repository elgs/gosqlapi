package auth

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
	_ "github.com/elgs/gosqlapi/internal/drivers"
)

func TestAuthorizer_StaticTokensAndPublicAccess(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Databases: map[string]*config.DatabaseConfig{
			"db1": {Type: "sqlite", URL: ":memory:"},
		},
		Tables: map[string]*config.TableConfig{
			"pub_table": {
				Database:    "db1",
				Name:        "PUB",
				PrimaryKey:  "ID",
				PublicRead:  true,
				PublicWrite: false,
			},
			"priv_table": {
				Database:   "db1",
				Name:       "PRIV",
				PrimaryKey: "ID",
			},
		},
		Scripts: map[string]*config.ScriptConfig{
			"pub_script":  {Database: "db1", SQL: "SELECT 1", PublicExec: true},
			"priv_script": {Database: "db1", SQL: "SELECT 1", PublicExec: false},
		},
		Tokens: map[string][]*config.AccessConfig{
			"reader": {
				{
					TargetDatabase:     "db1",
					TargetObjectArray:  []string{"priv_table"},
					ReadPrivate:        true,
					AllowedOriginArray: []string{"localhost", "*.example.com"},
				},
			},
			"admin": {
				{
					TargetDatabase:     "*",
					TargetObjectArray:  []string{"*"},
					ReadPrivate:        true,
					WritePrivate:       true,
					ExecPrivate:        true,
					AllowedOriginArray: []string{"*"},
				},
			},
		},
	}

	mgr := database.NewManager(cfg.Databases)
	t.Cleanup(func() { _ = mgr.Close() })

	authz, err := NewAuthorizer(cfg, mgr)
	require.NoError(t, err)

	tests := []struct {
		name    string
		req     Request
		wantErr error
	}{
		{
			name: "public read succeeds without token",
			req:  Request{Method: http.MethodGet, DatabaseID: "db1", ObjectID: "pub_table"},
		},
		{
			name:    "private write on public-read table denied without token",
			req:     Request{Method: http.MethodPost, DatabaseID: "db1", ObjectID: "pub_table"},
			wantErr: ErrAccessDenied,
		},
		{
			name: "public script succeeds without token",
			req:  Request{Method: http.MethodGet, DatabaseID: "db1", ObjectID: "pub_script"},
		},
		{
			name:    "unknown object returns object not found",
			req:     Request{Method: http.MethodGet, DatabaseID: "db1", ObjectID: "missing"},
			wantErr: ErrObjectNotFound,
		},
		{
			name: "reader token with matching origin allowed",
			req: Request{
				Method:     http.MethodGet,
				Token:      "reader",
				DatabaseID: "db1",
				ObjectID:   "priv_table",
				Origin:     "app.example.com",
			},
		},
		{
			name: "reader token without matching origin denied",
			req: Request{
				Method:     http.MethodGet,
				Token:      "reader",
				DatabaseID: "db1",
				ObjectID:   "priv_table",
				Origin:     "evil.com",
			},
			wantErr: ErrAccessDenied,
		},
		{
			name: "reader token cannot write",
			req: Request{
				Method:     http.MethodPost,
				Token:      "reader",
				DatabaseID: "db1",
				ObjectID:   "priv_table",
				Origin:     "localhost",
			},
			wantErr: ErrAccessDenied,
		},
		{
			name: "admin token can execute private script",
			req: Request{
				Method:     http.MethodPatch,
				Token:      "admin",
				DatabaseID: "db1",
				ObjectID:   "priv_script",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := authz.Authorize(tt.req)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestAuthorizer_ManagedTokensAndCache(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Databases: map[string]*config.DatabaseConfig{
			"db1": {Type: "sqlite", URL: ":memory:"},
		},
		Tables: map[string]*config.TableConfig{
			"secret": {Database: "db1", Name: "SECRET", PrimaryKey: "ID"},
		},
		ManagedTokens: &config.ManagedTokensConfig{
			Database: "db1",
		},
		CacheTokens: true,
	}
	require.NoError(t, cfg.Validate())

	mgr := database.NewManager(cfg.Databases)
	t.Cleanup(func() { _ = mgr.Close() })

	db, err := mgr.Get("db1")
	require.NoError(t, err)

	conn, err := db.GetConn()
	require.NoError(t, err)
	_, err = conn.Exec(`
		CREATE TABLE TOKENS (
			TOKEN TEXT NOT NULL,
			TARGET_DATABASE TEXT NOT NULL,
			TARGET_OBJECTS TEXT NOT NULL,
			READ_PRIVATE INT NOT NULL,
			WRITE_PRIVATE INT NOT NULL,
			EXEC_PRIVATE INT NOT NULL,
			ALLOWED_ORIGINS TEXT NOT NULL
		);
		INSERT INTO TOKENS VALUES ('tok1', 'db1', 'secret', 1, 0, 0, '*');
	`)
	require.NoError(t, err)

	authz, err := NewAuthorizer(cfg, mgr)
	require.NoError(t, err)

	// First request populates cache.
	req := Request{Method: http.MethodGet, Token: "tok1", DatabaseID: "db1", ObjectID: "secret"}
	require.NoError(t, authz.Authorize(req))

	// Revoke token in DB: cached access still allows until cleared.
	_, err = conn.Exec(`DELETE FROM TOKENS WHERE TOKEN='tok1'`)
	require.NoError(t, err)
	assert.NoError(t, authz.Authorize(req))

	// Clear cache and verify access is now denied.
	authz.ClearToken("tok1")
	require.ErrorIs(t, authz.Authorize(req), ErrAccessDenied)
}
