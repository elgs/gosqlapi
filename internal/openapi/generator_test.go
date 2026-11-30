package openapi

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
	_ "github.com/elgs/gosqlapi/internal/drivers"
)

func TestGenerator_RepoConfigAndLiveIntrospection(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	cfg, err := config.Load(viper.New(), filepath.Join(repoRoot, "gosqlapi.json"))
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
