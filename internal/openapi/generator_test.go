package openapi

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.yaml.in/yaml/v3"

	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
	_ "github.com/elgs/gosqlapi/internal/drivers"
)

func TestGenerator_RepoConfigAndLiveIntrospection(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	cfg, err := config.Load(viper.New(), filepath.Join(repoRoot, "gosqlapi.yaml"))
	require.NoError(t, err)

	// Point relative script paths to repo root for test execution.
	for _, sc := range cfg.Scripts {
		if sc.Path != "" {
			sc.Path = filepath.Join(repoRoot, sc.Path)
		}
	}

	mgr := database.NewManager(cfg.Databases)
	t.Cleanup(func() { _ = mgr.Close() })

	gen := NewGenerator(cfg, WithVersion("2.0.0"), WithIntrospector(mgr))

	// 1. Before init runs, tables do not exist yet: generator must still succeed gracefully.
	specBefore := gen.Generate(t.Context(), "http://127.0.0.1:8080")
	assert.Equal(t, "3.0.3", specBefore.OpenAPI)
	assert.Equal(t, "2.0.0", specBefore.Info.Version)
	assert.Contains(t, specBefore.Components.SecuritySchemes, "bearerAuth")
	assert.Contains(t, specBefore.Paths, "/healthz")
	assert.Contains(t, specBefore.Paths, "/test_db/test_table")
	assert.Contains(t, specBefore.Paths, "/test_db/test_table/{key}")
	assert.Contains(t, specBefore.Paths, "/test_db/token_table")
	assert.Contains(t, specBefore.Paths, "/test_db/init")
	assert.Contains(t, specBefore.Paths, "/test_db/metadata")
	assert.Contains(t, specBefore.Paths, "/test_db/list_tables")
	assert.Contains(t, specBefore.Paths, "/test_db/list_columns")

	// Public vs private security checks.
	assert.Empty(t, specBefore.Paths["/test_db/test_table"].Get.Security)
	assert.Empty(t, specBefore.Paths["/test_db/test_table"].Post.Security)
	assert.NotEmpty(t, specBefore.Paths["/test_db/token_table"].Get.Security)
	assert.Empty(t, specBefore.Paths["/test_db/init"].Patch.Security)
	assert.Empty(t, specBefore.Paths["/test_db/init"].Get.Security)
	assert.NotEmpty(t, specBefore.Paths["/test_db/metadata"].Patch.Security)

	// Script parameter & label extraction checks.
	initPatch := specBefore.Paths["/test_db/init"].Patch
	require.NotNil(t, initPatch.RequestBody)
	initReqSchema := initPatch.RequestBody.Content["application/json"].Schema
	assert.ElementsMatch(t, []string{"low", "high"}, initReqSchema.Required)
	initRespSchema := initPatch.Responses["200"].Content["application/json"].Schema
	assert.Contains(t, initRespSchema.Properties, "data")

	// Metadata script uses only !name! markers, so it has no user query/body parameters.
	metaOp := specBefore.Paths["/test_db/metadata"].Get
	require.NotNil(t, metaOp)
	assert.Empty(t, metaOp.Parameters)
	metaRespSchema := metaOp.Responses["200"].Content["application/json"].Schema
	assert.Contains(t, metaRespSchema.Properties, "metadata")

	// list_columns script has ?table_name?.
	listColsGet := specBefore.Paths["/test_db/list_columns"].Get
	require.Len(t, listColsGet.Parameters, 1)
	assert.Equal(t, "table_name", listColsGet.Parameters[0].Name)
	assert.True(t, listColsGet.Parameters[0].Required)

	// 2. Execute init script and verify live DB column introspection enriches table schema.
	db, err := mgr.Get("test_db")
	require.NoError(t, err)
	scriptState := database.NewScriptState(cfg.Scripts["init"])
	stmts, err := scriptState.StatementsFor(db, false)
	require.NoError(t, err)
	_, err = db.RunExec(context.Background(), stmts, map[string]any{"low": 0, "high": 3}, nil)
	require.NoError(t, err)

	specAfter := gen.Generate(t.Context(), "http://127.0.0.1:8080")
	tableSchema := specAfter.Components.Schemas["test_db_test_table_Record"]
	require.NotNil(t, tableSchema)
	assert.Contains(t, tableSchema.Properties, "id")
	assert.Contains(t, tableSchema.Properties, "name")
	assert.Equal(t, "integer", tableSchema.Properties["id"].Type)
	assert.Equal(t, "string", tableSchema.Properties["name"].Type)

	// 3. Serialize JSON & YAML and verify no sensitive info leaks.
	jsonBytes, err := specAfter.MarshalJSONBytes()
	require.NoError(t, err)
	assert.NotContains(t, string(jsonBytes), ":memory:")

	yamlBytes, err := specAfter.MarshalYAMLBytes()
	require.NoError(t, err)
	var roundTrip Spec
	require.NoError(t, yaml.Unmarshal(yamlBytes, &roundTrip))
	assert.Equal(t, "3.0.3", roundTrip.OpenAPI)
	assert.Contains(t, roundTrip.Paths, "/test_db/test_table")
}

