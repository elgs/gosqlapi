package openapi

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/elgs/gosplitargs"
	"github.com/elgs/gosqlcrud"
	"go.opentelemetry.io/otel"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
)

const instrumentationName = "github.com/elgs/gosqlapi/internal/openapi"

const (
	typeObject                = "object"
	typeString                = "string"
	typeInteger               = "integer"
	paramInQuery              = "query"
	mediaTypeJSON             = "application/json"
	defaultSecuritySchemeName = "bearerAuth"
	defaultOAuth2RedirectPath = "/oauth2-redirect.html"
)

//go:embed docs.html
var docsHTMLTemplate string

//go:embed oauth2-redirect.html
var oauth2RedirectHTML string

// Introspector queries column metadata for a configured table.
type Introspector interface {
	IntrospectTable(ctx context.Context, dbID string, table *config.TableConfig) ([]database.ColumnInfo, error)
}

// Option configures a Generator.
type Option func(*Generator)

// WithVersion sets the API version reported in OpenAPI Info.
func WithVersion(version string) Option {
	return func(g *Generator) {
		if version != "" {
			g.version = version
		}
	}
}

// WithIntrospector enables best-effort live database schema introspection.
func WithIntrospector(introspector Introspector) Option {
	return func(g *Generator) {
		g.introspector = introspector
	}
}

// WithTracerProvider sets the OpenTelemetry TracerProvider used during spec generation.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(g *Generator) {
		if tp != nil {
			g.tracer = tp.Tracer(instrumentationName, trace.WithSchemaURL(semconv.SchemaURL))
		}
	}
}

// Generator produces OpenAPI 3.0.3 documents from a gosqlapi Config.
type Generator struct {
	cfg          *config.Config
	version      string
	introspector Introspector
	tracer       trace.Tracer
}

