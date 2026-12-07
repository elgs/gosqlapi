package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/elgs/gosqlapi/internal/config"
	_ "github.com/elgs/gosqlapi/internal/drivers"
	"github.com/elgs/gosqlapi/internal/openapi"
	"github.com/elgs/gosqlapi/internal/telemetry"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()

	repoRoot := filepath.Join("..", "..")
	cfg, err := config.Load(viper.New(), filepath.Join(repoRoot, "gosqlapi.yaml"))
	require.NoError(t, err)

	for _, sc := range cfg.Scripts {
		if sc.Path != "" {
			sc.Path = filepath.Join(repoRoot, sc.Path)
		}
	}
	if cfg.ManagedTokens != nil && cfg.ManagedTokens.QueryPath != "" {
		cfg.ManagedTokens.QueryPath = filepath.Join(repoRoot, cfg.ManagedTokens.QueryPath)
	}

	srv, err := New(cfg, WithVersion("test-version"))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = srv.Shutdown(t.Context())
	})

	return srv
}

func doRequest(t *testing.T, app *fiber.App, method, target, body string, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()

	var bodyReader io.Reader
	if body != "" {
		bodyReader = bytes.NewBufferString(body)
	}

	req := httptest.NewRequest(method, target, bodyReader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	require.NoError(t, err)
	defer func() {
		_ = resp.Body.Close()
	}()

	respBytes, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, resp.Header.Clone(), respBytes
}

func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	require.True(t, ok, "expected map[string]any, got %T", v)
	return m
}

func mustSlice(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	require.True(t, ok, "expected []any, got %T", v)
	return s
}

func mustString(t *testing.T, v any) string {
	t.Helper()
	s, ok := v.(string)
	require.True(t, ok, "expected string, got %T", v)
	return s
}

func mustInt(t *testing.T, v any) int {
	t.Helper()
	f, ok := v.(float64)
	require.True(t, ok, "expected float64, got %T", v)
	return int(f)
}