func TestGenerator_CollisionAndSecretsRedaction(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Web: config.WebConfig{
			OpenAPI: config.OpenAPIConfig{
				Enabled: true,
				Title:   "collision-api",
			},
		},
		Databases: map[string]*config.DatabaseConfig{
			"appdb": {Type: "postgres", URL: "postgres://secretuser:secretpass@db.internal:5432/prod"},
		},
		Tables: map[string]*config.TableConfig{
			"users": {Database: "appdb", Name: "USERS", PrimaryKey: "ID"},
		},
		Scripts: map[string]*config.ScriptConfig{
			"users": {Database: "appdb", SQL: "SELECT * FROM USERS WHERE ID = ?id?", PublicExec: false},
		},
		Tokens: map[string][]*config.AccessConfig{
			"super-secret-token-value": {{TargetDatabase: "*"}},
		},
		CacheTokens: true,
	}

	gen := NewGenerator(cfg, WithVersion("2.0.0"))
	spec := gen.Generate(t.Context(), "")

	// Collision: GET belongs to table, PATCH belongs to script.
	usersPath := spec.Paths["/appdb/users"]
	require.NotNil(t, usersPath)
	require.NotNil(t, usersPath.Get)
	require.NotNil(t, usersPath.Patch)
	assert.Contains(t, usersPath.Get.OperationID, "list_")
	assert.Contains(t, usersPath.Patch.OperationID, "execPatch_")

	// /.clear-tokens included when CacheTokens is true.
	assert.Contains(t, spec.Paths, "/.clear-tokens")

	// Secrets must never appear in serialized spec.
	jsonBytes, err := spec.MarshalJSONBytes()
	require.NoError(t, err)
	raw := string(jsonBytes)
	assert.NotContains(t, raw, "secretpass")
	assert.NotContains(t, raw, "super-secret-token-value")
}

