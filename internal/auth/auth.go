// Package auth evaluates public/private and token-based access rules for tables and scripts.
package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/elgs/gosplitargs"
	"github.com/elgs/gosqlcrud"

	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
)

var (
	// ErrAccessDenied is returned when a request lacks valid token or origin authorization.
	ErrAccessDenied = errors.New("access denied")
	// ErrObjectNotFound is returned when the requested table or script does not exist for the database.
	ErrObjectNotFound = errors.New("object not found")
)

// Request captures the authorization attributes of an incoming API call.
type Request struct {
	Method     string
	Token      string
	DatabaseID string
	ObjectID   string
	Origin     string
	Referer    string
}

// Authorizer validates request permissions against static or database-managed tokens.
type Authorizer struct {
	tables        map[string]*config.TableConfig
	scripts       map[string]*config.ScriptConfig
	tokens        map[string][]*config.AccessConfig
	managedTokens *config.ManagedTokensConfig
	cacheTokens   bool
	dbMgr         *database.Manager
	tokenQuery    string

	tokenCache   map[string][]*config.AccessConfig
	tokenCacheMu sync.RWMutex
}

// NewAuthorizer constructs an Authorizer and prepares the managed-token SQL query when configured.
func NewAuthorizer(cfg *config.Config, dbMgr *database.Manager) (*Authorizer, error) {
	a := &Authorizer{
		tables:        cfg.Tables,
		scripts:       cfg.Scripts,
		tokens:        cfg.Tokens,
		managedTokens: cfg.ManagedTokens,
		cacheTokens:   cfg.CacheTokens,
		dbMgr:         dbMgr,
		tokenCache:    make(map[string][]*config.AccessConfig),
	}

	if err := a.buildTokenQuery(); err != nil {
		return nil, err
	}

	return a, nil
}

func (a *Authorizer) buildTokenQuery() error {
	if a.managedTokens == nil {
		return nil
	}

	query := a.managedTokens.Query
	if a.managedTokens.QueryPath != "" {
		content, err := os.ReadFile(a.managedTokens.QueryPath)
		if err != nil {
			return fmt.Errorf("reading managed_tokens.query_path %q: %w", a.managedTokens.QueryPath, err)
		}
		query = string(content)
	}

	if query == "" {
		query = fmt.Sprintf(`SELECT
			%s AS "target_database",
			%s AS "target_objects",
			%s AS "read_private",
			%s AS "write_private",
			%s AS "exec_private",
			%s AS "allowed_origins"
			FROM %s WHERE %s=?token?`,
			a.managedTokens.TargetDatabase,
			a.managedTokens.TargetObjects,
			a.managedTokens.ReadPrivate,
			a.managedTokens.WritePrivate,
			a.managedTokens.ExecPrivate,
			a.managedTokens.AllowedOrigins,
			a.managedTokens.TableName,
			a.managedTokens.Token,
		)
	}

	tokenDB, err := a.dbMgr.Get(a.managedTokens.Database)
	if err != nil {
		return fmt.Errorf("initializing managed_tokens database %q: %w", a.managedTokens.Database, err)
	}

	placeholder := gosqlcrud.GetPlaceHolder(0, tokenDB.DBType())
	query = strings.ReplaceAll(query, "?token?", placeholder)

	qs, err := gosplitargs.SplitSQL(query, ";", true)
	if err != nil {
		return fmt.Errorf("splitting managed_tokens query: %w", err)
	}
	if len(qs) == 0 {
		return errors.New("no managed_tokens query found")
	}

	a.tokenQuery = qs[0]

	return nil
}

// Authorize checks whether req is permitted on the target object.
func (a *Authorizer) Authorize(req Request) error {
	methodUpper := strings.ToUpper(req.Method)

	allowedPublic, err := a.checkPublicAccess(methodUpper, req.DatabaseID, req.ObjectID)
	if err != nil {
		return err
	}
	if allowedPublic {
		return nil
	}

	if a.managedTokens != nil {
		return a.authorizeManaged(methodUpper, req)
	}

	accesses := a.lookupStaticToken(req.Token)
	if len(accesses) == 0 {
		return ErrAccessDenied
	}

	return a.hasAccess(methodUpper, accesses, req.DatabaseID, req.ObjectID, req.Origin, req.Referer)
}