// NewGenerator constructs a Generator for cfg.
func NewGenerator(cfg *config.Config, opts ...Option) *Generator {
	g := &Generator{
		cfg:     cfg,
		version: "dev",
		tracer:  otel.GetTracerProvider().Tracer(instrumentationName, trace.WithSchemaURL(semconv.SchemaURL)),
	}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// DocsHTML returns the rendered Swagger UI page pointing at specPath and oauth2RedirectPath.
func DocsHTML(title, specPath, oauth2RedirectPath string) string {
	if title == "" {
		title = "gosqlapi"
	}
	if specPath == "" {
		specPath = "/openapi.json"
	}
	if oauth2RedirectPath == "" {
		oauth2RedirectPath = defaultOAuth2RedirectPath
	}

	out := strings.ReplaceAll(docsHTMLTemplate, "{{TITLE}}", title)
	out = strings.ReplaceAll(out, "{{SPEC_PATH}}", specPath)
	return strings.ReplaceAll(out, "{{OAUTH2_REDIRECT_PATH}}", oauth2RedirectPath)
}

// OAuth2RedirectHTML returns the Swagger UI OAuth2 redirect handler page.
func OAuth2RedirectHTML() string {
	return oauth2RedirectHTML
}

// OAuth2RedirectPath returns the Swagger UI OAuth2 redirect path alongside docsPath.
func OAuth2RedirectPath(docsPath string) string {
	if docsPath == "" {
		return defaultOAuth2RedirectPath
	}
	clean := path.Clean("/" + strings.TrimPrefix(docsPath, "/"))
	return path.Join(path.Dir(clean), "oauth2-redirect.html")
}

// Generate constructs the OpenAPI 3.0.3 specification for the configured databases, tables, and scripts.
func (g *Generator) Generate(ctx context.Context, serverURL string) *Spec {
	ctx, span := g.tracer.Start(ctx, "openapi.generate")
	defer span.End()

	securitySchemes := g.buildSecuritySchemes()
	privateSec := g.privateSecurity(securitySchemes)

	spec := &Spec{
		OpenAPI: "3.0.3",
		Info: Info{
			Title:       g.cfg.Web.OpenAPI.Title,
			Description: g.cfg.Web.OpenAPI.Description,
			Version:     g.version,
		},
		Paths: make(map[string]*PathItem),
		Components: &Components{
			Schemas: map[string]*Schema{
				"ErrorResponse": {
					Type: typeObject,
					Properties: map[string]*Schema{
						"error": {Type: typeString},
					},
					Required: []string{"error"},
				},
				"ExecResult": {
					Type: typeObject,
					Properties: map[string]*Schema{
						"last_insert_id": {Type: typeInteger, Format: "int64"},
						"rows_affected":  {Type: typeInteger, Format: "int64"},
					},
				},
				"HealthResponse": {
					Type: typeObject,
					Properties: map[string]*Schema{
						"status":  {Type: typeString},
						"version": {Type: typeString},
					},
					Required: []string{"status", "version"},
				},
				"GenericRecord": {
					Type:                 typeObject,
					AdditionalProperties: true,
				},
			},
			SecuritySchemes: securitySchemes,
		},
	}

	if resolvedURL := g.resolveServerURL(serverURL); resolvedURL != "" {
		spec.Servers = []Server{{URL: resolvedURL}}
	}

	dbIDs := sortedKeys(g.cfg.Databases)
	tableIDs := sortedKeys(g.cfg.Tables)
	scriptIDs := sortedKeys(g.cfg.Scripts)

	tags := make([]Tag, 0, len(dbIDs)+1)
	for _, dbID := range dbIDs {
		tags = append(tags, Tag{
			Name:        "db:" + dbID,
			Description: fmt.Sprintf("Endpoints for database %q", dbID),
		})
	}
	tags = append(tags, Tag{Name: "system", Description: "Service health and cache management endpoints"})
	spec.Tags = tags

	g.addSystemPaths(spec, privateSec)

	for _, dbID := range dbIDs {
		for _, tableID := range tableIDs {
			table := g.cfg.Tables[tableID]
			if table == nil || (table.Database != "" && table.Database != dbID) {
				continue
			}
			g.addTablePaths(ctx, spec, dbID, tableID, table, privateSec)
		}

		for _, scriptID := range scriptIDs {
			script := g.cfg.Scripts[scriptID]
			if script == nil || (script.Database != "" && script.Database != dbID) {
				continue
			}
			g.addScriptPaths(spec, dbID, scriptID, script, privateSec)
		}
	}

	return spec
}

func (g *Generator) resolveServerURL(serverURL string) string {
	if g.cfg.Web.OpenAPI.ServerURL != "" {
		return g.cfg.Web.OpenAPI.ServerURL
	}
	if serverURL != "" {
		return serverURL
	}
	if g.cfg.Web.HTTPAddr != "" {
		addr := g.cfg.Web.HTTPAddr
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		return "http://" + addr
	}
	if g.cfg.Web.HTTPSAddr != "" {
		addr := g.cfg.Web.HTTPSAddr
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		return "https://" + addr
	}
	return ""
}

func (g *Generator) addSystemPaths(spec *Spec, privateSec []map[string][]string) {
	spec.Paths["/healthz"] = &PathItem{
		Get: &Operation{
			Tags:        []string{"system"},
			Summary:     "Service health check",
			OperationID: "healthCheck",
			Responses: map[string]Response{
				"200": jsonResponse("Service is healthy", refSchema("HealthResponse")),
			},
		},
	}

	if g.cfg.CacheTokens {
		spec.Paths["/.clear-tokens"] = &PathItem{
			Post: &Operation{
				Tags:        []string{"system"},
				Summary:     "Clear cached managed token",
				OperationID: "clearTokenCache",
				Security:    privateSec,
				Responses: map[string]Response{
					"200": jsonResponse("Token cleared from cache", &Schema{
						Type: typeObject,
						Properties: map[string]*Schema{
							"success": {Type: typeString},
						},
					}),
					"401": errorResponse("Unauthorized"),
				},
			},
		}
	}
}

func (g *Generator) addTablePaths(ctx context.Context, spec *Spec, dbID, tableID string, table *config.TableConfig, privateSec []map[string][]string) {
	schemaName := sanitizeSchemaName(dbID + "_" + tableID + "_Record")
	rowSchema, cols := g.buildTableSchema(ctx, dbID, table)
	spec.Components.Schemas[schemaName] = rowSchema

	recordRef := refSchema(schemaName)
	listSchema := g.buildTableListResponseSchema(recordRef, table)
	tag := "db:" + dbID

	var readSec, writeSec []map[string][]string
	if !table.PublicRead {
		readSec = privateSec
	}
	if !table.PublicWrite {
		writeSec = privateSec
	}

	g.addTableCollectionPath(spec, tag, dbID, tableID, table, cols, recordRef, listSchema, readSec, writeSec)
	g.addTableItemPath(spec, tag, dbID, tableID, table, recordRef, readSec, writeSec)
}

func (g *Generator) addTableCollectionPath(
	spec *Spec,
	tag, dbID, tableID string,
	table *config.TableConfig,
	cols []database.ColumnInfo,
	recordRef, listSchema *Schema,
	readSec, writeSec []map[string][]string,
) {
	listParams := []Parameter{
		{Name: ".page_size", In: paramInQuery, Description: "Maximum number of records returned", Schema: &Schema{Type: typeInteger, Default: effectivePageSize(table.PageSize)}},
		{Name: ".offset", In: paramInQuery, Description: "Number of records to skip", Schema: &Schema{Type: typeInteger, Default: 0}},
		{Name: ".order_by", In: paramInQuery, Description: "Sort expression (column [ASC|DESC], comma separated)", Schema: &Schema{Type: typeString, Default: table.OrderBy}},
		{Name: ".show_total", In: paramInQuery, Description: "Wrap results with total count and pagination metadata", Schema: &Schema{Type: "boolean", Default: table.ShowTotal}},
	}
	for _, col := range cols {
		listParams = append(listParams, Parameter{
			Name:        strings.ToLower(col.Name),
			In:          paramInQuery,
			Description: "Filter by " + col.Name,
			Schema:      columnToSchema(col),
		})
	}

	collectionPath := "/" + dbID + "/" + tableID
	spec.Paths[collectionPath] = &PathItem{
		Get: &Operation{
			Tags:        []string{tag},
			Summary:     "List or search " + tableID + " records",
			OperationID: sanitizeOpID("list", dbID, tableID),
			Parameters:  listParams,
			Security:    readSec,
			Responses: map[string]Response{
				"200": jsonResponse("Matching records", listSchema),
				"400": errorResponse("Invalid query parameters"),
				"401": errorResponse("Unauthorized"),
				"404": errorResponse("Database or table not found"),
			},
		},
		Post: &Operation{
			Tags:        []string{tag},
			Summary:     "Create a record in " + tableID,
			OperationID: sanitizeOpID("create", dbID, tableID),
			Security:    writeSec,
			RequestBody: &RequestBody{
				Required: true,
				Content: map[string]MediaType{
					mediaTypeJSON: {Schema: recordRef},
				},
			},
			Responses: map[string]Response{
				"200": jsonResponse("Insert execution result", refSchema("ExecResult")),
				"400": errorResponse("Invalid request body"),
				"401": errorResponse("Unauthorized"),
				"404": errorResponse("Database or table not found"),
			},
		},
	}
}

func (g *Generator) addTableItemPath(
	spec *Spec,
	tag, dbID, tableID string,
	table *config.TableConfig,
	recordRef *Schema,
	readSec, writeSec []map[string][]string,
) {
	keyParam := Parameter{
		Name:        "key",
		In:          "path",
		Required:    true,
		Description: fmt.Sprintf("Primary key (%s) value", table.PrimaryKey),
		Schema:      &Schema{Type: typeString},
	}

	itemPath := "/" + dbID + "/" + tableID + "/{key}"
	spec.Paths[itemPath] = &PathItem{
		Get: &Operation{
			Tags:        []string{tag},
			Summary:     "Get " + tableID + " record by primary key",
			OperationID: sanitizeOpID("get", dbID, tableID),
			Parameters:  []Parameter{keyParam},
			Security:    readSec,
			Responses: map[string]Response{
				"200": jsonResponse("Single record", recordRef),
				"401": errorResponse("Unauthorized"),
				"404": errorResponse("Record not found"),
			},
		},
		Put: &Operation{
			Tags:        []string{tag},
			Summary:     "Update " + tableID + " record by primary key",
			OperationID: sanitizeOpID("update", dbID, tableID),
			Parameters:  []Parameter{keyParam},
			Security:    writeSec,
			RequestBody: &RequestBody{
				Required: true,
				Content: map[string]MediaType{
					mediaTypeJSON: {Schema: recordRef},
				},
			},
			Responses: map[string]Response{
				"200": jsonResponse("Update execution result", refSchema("ExecResult")),
				"400": errorResponse("Invalid request body"),
				"401": errorResponse("Unauthorized"),
				"404": errorResponse("Record not found"),
			},
		},
		Delete: &Operation{
			Tags:        []string{tag},
			Summary:     "Delete " + tableID + " record by primary key",
			OperationID: sanitizeOpID("delete", dbID, tableID),
			Parameters:  []Parameter{keyParam},
			Security:    writeSec,
			Responses: map[string]Response{
				"200": jsonResponse("Delete execution result", refSchema("ExecResult")),
				"401": errorResponse("Unauthorized"),
				"404": errorResponse("Record not found"),
			},
		},
	}
}

func (g *Generator) addScriptPaths(spec *Spec, dbID, scriptID string, script *config.ScriptConfig, privateSec []map[string][]string) {
	meta := inspectScript(script)
	tag := "db:" + dbID
	path := fmt.Sprintf("/%s/%s", dbID, scriptID)

	var sec []map[string][]string
	if !script.PublicExec {
		sec = privateSec
	}

	respSchema := buildScriptResponseSchema(meta)
	responses := map[string]Response{
		"200": jsonResponse("Script execution result", respSchema),
		"400": errorResponse("Missing parameter or invalid request"),
		"401": errorResponse("Unauthorized"),
		"404": errorResponse("Database or script not found"),
	}

	patchOp := &Operation{
		Tags:        []string{tag},
		Summary:     "Execute SQL script " + scriptID,
		OperationID: sanitizeOpID("execPatch", dbID, scriptID),
		Security:    sec,
		Responses:   responses,
	}

	if len(meta.params) > 0 {
		props := make(map[string]*Schema, len(meta.params))
		for _, p := range meta.params {
			props[p] = &Schema{Description: "SQL parameter " + p}
		}
		patchOp.RequestBody = &RequestBody{
			Required: true,
			Content: map[string]MediaType{
				mediaTypeJSON: {
					Schema: &Schema{
						Type:       typeObject,
						Properties: props,
						Required:   meta.params,
					},
				},
			},
		}
	}

	item := spec.Paths[path]
	if item == nil {
		item = &PathItem{}
		spec.Paths[path] = item
	}
	item.Patch = patchOp

	// GET executes a script only when no table uses the same object ID.
	if g.cfg.Tables[scriptID] == nil {
		queryParams := make([]Parameter, 0, len(meta.params))
		for _, p := range meta.params {
			queryParams = append(queryParams, Parameter{
				Name:        p,
				In:          paramInQuery,
				Required:    true,
				Description: "SQL parameter " + p,
				Schema:      &Schema{Type: typeString},
			})
		}

		item.Get = &Operation{
			Tags:        []string{tag},
			Summary:     "Execute SQL script " + scriptID + " via GET",
			OperationID: sanitizeOpID("execGet", dbID, scriptID),
			Parameters:  queryParams,
			Security:    sec,
			Responses:   responses,
		}
	}
}

func (g *Generator) buildTableSchema(ctx context.Context, dbID string, table *config.TableConfig) (*Schema, []database.ColumnInfo) {
	if g.introspector != nil {
		cols, err := g.introspector.IntrospectTable(ctx, dbID, table)
		if err == nil && len(cols) > 0 {
			props := make(map[string]*Schema, len(cols))
			for _, col := range cols {
				props[strings.ToLower(col.Name)] = columnToSchema(col)
			}
			return &Schema{
				Type:                 typeObject,
				Properties:           props,
				AdditionalProperties: true,
			}, cols
		}
	}

	props := make(map[string]*Schema)
	if table.PrimaryKey != "" {
		props[strings.ToLower(table.PrimaryKey)] = &Schema{}
	}
	for _, colExpr := range table.ExportedColumns {
		colName := extractColumnAlias(colExpr)
		if colName != "" {
			props[strings.ToLower(colName)] = &Schema{}
		}
	}

	return &Schema{
		Type:                 typeObject,
		Properties:           props,
		AdditionalProperties: true,
	}, nil
}

func (g *Generator) buildTableListResponseSchema(recordRef *Schema, table *config.TableConfig) *Schema {
	arraySchema := &Schema{
		Type:  "array",
		Items: recordRef,
	}
	pagedSchema := &Schema{
		Type: typeObject,
		Properties: map[string]*Schema{
			"total":     {Type: typeInteger},
			"page_size": {Type: typeInteger},
			"offset":    {Type: typeInteger},
			"data":      arraySchema,
		},
		Required: []string{"total", "page_size", "offset", "data"},
	}

	if table.ShowTotal {
		return &Schema{OneOf: []*Schema{pagedSchema, arraySchema}}
	}
	return &Schema{OneOf: []*Schema{arraySchema, pagedSchema}}
}

type exportedStatement struct {
	label   string
	isQuery bool
}

type scriptMetadata struct {
	params   []string
	exported []exportedStatement
}

func inspectScript(script *config.ScriptConfig) scriptMetadata {
	sqlText := strings.TrimSpace(script.SQL)
	if path := strings.TrimSpace(script.Path); path != "" {
		// #nosec G304 -- path comes from operator-configured script path
		if content, err := os.ReadFile(path); err == nil {
			sqlText = string(content)
		}
	}

	if sqlText == "" {
		return scriptMetadata{}
	}

	rawStmts, err := gosplitargs.SplitSQL(sqlText, ";", true)
	if err != nil {
		return scriptMetadata{}
	}

	seenParams := make(map[string]struct{})
	var params []string
	var exported []exportedStatement

	for _, raw := range rawStmts {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}

		label, stmtSQL := database.SplitSQLLabel(trimmed)
		if stmtSQL == "" {
			continue
		}

		_, stmtParams := database.ExtractSQLParameters(stmtSQL, gosqlcrud.SQLite)
		for _, p := range stmtParams {
			if strings.HasPrefix(p, "!") {
				continue
			}
			if _, exists := seenParams[p]; !exists {
				seenParams[p] = struct{}{}
				params = append(params, p)
			}
		}

		if database.ShouldExport(stmtSQL) {
			exported = append(exported, exportedStatement{
				label:   label,
				isQuery: database.IsQuery(stmtSQL),
			})
		}
	}

	return scriptMetadata{
		params:   params,
		exported: exported,
	}
}