func TestServer_FullAPIWorkflow(t *testing.T) {
	t.Parallel()

	for _, usePatch := range []bool{false, true} {
		name := "script_GET"
		scriptMethod := http.MethodGet
		if usePatch {
			name = "script_PATCH"
			scriptMethod = http.MethodPatch
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := newTestServer(t)
			app := srv.Handler()

			// 1. Execute init script
			status, headers, body := doRequest(t, app, scriptMethod, "/test_db/init/", `{"low": 0, "high": 3}`, map[string]string{
				"Content-Type": "application/json",
			})
			assert.Equal(t, http.StatusOK, status)
			assert.Equal(t, "123", headers.Get("abc"))
			assert.Equal(t, "test-version", headers.Get("gosqlapi-server-version"))

			var initBody map[string]any
			require.NoError(t, json.Unmarshal(body, &initBody))
			dataSlice := mustSlice(t, initBody["data"])
			require.Len(t, dataSlice, 2)
			assert.Equal(t, 1, mustInt(t, mustMap(t, dataSlice[0])["id"]))
			assert.Equal(t, "Alpha", mustString(t, mustMap(t, dataSlice[0])["name"]))
			assert.Equal(t, 2, mustInt(t, mustMap(t, dataSlice[1])["id"]))
			assert.Equal(t, "Beta", mustString(t, mustMap(t, dataSlice[1])["name"]))

			// 2. Get single record
			status, _, body = doRequest(t, app, http.MethodGet, "/test_db/test_table/1", "", nil)
			assert.Equal(t, http.StatusOK, status)
			var item1 map[string]any
			require.NoError(t, json.Unmarshal(body, &item1))
			assert.Equal(t, 1, mustInt(t, item1["id"]))
			assert.Equal(t, "Alpha", mustString(t, item1["name"]))

			// 3. Create record
			status, _, body = doRequest(t, app, http.MethodPost, "/test_db/test_table/", `{"id": 4, "name": "Gamma"}`, map[string]string{
				"Content-Type": "application/json",
			})
			assert.Equal(t, http.StatusOK, status)
			var createRes map[string]any
			require.NoError(t, json.Unmarshal(body, &createRes))
			assert.Equal(t, 1, mustInt(t, createRes["rows_affected"]))

			// 4. Insert NULL via query string
			status, _, body = doRequest(t, app, http.MethodPost, "/test_db/test_table/?id=5&name=NULL", "", map[string]string{
				"Content-Type": "application/json",
			})
			assert.Equal(t, http.StatusOK, status)
			require.NoError(t, json.Unmarshal(body, &createRes))
			assert.Equal(t, 1, mustInt(t, createRes["rows_affected"]))

			// 5. Verify NULL stored
			status, _, body = doRequest(t, app, http.MethodGet, "/test_db/test_table/5", "", nil)
			assert.Equal(t, http.StatusOK, status)
			var item5 map[string]any
			require.NoError(t, json.Unmarshal(body, &item5))
			assert.Equal(t, 5, mustInt(t, item5["id"]))
			assert.Nil(t, item5["name"])

			// 6. Delete record 5
			status, _, body = doRequest(t, app, http.MethodDelete, "/test_db/test_table/5", "", nil)
			assert.Equal(t, http.StatusOK, status)
			require.NoError(t, json.Unmarshal(body, &createRes))
			assert.Equal(t, 1, mustInt(t, createRes["rows_affected"]))

			// 7. Update record 4
			status, _, body = doRequest(t, app, http.MethodPut, "/test_db/test_table/4", `{"name": "Omega"}`, map[string]string{
				"Content-Type": "application/json",
			})
			assert.Equal(t, http.StatusOK, status)
			require.NoError(t, json.Unmarshal(body, &createRes))
			assert.Equal(t, 1, mustInt(t, createRes["rows_affected"]))

			// 8. Delete record 4
			status, _, body = doRequest(t, app, http.MethodDelete, "/test_db/test_table/4", "", nil)
			assert.Equal(t, http.StatusOK, status)
			require.NoError(t, json.Unmarshal(body, &createRes))
			assert.Equal(t, 1, mustInt(t, createRes["rows_affected"]))

			// 9. Paginated query with total
			status, _, body = doRequest(t, app, http.MethodGet, "/test_db/test_table/?.page_size=2&.offset=1&.show_total=1", "", nil)
			assert.Equal(t, http.StatusOK, status)
			var pageRes map[string]any
			require.NoError(t, json.Unmarshal(body, &pageRes))
			assert.Equal(t, 3, mustInt(t, pageRes["total"]))
			assert.Equal(t, 1, mustInt(t, pageRes["offset"]))
			assert.Equal(t, 2, mustInt(t, pageRes["page_size"]))
			pageData := mustSlice(t, pageRes["data"])
			require.Len(t, pageData, 2)
			assert.Equal(t, "Beta", mustString(t, mustMap(t, pageData[0])["name"]))
			assert.Equal(t, "Gamma", mustString(t, mustMap(t, pageData[1])["name"]))

			// 10. Authorization checks against token_table
			status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/token_table/", "", nil)
			assert.Equal(t, http.StatusUnauthorized, status)

			status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/token_table/", "", map[string]string{
				"authorization": "bad_token",
			})
			assert.Equal(t, http.StatusUnauthorized, status)

			status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/token_table/", "", map[string]string{
				"Origin":        "http://localhost:8080",
				"authorization": "1234567890",
			})
			assert.Equal(t, http.StatusOK, status)

			status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/token_table/", "", map[string]string{
				"authorization": "1234567890",
			})
			assert.Equal(t, http.StatusUnauthorized, status)

			status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/token_table/", "", map[string]string{
				"authorization": "no_access",
			})
			assert.Equal(t, http.StatusUnauthorized, status)

			status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/token_table/", "", map[string]string{
				"authorization": "super",
			})
			assert.Equal(t, http.StatusOK, status)

			// 11. Metadata script checks
			status, _, body = doRequest(t, app, scriptMethod, "/test_db/metadata/", "", map[string]string{
				"Origin":        "https://*.example.com",
				"authorization": "Bearer 0987654321",
			})
			assert.Equal(t, http.StatusOK, status)
			var metaRes map[string]any
			require.NoError(t, json.Unmarshal(body, &metaRes))
			metaRows := mustSlice(t, metaRes["metadata"])
			assert.Equal(t, "Bearer 0987654321", mustString(t, mustMap(t, metaRows[0])["authorization"]))

			status, _, _ = doRequest(t, app, scriptMethod, "/test_db/metadata/", "", map[string]string{
				"Origin":        "https://*.example.net",
				"authorization": "Bearer 0987654321",
			})
			assert.Equal(t, http.StatusUnauthorized, status)

			// 12. List tables script
			status, _, body = doRequest(t, app, scriptMethod, "/test_db/list_tables/", "", nil)
			assert.Equal(t, http.StatusOK, status)
			var tablesList []any
			require.NoError(t, json.Unmarshal(body, &tablesList))
			assert.Equal(t, "TEST_GOSQLAPI", strings.ToUpper(mustString(t, mustMap(t, tablesList[0])["name"])))
			assert.Equal(t, "TEST_GOSQLAPI_TOKENS", strings.ToUpper(mustString(t, mustMap(t, tablesList[1])["name"])))
		})
	}
}

