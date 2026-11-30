//go:build integration

package server

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/elgs/gosqlapi/internal/config"
	_ "github.com/elgs/gosqlapi/internal/drivers"
)

func TestDatabaseIntegrationConfigs(t *testing.T) {
	configs := []string{
		filepath.Join("..", "..", "tests", "mysql.json"),
		filepath.Join("..", "..", "tests", "mariadb.json"),
		filepath.Join("..", "..", "tests", "pgx.json"),
		filepath.Join("..", "..", "tests", "postgres.json"),
		filepath.Join("..", "..", "tests", "sqlite.json"),
		filepath.Join("..", "..", "tests", "sqlserver.json"),
	}

	repoRoot := filepath.Join("..", "..")
	for _, cfgPath := range configs {
		t.Run(filepath.Base(cfgPath), func(t *testing.T) {
			cfg, err := config.Load(viper.New(), cfgPath)
			require.NoError(t, err)

			for _, sc := range cfg.Scripts {
				if sc.Path != "" {
					sc.Path = filepath.Join(repoRoot, sc.Path)
				}
			}
			if cfg.ManagedTokens != nil && cfg.ManagedTokens.QueryPath != "" {
				cfg.ManagedTokens.QueryPath = filepath.Join(repoRoot, cfg.ManagedTokens.QueryPath)
			}

			srv, err := New(cfg)
			require.NoError(t, err)
			t.Cleanup(func() {
				_ = srv.Shutdown(t.Context())
			})
		})
	}
}