func buildScriptResponseSchema(meta scriptMetadata) *Schema {
	if len(meta.exported) == 0 {
		return &Schema{Nullable: true}
	}

	if len(meta.exported) == 1 && meta.exported[0].label == "" {
		return statementResultSchema(meta.exported[0].isQuery)
	}

	props := make(map[string]*Schema, len(meta.exported))
	for _, st := range meta.exported {
		props[st.label] = statementResultSchema(st.isQuery)
	}

	return &Schema{
		Type:       typeObject,
		Properties: props,
	}
}

func statementResultSchema(isQuery bool) *Schema {
	if isQuery {
		return &Schema{
			Type:  "array",
			Items: refSchema("GenericRecord"),
		}
	}
	return refSchema("ExecResult")
}

func columnToSchema(col database.ColumnInfo) *Schema {
	dbType := strings.ToUpper(col.DatabaseType)
	goType := strings.ToLower(col.GoType)
	s := &Schema{Nullable: col.Nullable}

	switch {
	case containsAny(dbType, "INT") || containsAny(goType, "int"):
		s.Type = typeInteger
	case containsAny(dbType, "FLOAT", "DOUBLE", "REAL", "DECIMAL", "NUMERIC", "NUMBER") ||
		containsAny(goType, "float", "decimal"):
		s.Type = "number"
	case containsAny(dbType, "BOOL") || containsAny(goType, "bool"):
		s.Type = "boolean"
	case dbType == "DATE":
		s.Type = typeString
		s.Format = "date"
	case containsAny(dbType, "TIME") || containsAny(goType, "time.time"):
		s.Type = typeString
		s.Format = "date-time"
	default:
		s.Type = typeString
	}

	return s
}

