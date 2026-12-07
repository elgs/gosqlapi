package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadFromBytes_Identifiers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		format  string
		input   string
		wantErr bool
	}{
		{
			name:    "valid yaml config",
			format:  "yaml",
			input:   "web:\n  http_addr: 127.0.0.1:9090\ntables:\n  t:\n    database: d\n    name: users\n    primary_key: uid\n    exported_columns: [a, b]\n",
			wantErr: false,
		},
		{
			name:    "valid json config",
			format:  "json",
			input:   `{"tables": {"t": {"database": "d", "name": "users", "exported_columns": ["a", "b"]}}}`,
			wantErr: false,
		},
		{
			name:    "bad table name",
			format:  "yaml",
			input:   "tables:\n  t:\n    database: d\n    name: \"users; DROP TABLE users\"\n",
			wantErr: true,
		},
		{
			name:    "bad primary key",
			format:  "yaml",
			input:   "tables:\n  t:\n    database: d\n    name: users\n    primary_key: \"id--\"\n",
			wantErr: true,
		},
		{
			name:    "bad exported column",
			format:  "yaml",
			input:   "tables:\n  t:\n    database: d\n    name: users\n    exported_columns: [a, \"b c\"]\n",
			wantErr: true,
		},
		{
			name:    "bad managed tokens identifier",
			format:  "yaml",
			input:   "managed_tokens:\n  database: d\n  table_name: \"TOKENS; DROP TABLE x\"\n",
			wantErr: true,
		},
		{
			name:    "https without cert and key",
			format:  "yaml",
			input:   "web:\n  https_addr: \":8443\"\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := LoadFromBytes([]byte(tt.input), tt.format)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, cfg)
		})
	}
}

func TestLoad_ExistingRepoYAML(t *testing.T) {
	t.Parallel()

	v := viper.New()
	cfg, err := Load(v, filepath.Join("..", "..", "gosqlapi.yaml"))
	require.NoError(t, err)

	assert.Equal(t, "127.0.0.1:8080", cfg.Web.HTTPAddr)
	assert.True(t, cfg.Web.CORS)
	assert.Equal(t, "123", cfg.Web.HTTPHeaders["abc"])
	assert.True(t, cfg.Web.OpenAPI.Enabled)
	assert.Equal(t, "/openapi.json", cfg.Web.OpenAPI.SpecPath)
	assert.Equal(t, 30*time.Second, cfg.Web.ReadTimeout)
	assert.Equal(t, "NULL", cfg.NullValue)
	assert.Equal(t, "ID", cfg.Tables["test_table"].PrimaryKey)
	assert.Equal(t, []string{"NAME"}, cfg.Tables["test_table"].ExportedColumns)
	assert.True(t, cfg.Tables["token_table"].ShowTotal)
}

func TestLoad_ExplicitMissingConfig(t *testing.T) {
	t.Parallel()

	v := viper.New()
	_, err := Load(v, filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)
}

func TestLoad_MissingDefaultConfig(t *testing.T) {
	t.Chdir(t.TempDir())

	v := viper.New()
	cfg, err := Load(v, "")
	require.NoError(t, err)
	assert.True(t, cfg.Web.OpenAPI.Enabled)
	assert.Equal(t, "info", cfg.Log.Level)
}

func TestLoad_EnvOverrides(t *testing.T) {
	t.Setenv("GOSQLAPI_WEB_HTTP_ADDR", "0.0.0.0:9999")
	t.Setenv("GOSQLAPI_CACHE_TOKENS", "true")
	t.Setenv("GOSQLAPI_LOG_LEVEL", "debug")
	t.Setenv("env", "dev")

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(cfgPath, []byte("web:\n  http_addr: 127.0.0.1:8080\n"), 0o600)
	require.NoError(t, err)

	v := viper.New()
	cfg, err := Load(v, cfgPath)
	require.NoError(t, err)

	assert.Equal(t, "0.0.0.0:9999", cfg.Web.HTTPAddr)
	assert.True(t, cfg.CacheTokens)
	assert.Equal(t, "debug", cfg.Log.Level)
	assert.True(t, cfg.DevMode)
}