func TestServer_OpenAPIHealthCORSAndErrors(t *testing.T) {
	t.Parallel()

	srv := newTestServer(t)
	app := srv.Handler()

	// Healthcheck
	status, _, body := doRequest(t, app, http.MethodGet, "/healthz", "", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), `"status":"ok"`)

	// CORS preflight
	status, headers, _ := doRequest(t, app, http.MethodOptions, "/test_db/test_table", "", map[string]string{
		"Origin":                         "https://app.example.com",
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "Authorization,Content-Type",
	})
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "https://app.example.com", headers.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "true", headers.Get("Access-Control-Allow-Credentials"))
	assert.Equal(t, "GET,POST,PUT,PATCH,DELETE,OPTIONS", headers.Get("Allow"))

	// OpenAPI JSON before init
	status, _, body = doRequest(t, app, http.MethodGet, "/openapi.json", "", nil)
	assert.Equal(t, http.StatusOK, status)
	var spec openapi.Spec
	require.NoError(t, json.Unmarshal(body, &spec))
	assert.Equal(t, "3.0.3", spec.OpenAPI)
	assert.Contains(t, spec.Paths, "/test_db/test_table")

	// Run init, then check live introspected OpenAPI JSON
	status, _, _ = doRequest(t, app, http.MethodPatch, "/test_db/init", `{"low": 0, "high": 3}`, nil)
	assert.Equal(t, http.StatusOK, status)

	status, _, body = doRequest(t, app, http.MethodGet, "/openapi.json", "", nil)
	assert.Equal(t, http.StatusOK, status)
	require.NoError(t, json.Unmarshal(body, &spec))
	tableSchema := spec.Components.Schemas["test_db_test_table_Record"]
	require.NotNil(t, tableSchema)
	assert.Contains(t, tableSchema.Properties, "id")
	assert.Contains(t, tableSchema.Properties, "name")

	// OpenAPI YAML
	status, _, body = doRequest(t, app, http.MethodGet, "/openapi.yaml", "", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), "openapi: 3.0.3")

	// Swagger UI docs
	status, _, body = doRequest(t, app, http.MethodGet, "/docs", "", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), "SwaggerUIBundle")
	assert.Contains(t, string(body), "/openapi.json")

	// Invalid JSON body -> 400
	status, _, _ = doRequest(t, app, http.MethodPost, "/test_db/test_table", `{not-json`, nil)
	assert.Equal(t, http.StatusBadRequest, status)

	// Unknown database -> 404
	status, _, _ = doRequest(t, app, http.MethodGet, "/missing_db/test_table", "", nil)
	assert.Equal(t, http.StatusNotFound, status)

	// Missing record -> 404
	status, _, _ = doRequest(t, app, http.MethodGet, "/test_db/test_table/9999", "", nil)
	assert.Equal(t, http.StatusNotFound, status)
}