func TestGenerator_CustomSecuritySchemesAndOAuth2AuthorizationCode(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Web: config.WebConfig{
			OpenAPI: config.OpenAPIConfig{
				Enabled: true,
				Title:   "oauth-api",
				SecuritySchemes: map[string]*config.SecuritySchemeConfig{
					"oauth2Auth": {
						Type:        "oauth2",
						Description: "OAuth2 Authorization Code",
						Flows: &config.OAuthFlowsConfig{
							AuthorizationCode: &config.OAuthFlowConfig{
								AuthorizationURL: "https://auth.example.com/oauth/authorize",
								TokenURL:         "https://auth.example.com/oauth/token",
								RefreshURL:       "https://auth.example.com/oauth/refresh",
								Scopes: map[string]string{
									"User.Read": "Read user profile",
								},
							},
						},
					},
					"oauthEmptyScopes": {
						Type: "oauth2",
						Flows: &config.OAuthFlowsConfig{
							ClientCredentials: &config.OAuthFlowConfig{
								TokenURL: "https://auth.example.com/oauth/token",
							},
						},
					},
				},
			},
		},
		Databases: map[string]*config.DatabaseConfig{
			"appdb": {Type: "sqlite", URL: ":memory:"},
		},
		Tables: map[string]*config.TableConfig{
			"private_tbl": {Database: "appdb", Name: "PRIVATE_TBL", PrimaryKey: "ID"},
			"public_tbl":  {Database: "appdb", Name: "PUBLIC_TBL", PrimaryKey: "ID", PublicRead: true, PublicWrite: true},
		},
		Scripts: map[string]*config.ScriptConfig{
			"private_sc": {Database: "appdb", SQL: "SELECT 1", PublicExec: false},
			"public_sc":  {Database: "appdb", SQL: "SELECT 1", PublicExec: true},
		},
		CacheTokens: true,
	}

	spec := NewGenerator(cfg).Generate(t.Context(), "")

	// Default bearerAuth is preserved alongside custom schemes.
	require.Contains(t, spec.Components.SecuritySchemes, "bearerAuth")
	require.Contains(t, spec.Components.SecuritySchemes, "oauth2Auth")
	require.Contains(t, spec.Components.SecuritySchemes, "oauthEmptyScopes")

	oauthScheme := spec.Components.SecuritySchemes["oauth2Auth"]
	require.NotNil(t, oauthScheme.Flows)
	require.NotNil(t, oauthScheme.Flows.AuthorizationCode)
	assert.Equal(t, "https://auth.example.com/oauth/authorize", oauthScheme.Flows.AuthorizationCode.AuthorizationURL)
	assert.Equal(t, "https://auth.example.com/oauth/token", oauthScheme.Flows.AuthorizationCode.TokenURL)
	assert.Equal(t, "https://auth.example.com/oauth/refresh", oauthScheme.Flows.AuthorizationCode.RefreshURL)
	assert.Equal(t, map[string]string{"User.Read": "Read user profile"}, oauthScheme.Flows.AuthorizationCode.Scopes)

	// Private endpoints attach all schemes as OR alternatives in deterministic order.
	wantSec := []map[string][]string{
		{"bearerAuth": {}},
		{"oauth2Auth": {}},
		{"oauthEmptyScopes": {}},
	}
	assert.Equal(t, wantSec, spec.Paths["/.clear-tokens"].Post.Security)
	assert.Equal(t, wantSec, spec.Paths["/appdb/private_tbl"].Get.Security)
	assert.Equal(t, wantSec, spec.Paths["/appdb/private_tbl"].Post.Security)
	assert.Equal(t, wantSec, spec.Paths["/appdb/private_tbl/{key}"].Put.Security)
	assert.Equal(t, wantSec, spec.Paths["/appdb/private_sc"].Patch.Security)
	assert.Equal(t, wantSec, spec.Paths["/appdb/private_sc"].Get.Security)

	// Public endpoints remain unauthenticated.
	assert.Empty(t, spec.Paths["/healthz"].Get.Security)
	assert.Empty(t, spec.Paths["/appdb/public_tbl"].Get.Security)
	assert.Empty(t, spec.Paths["/appdb/public_tbl"].Post.Security)
	assert.Empty(t, spec.Paths["/appdb/public_sc"].Patch.Security)

	// JSON marshaling emits OpenAPI 3.0.3 camelCase keys and non-null empty scopes object.
	jsonBytes, err := spec.MarshalJSONBytes()
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(jsonBytes, &raw))
	components := mustMap(t, raw["components"])
	secSchemes := mustMap(t, components["securitySchemes"])
	emptyScopesScheme := mustMap(t, secSchemes["oauthEmptyScopes"])
	emptyFlows := mustMap(t, emptyScopesScheme["flows"])
	ccFlow := mustMap(t, emptyFlows["clientCredentials"])
	assert.Equal(t, map[string]any{}, ccFlow["scopes"])

	// YAML marshaling preserves authorizationCode and scopes.
	yamlBytes, err := spec.MarshalYAMLBytes()
	require.NoError(t, err)
	assert.Contains(t, string(yamlBytes), "authorizationCode:")
	assert.Contains(t, string(yamlBytes), "authorizationUrl: https://auth.example.com/oauth/authorize")
	assert.Contains(t, string(yamlBytes), "User.Read: Read user profile")
}