func (a *Authorizer) checkPublicAccess(methodUpper, databaseID, objectID string) (bool, error) {
	if a.isScriptCall(methodUpper, objectID) {
		script := a.scripts[objectID]
		if script == nil || (script.Database != "" && script.Database != databaseID) {
			return false, fmt.Errorf("%w: script %s", ErrObjectNotFound, objectID)
		}
		return script.PublicExec, nil
	}

	table := a.tables[objectID]
	if table == nil || (table.Database != "" && table.Database != databaseID) {
		return false, fmt.Errorf("%w: table %s", ErrObjectNotFound, objectID)
	}
	if table.PublicRead && methodUpper == http.MethodGet {
		return true, nil
	}
	if table.PublicWrite && isWriteMethod(methodUpper) {
		return true, nil
	}

	return false, nil
}

func (a *Authorizer) authorizeManaged(methodUpper string, req Request) error {
	if a.cacheTokens {
		a.tokenCacheMu.RLock()
		cached, ok := a.tokenCache[req.Token]
		a.tokenCacheMu.RUnlock()
		if ok {
			return a.hasAccess(methodUpper, cached, req.DatabaseID, req.ObjectID, req.Origin, req.Referer)
		}
	}

	managedDB, err := a.dbMgr.Get(a.managedTokens.Database)
	if err != nil {
		return err
	}

	conn, err := managedDB.GetConn()
	if err != nil {
		return err
	}

	var rows []config.AccessConfig
	if err := gosqlcrud.QueryToStructs(conn, &rows, a.tokenQuery, req.Token); err != nil {
		return fmt.Errorf("querying managed tokens: %w", err)
	}

	accesses := make([]*config.AccessConfig, len(rows))
	for i := range rows {
		rows[i].TargetObjectArray = strings.Fields(rows[i].TargetObjects)
		rows[i].AllowedOriginArray = strings.Fields(rows[i].AllowedOrigins)
		accesses[i] = &rows[i]
	}

	if a.cacheTokens {
		a.tokenCacheMu.Lock()
		a.tokenCache[req.Token] = accesses
		a.tokenCacheMu.Unlock()
	}

	return a.hasAccess(methodUpper, accesses, req.DatabaseID, req.ObjectID, req.Origin, req.Referer)
}

// ClearToken removes a cached managed token entry.
func (a *Authorizer) ClearToken(token string) {
	if !a.cacheTokens || token == "" {
		return
	}

	a.tokenCacheMu.Lock()
	delete(a.tokenCache, token)
	a.tokenCacheMu.Unlock()
}

func (a *Authorizer) lookupStaticToken(token string) []*config.AccessConfig {
	var matched []*config.AccessConfig
	for candidate, accesses := range a.tokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			matched = accesses
		}
	}

	return matched
}

func (a *Authorizer) isScriptCall(methodUpper, objectID string) bool {
	return methodUpper == http.MethodPatch || (methodUpper == http.MethodGet && a.tables[objectID] == nil)
}

func isWriteMethod(methodUpper string) bool {
	return methodUpper == http.MethodPost || methodUpper == http.MethodPut || methodUpper == http.MethodDelete
}

func (a *Authorizer) hasAccess(methodUpper string, accesses []*config.AccessConfig, databaseID, objectID, origin, referer string) error {
	for _, access := range accesses {
		if (access.TargetDatabase == databaseID || access.TargetDatabase == "*") &&
			(slices.Contains(access.TargetObjectArray, objectID) || slices.Contains(access.TargetObjectArray, "*")) &&
			OriginOK(origin, referer, access.AllowedOriginArray) {
			if a.methodPermitted(methodUpper, objectID, access) {
				return nil
			}
		}
	}

	return fmt.Errorf("%w: token not allowed for database %s and object %s", ErrAccessDenied, databaseID, objectID)
}

func (a *Authorizer) methodPermitted(methodUpper, objectID string, access *config.AccessConfig) bool {
	switch methodUpper {
	case http.MethodPatch:
		return access.ExecPrivate
	case http.MethodGet:
		if a.tables[objectID] == nil {
			return access.ExecPrivate
		}
		return access.ReadPrivate
	case http.MethodPost, http.MethodPut, http.MethodDelete:
		return access.WritePrivate
	default:
		return false
	}
}

// HostMatch checks whether host matches hostPattern, supporting leading "*" wildcards.
func HostMatch(host, hostPattern string) bool {
	if host == hostPattern {
		return true
	}
	if suffix, ok := strings.CutPrefix(hostPattern, "*"); ok {
		return strings.HasSuffix(host, suffix)
	}
	return false
}

// OriginOK reports whether either origin or referer matches any pattern in allowedOrigins.
func OriginOK(origin, referer string, allowedOrigins []string) bool {
	for _, allowed := range allowedOrigins {
		if HostMatch(origin, allowed) || HostMatch(referer, allowed) {
			return true
		}
	}
	return false
}