func TestServer_ClearTokenCache(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Databases: map[string]*config.DatabaseConfig{
			"db1": {Type: "sqlite", URL: ":memory:"},
		},
		Tables: map[string]*config.TableConfig{
			"items": {Database: "db1", Name: "ITEMS", PrimaryKey: "ID"},
		},
		ManagedTokens: &config.ManagedTokensConfig{Database: "db1"},
		CacheTokens:   true,
	}
	require.NoError(t, cfg.Validate())

	srv, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })

	db, err := srv.dbManager.Get("db1")
	require.NoError(t, err)
	conn, err := db.GetConn()
	require.NoError(t, err)
	_, err = conn.Exec(`
		CREATE TABLE ITEMS (ID INTEGER PRIMARY KEY, NAME TEXT);
		INSERT INTO ITEMS VALUES (1, 'one');
		CREATE TABLE TOKENS (
			TOKEN TEXT NOT NULL,
			TARGET_DATABASE TEXT NOT NULL,
			TARGET_OBJECTS TEXT NOT NULL,
			READ_PRIVATE INT NOT NULL,
			WRITE_PRIVATE INT NOT NULL,
			EXEC_PRIVATE INT NOT NULL,
			ALLOWED_ORIGINS TEXT NOT NULL
		);
		INSERT INTO TOKENS VALUES ('t1', 'db1', 'items', 1, 0, 0, '*');
	`)
	require.NoError(t, err)

	app := srv.Handler()
	status, _, _ := doRequest(t, app, http.MethodGet, "/db1/items/1", "", map[string]string{
		"Authorization": "Bearer t1",
	})
	assert.Equal(t, http.StatusOK, status)

	_, err = conn.Exec(`DELETE FROM TOKENS WHERE TOKEN='t1'`)
	require.NoError(t, err)

	// Cached hit still succeeds
	status, _, _ = doRequest(t, app, http.MethodGet, "/db1/items/1", "", map[string]string{
		"Authorization": "Bearer t1",
	})
	assert.Equal(t, http.StatusOK, status)

	// Clear cache via POST /.clear-tokens
	status, _, _ = doRequest(t, app, http.MethodPost, "/.clear-tokens", "", map[string]string{
		"Authorization": "Bearer t1",
	})
	assert.Equal(t, http.StatusOK, status)

	// Now denied
	status, _, _ = doRequest(t, app, http.MethodGet, "/db1/items/1", "", map[string]string{
		"Authorization": "Bearer t1",
	})
	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestServer_OpenAPICustomSecurityAndOAuth2Redirect(t *testing.T) {
	t.Parallel()

	cfg, err := config.LoadFromBytes([]byte(`web:
  openapi:
    enabled: true
    title: oauth-server
    docs_path: /api/docs
    security_schemes:
      oauth2Auth:
        type: oauth2
        flows:
          authorization_code:
            authorization_url: https://auth.example.com/authorize
            token_url: https://auth.example.com/token
            scopes:
              User.Read: Read user
databases:
  db1:
    type: sqlite
    url: ":memory:"
tables:
  items:
    database: db1
    name: ITEMS
    primary_key: ID
`), "yaml")
	require.NoError(t, err)

	srv, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })

	app := srv.Handler()

	status, _, body := doRequest(t, app, http.MethodGet, "/openapi.json", "", nil)
	assert.Equal(t, http.StatusOK, status)
	var spec openapi.Spec
	require.NoError(t, json.Unmarshal(body, &spec))
	require.Contains(t, spec.Components.SecuritySchemes, "bearerAuth")
	require.Contains(t, spec.Components.SecuritySchemes, "oauth2Auth")
	oauthScheme := spec.Components.SecuritySchemes["oauth2Auth"]
	require.NotNil(t, oauthScheme.Flows)
	require.NotNil(t, oauthScheme.Flows.AuthorizationCode)
	assert.Equal(t, "Read user", oauthScheme.Flows.AuthorizationCode.Scopes["User.Read"])

	status, _, body = doRequest(t, app, http.MethodGet, "/openapi.yaml", "", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), "authorizationCode:")

	status, _, body = doRequest(t, app, http.MethodGet, "/api/docs", "", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), "/api/oauth2-redirect.html")

	status, headers, body := doRequest(t, app, http.MethodGet, "/api/oauth2-redirect.html", "", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, headers.Get("Content-Type"), "text/html")
	assert.Contains(t, string(body), "swaggerUIRedirectOauth2")
}