func TestOTelConfig_DefaultsValidationAndEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Parallel()

		cfg, err := LoadFromBytes([]byte(""), "yaml")
		require.NoError(t, err)

		assert.False(t, cfg.OTel.Enabled)
		assert.Equal(t, "gosqlapi", cfg.OTel.ServiceName)
		assert.Equal(t, "grpc", cfg.OTel.Protocol)
		assert.Empty(t, cfg.OTel.Endpoint)
		assert.False(t, cfg.OTel.Insecure)
		assert.InDelta(t, 1.0, cfg.OTel.SampleRatio, 1e-9)
		assert.True(t, cfg.OTel.TracesEnabled)
		assert.True(t, cfg.OTel.MetricsEnabled)
		assert.True(t, cfg.OTel.LogsEnabled)
		assert.Empty(t, cfg.OTel.TraceHeader)
	})

	t.Run("http/protobuf protocol normalized", func(t *testing.T) {
		t.Parallel()

		cfg, err := LoadFromBytes([]byte("otel:\n  enabled: true\n  protocol: http/protobuf\n  sample_ratio: 0.25\n"), "yaml")
		require.NoError(t, err)
		assert.True(t, cfg.OTel.Enabled)
		assert.Equal(t, "http", cfg.OTel.Protocol)
		assert.InDelta(t, 0.25, cfg.OTel.SampleRatio, 1e-9)
	})

	t.Run("invalid protocol", func(t *testing.T) {
		t.Parallel()

		_, err := LoadFromBytes([]byte("otel:\n  protocol: thrift\n"), "yaml")
		require.Error(t, err)
	})

	t.Run("invalid sample ratio", func(t *testing.T) {
		t.Parallel()

		_, err := LoadFromBytes([]byte("otel:\n  sample_ratio: 1.5\n"), "yaml")
		require.Error(t, err)

		_, err = LoadFromBytes([]byte("otel:\n  sample_ratio: -0.1\n"), "yaml")
		require.Error(t, err)
	})

	t.Run("OTEL_SERVICE_NAME fallback", func(t *testing.T) {
		t.Setenv("OTEL_SERVICE_NAME", "custom-from-otel-env")

		cfg, err := LoadFromBytes([]byte(""), "yaml")
		require.NoError(t, err)
		assert.Equal(t, "custom-from-otel-env", cfg.OTel.ServiceName)
	})

	t.Run("GOSQLAPI_OTEL env overrides", func(t *testing.T) {
		t.Setenv("GOSQLAPI_OTEL_ENABLED", "true")
		t.Setenv("GOSQLAPI_OTEL_SERVICE_NAME", "my-sql-api")
		t.Setenv("GOSQLAPI_OTEL_PROTOCOL", "http")
		t.Setenv("GOSQLAPI_OTEL_ENDPOINT", "http://localhost:4318")
		t.Setenv("GOSQLAPI_OTEL_INSECURE", "true")
		t.Setenv("GOSQLAPI_OTEL_SAMPLE_RATIO", "0.5")
		t.Setenv("GOSQLAPI_OTEL_LOGS_ENABLED", "false")
		t.Setenv("GOSQLAPI_OTEL_TRACE_HEADER", "X-Trace-Id")

		cfg, err := LoadFromBytes([]byte(""), "yaml")
		require.NoError(t, err)
		assert.True(t, cfg.OTel.Enabled)
		assert.Equal(t, "my-sql-api", cfg.OTel.ServiceName)
		assert.Equal(t, "http", cfg.OTel.Protocol)
		assert.Equal(t, "http://localhost:4318", cfg.OTel.Endpoint)
		assert.True(t, cfg.OTel.Insecure)
		assert.InDelta(t, 0.5, cfg.OTel.SampleRatio, 1e-9)
		assert.True(t, cfg.OTel.TracesEnabled)
		assert.True(t, cfg.OTel.MetricsEnabled)
		assert.False(t, cfg.OTel.LogsEnabled)
		assert.Equal(t, "X-Trace-Id", cfg.OTel.TraceHeader)
	})
}

func TestLoad_OTelMySQLConfig(t *testing.T) {
	t.Parallel()

	cfg, err := Load(viper.New(), filepath.Join("..", "..", "tests", "otel-mysql.yaml"))
	require.NoError(t, err)

	assert.True(t, cfg.OTel.Enabled)
	assert.Equal(t, "gosqlapi", cfg.OTel.ServiceName)
	assert.Equal(t, "grpc", cfg.OTel.Protocol)
	assert.Equal(t, "otel-lgtm:4317", cfg.OTel.Endpoint)
	assert.True(t, cfg.OTel.Insecure)
	assert.InDelta(t, 1.0, cfg.OTel.SampleRatio, 1e-9)
	assert.True(t, cfg.OTel.TracesEnabled)
	assert.True(t, cfg.OTel.MetricsEnabled)
	assert.True(t, cfg.OTel.LogsEnabled)
	assert.Equal(t, "X-Trace-Id", cfg.OTel.TraceHeader)
	require.Contains(t, cfg.Databases, "test_db")
	assert.Equal(t, "mysql", cfg.Databases["test_db"].Type)
}