func TestGenerator_SecuritySchemeOverrideAndAllTypes(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Web: config.WebConfig{
			OpenAPI: config.OpenAPIConfig{
				Enabled: true,
				SecuritySchemes: map[string]*config.SecuritySchemeConfig{
					"bearerAuth": {
						Type:         "http",
						Scheme:       "bearer",
						BearerFormat: "JWT",
						Description:  "Custom JWT bearer",
					},
					"apiKeyAuth": {
						Type: "apiKey",
						Name: "X-API-Key",
						In:   "header",
					},
					"oidcAuth": {
						Type:             "openIdConnect",
						OpenIDConnectURL: "https://auth.example.com/.well-known/openid-configuration",
					},
					"oauthMulti": {
						Type: "oauth2",
						Flows: &config.OAuthFlowsConfig{
							Implicit: &config.OAuthFlowConfig{
								AuthorizationURL: "https://auth.example.com/implicit",
								Scopes:           map[string]string{"read": "Read"},
							},
							Password: &config.OAuthFlowConfig{
								TokenURL: "https://auth.example.com/token",
								Scopes:   map[string]string{"write": "Write"},
							},
						},
					},
				},
				Security: []map[string][]string{
					{"oauthMulti": {"read"}},
					{"bearerAuth": {}, "apiKeyAuth": {}},
				},
			},
		},
		Databases: map[string]*config.DatabaseConfig{
			"appdb": {Type: "sqlite", URL: ":memory:"},
		},
		Tables: map[string]*config.TableConfig{
			"items": {Database: "appdb", Name: "ITEMS", PrimaryKey: "ID"},
		},
	}

	spec := NewGenerator(cfg).Generate(t.Context(), "")

	bearer := spec.Components.SecuritySchemes["bearerAuth"]
	require.NotNil(t, bearer)
	assert.Equal(t, "JWT", bearer.BearerFormat)
	assert.Equal(t, "Custom JWT bearer", bearer.Description)

	assert.Equal(t, "header", spec.Components.SecuritySchemes["apiKeyAuth"].In)
	assert.Equal(t, "https://auth.example.com/.well-known/openid-configuration", spec.Components.SecuritySchemes["oidcAuth"].OpenIDConnectURL)
	assert.Equal(t, "https://auth.example.com/implicit", spec.Components.SecuritySchemes["oauthMulti"].Flows.Implicit.AuthorizationURL)
	assert.Equal(t, "https://auth.example.com/token", spec.Components.SecuritySchemes["oauthMulti"].Flows.Password.TokenURL)

	wantSec := []map[string][]string{
		{"oauthMulti": {"read"}},
		{"bearerAuth": {}, "apiKeyAuth": {}},
	}
	assert.Equal(t, wantSec, spec.Paths["/appdb/items"].Get.Security)
}

func TestDocsHTMLAndOAuth2RedirectPath(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "/oauth2-redirect.html", OAuth2RedirectPath(""))
	assert.Equal(t, "/oauth2-redirect.html", OAuth2RedirectPath("/docs"))
	assert.Equal(t, "/oauth2-redirect.html", OAuth2RedirectPath("/docs/"))
	assert.Equal(t, "/api/oauth2-redirect.html", OAuth2RedirectPath("/api/docs"))

	html := DocsHTML("My API", "/spec.json", "/api/oauth2-redirect.html")
	assert.Contains(t, html, "My API - OpenAPI Docs")
	assert.Contains(t, html, `url: "/spec.json"`)
	assert.Contains(t, html, `oauth2RedirectUrl: window.location.origin + "/api/oauth2-redirect.html"`)
	assert.Contains(t, OAuth2RedirectHTML(), "swaggerUIRedirectOauth2")
}

func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	require.True(t, ok, "expected map[string]any, got %T", v)
	return m
}

func TestGenerator_TelemetrySpan(t *testing.T) {
	t.Parallel()

	spanExporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spanExporter))
	t.Cleanup(func() { _ = tp.Shutdown(t.Context()) })

	cfg := &config.Config{
		Databases: map[string]*config.DatabaseConfig{
			"db1": {Type: "sqlite", URL: ":memory:"},
		},
		Tables: map[string]*config.TableConfig{
			"items": {Database: "db1", Name: "ITEMS", PrimaryKey: "ID"},
		},
	}
	require.NoError(t, cfg.Validate())

	mgr := database.NewManager(cfg.Databases, database.WithTracerProvider(tp))
	t.Cleanup(func() { _ = mgr.Close() })

	db, err := mgr.Get("db1")
	require.NoError(t, err)
	conn, err := db.GetConn()
	require.NoError(t, err)
	_, err = conn.Exec(`CREATE TABLE ITEMS (ID INTEGER PRIMARY KEY, NAME TEXT)`)
	require.NoError(t, err)

	gen := NewGenerator(cfg, WithIntrospector(mgr), WithTracerProvider(tp))
	spec := gen.Generate(t.Context(), "http://127.0.0.1:8080")
	require.Contains(t, spec.Paths, "/db1/items")

	spans := spanExporter.GetSpans()
	var sawOpenAPI, sawIntrospect bool
	var traceID string
	for _, s := range spans {
		if traceID == "" {
			traceID = s.SpanContext.TraceID().String()
		}
		assert.Equal(t, traceID, s.SpanContext.TraceID().String())
		switch s.Name {
		case "openapi.generate":
			sawOpenAPI = true
		case "SELECT ITEMS":
			sawIntrospect = true
		}
	}
	assert.True(t, sawOpenAPI)
	assert.True(t, sawIntrospect)
}