func TestServer_OpenTelemetryEndToEnd(t *testing.T) {
	t.Parallel()

	spanExporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spanExporter))
	t.Cleanup(func() { _ = tp.Shutdown(t.Context()) })

	metricReader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader))
	t.Cleanup(func() { _ = mp.Shutdown(t.Context()) })

	prop := propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})

	var logBuf bytes.Buffer
	logger := slog.New(telemetry.NewTraceContextHandler(slog.NewJSONHandler(&logBuf, nil)))

	cfg, err := config.LoadFromBytes([]byte(`otel:
  trace_header: X-Trace-Id
databases:
  db1:
    type: sqlite
    url: ":memory:"
scripts:
  init:
    database: db1
    sql: "CREATE TABLE ITEMS (ID INTEGER PRIMARY KEY, NAME TEXT); INSERT INTO ITEMS VALUES (1, 'Alpha');"
    public_exec: true
tables:
  items:
    database: db1
    name: ITEMS
    primary_key: ID
    public_read: true
`), "yaml")
	require.NoError(t, err)

	srv, err := New(cfg,
		WithLogger(logger),
		WithTracerProvider(tp),
		WithMeterProvider(mp),
		WithPropagator(prop),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })

	app := srv.Handler()

	status, _, _ := doRequest(t, app, http.MethodPatch, "/db1/init", "", nil)
	require.Equal(t, http.StatusOK, status)
	spanExporter.Reset()
	logBuf.Reset()

	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingTraceparent = "00-" + incomingTraceID + "-00f067aa0ba902b7-01"

	status, headers, body := doRequest(t, app, http.MethodGet, "/db1/items/1", "", map[string]string{
		"Traceparent": incomingTraceparent,
	})
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, incomingTraceID, headers.Get("X-Trace-Id"))
	assert.Contains(t, string(body), "Alpha")

	spans := spanExporter.GetSpans()
	spanNames := make(map[string]bool, len(spans))
	for _, s := range spans {
		assert.Equal(t, incomingTraceID, s.SpanContext.TraceID().String())
		spanNames[s.Name] = true
	}
	assert.True(t, spanNames["GET /:db/:obj/:key"], "expected HTTP server span, got %v", spanNames)
	assert.True(t, spanNames["auth.authorize"], "expected auth.authorize span, got %v", spanNames)
	assert.True(t, spanNames["SELECT ITEMS"], "expected SELECT ITEMS span, got %v", spanNames)

	var rm metricdata.ResourceMetrics
	require.NoError(t, metricReader.Collect(t.Context(), &rm))
	metricSet := make(map[string]bool)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			metricSet[m.Name] = true
		}
	}
	assert.True(t, metricSet["http.server.request.duration"], "expected http.server.request.duration")
	assert.True(t, metricSet["db.client.operation.duration"], "expected db.client.operation.duration")

	var logEntry map[string]any
	require.NoError(t, json.Unmarshal(logBuf.Bytes(), &logEntry))
	assert.Equal(t, incomingTraceID, logEntry["trace_id"])
	assert.NotEmpty(t, logEntry["span_id"])
}