func containsAny(s string, substrs ...string) bool {
	for _, sub := range substrs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func extractColumnAlias(colExpr string) string {
	fields := strings.Fields(colExpr)
	if len(fields) == 0 {
		return ""
	}
	if len(fields) >= 3 && strings.EqualFold(fields[len(fields)-2], "AS") {
		return fields[len(fields)-1]
	}
	return fields[0]
}

func effectivePageSize(pageSize int) int {
	if pageSize > 0 {
		return pageSize
	}
	return 100
}

func (g *Generator) buildSecuritySchemes() map[string]*SecurityScheme {
	schemes := map[string]*SecurityScheme{
		defaultSecuritySchemeName: {
			Type:        "http",
			Scheme:      "bearer",
			Description: "Access token provided via Authorization header (Bearer <token> or raw <token>)",
		},
	}

	for _, name := range sortedKeys(g.cfg.Web.OpenAPI.SecuritySchemes) {
		sc := g.cfg.Web.OpenAPI.SecuritySchemes[name]
		if sc == nil {
			continue
		}
		schemes[name] = convertSecurityScheme(sc)
	}

	return schemes
}

func convertSecurityScheme(sc *config.SecuritySchemeConfig) *SecurityScheme {
	return &SecurityScheme{
		Type:             sc.Type,
		Description:      sc.Description,
		Name:             sc.Name,
		In:               sc.In,
		Scheme:           sc.Scheme,
		BearerFormat:     sc.BearerFormat,
		Flows:            convertOAuthFlows(sc.Flows),
		OpenIDConnectURL: sc.OpenIDConnectURL,
	}
}

func convertOAuthFlows(flows *config.OAuthFlowsConfig) *OAuthFlows {
	if flows == nil {
		return nil
	}
	return &OAuthFlows{
		Implicit:          convertOAuthFlow(flows.Implicit),
		Password:          convertOAuthFlow(flows.Password),
		ClientCredentials: convertOAuthFlow(flows.ClientCredentials),
		AuthorizationCode: convertOAuthFlow(flows.AuthorizationCode),
	}
}

func convertOAuthFlow(flow *config.OAuthFlowConfig) *OAuthFlow {
	if flow == nil {
		return nil
	}
	scopes := make(map[string]string, len(flow.Scopes))
	maps.Copy(scopes, flow.Scopes)
	return &OAuthFlow{
		AuthorizationURL: flow.AuthorizationURL,
		TokenURL:         flow.TokenURL,
		RefreshURL:       flow.RefreshURL,
		Scopes:           scopes,
	}
}

func (g *Generator) privateSecurity(schemes map[string]*SecurityScheme) []map[string][]string {
	if len(g.cfg.Web.OpenAPI.Security) > 0 {
		return cloneSecurityRequirements(g.cfg.Web.OpenAPI.Security)
	}

	names := make([]string, 0, len(schemes))
	if _, ok := schemes[defaultSecuritySchemeName]; ok {
		names = append(names, defaultSecuritySchemeName)
	}
	for _, name := range sortedKeys(schemes) {
		if name != defaultSecuritySchemeName {
			names = append(names, name)
		}
	}

	out := make([]map[string][]string, 0, len(names))
	for _, name := range names {
		out = append(out, map[string][]string{name: {}})
	}
	return out
}

func cloneSecurityRequirements(reqs []map[string][]string) []map[string][]string {
	out := make([]map[string][]string, 0, len(reqs))
	for _, req := range reqs {
		cloned := make(map[string][]string, len(req))
		for name, scopes := range req {
			if len(scopes) == 0 {
				cloned[name] = []string{}
				continue
			}
			cloned[name] = slices.Clone(scopes)
		}
		out = append(out, cloned)
	}
	return out
}

func refSchema(name string) *Schema {
	return &Schema{Ref: "#/components/schemas/" + name}
}

func jsonResponse(description string, schema *Schema) Response {
	return Response{
		Description: description,
		Content: map[string]MediaType{
			mediaTypeJSON: {Schema: schema},
		},
	}
}

func errorResponse(description string) Response {
	return jsonResponse(description, refSchema("ErrorResponse"))
}

func sanitizeSchemaName(raw string) string {
	return sanitizeIdentifier(raw)
}

func sanitizeOpID(verb, dbID, objID string) string {
	return sanitizeIdentifier(verb + "_" + dbID + "_" + objID)
}

func sanitizeIdentifier(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	keys := slices.Collect(maps.Keys(m))
	slices.Sort(keys)
	return keys
}
