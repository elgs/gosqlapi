package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/elgs/gosqlapi/internal/auth"
	"github.com/elgs/gosqlapi/internal/database"
	"github.com/elgs/gosqlapi/internal/openapi"
)

func (s *Server) handleHealth(c fiber.Ctx) error {
	return c.Status(http.StatusOK).JSON(fiber.Map{
		"status":  "ok",
		"version": s.version,
	})
}

func (s *Server) handleOpenAPIJSON(c fiber.Ctx) error {
	spec := s.openapiGen.Generate(c.Context(), c.BaseURL())
	data, err := spec.MarshalJSONBytes()
	if err != nil {
		return s.writeJSONError(c, http.StatusInternalServerError, err.Error())
	}

	c.Set(fiber.HeaderContentType, "application/json; charset=utf-8")
	return c.Status(http.StatusOK).Send(data)
}

func (s *Server) handleOpenAPIYAML(c fiber.Ctx) error {
	spec := s.openapiGen.Generate(c.Context(), c.BaseURL())
	data, err := spec.MarshalYAMLBytes()
	if err != nil {
		return s.writeJSONError(c, http.StatusInternalServerError, err.Error())
	}

	c.Set(fiber.HeaderContentType, "application/yaml; charset=utf-8")
	return c.Status(http.StatusOK).Send(data)
}

func (s *Server) handleOpenAPIDocs(c fiber.Ctx) error {
	html := openapi.DocsHTML(
		s.cfg.Web.OpenAPI.Title,
		s.cfg.Web.OpenAPI.SpecPath,
		openapi.OAuth2RedirectPath(s.cfg.Web.OpenAPI.DocsPath),
	)
	c.Set(fiber.HeaderContentType, "text/html; charset=utf-8")
	return c.Status(http.StatusOK).SendString(html)
}

func (s *Server) handleOpenAPIOAuth2Redirect(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, "text/html; charset=utf-8")
	return c.Status(http.StatusOK).SendString(openapi.OAuth2RedirectHTML())
}

func (s *Server) handleClearTokens(c fiber.Ctx) error {
	token := extractBearerToken(c.Get(fiber.HeaderAuthorization))
	if !s.cfg.CacheTokens || token == "" {
		return s.writeJSONError(c, http.StatusBadRequest, "token caching disabled or token missing")
	}

	s.authorizer.ClearToken(token)
	return c.Status(http.StatusOK).JSON(fiber.Map{"success": "token cleared"})
}

func (s *Server) handleObject(c fiber.Ctx) error {
	token := extractBearerToken(c.Get(fiber.HeaderAuthorization))
	databaseID := c.Params("db")

	if s.cfg.CacheTokens && databaseID == ".clear-tokens" && token != "" {
		s.authorizer.ClearToken(token)
		return c.Status(http.StatusOK).JSON(fiber.Map{"success": "token cleared"})
	}

	db, err := s.dbManager.Get(databaseID)
	if err != nil {
		if errors.Is(err, database.ErrDatabaseNotFound) {
			return s.writeJSONError(c, http.StatusNotFound, err.Error())
		}
		return s.writeJSONError(c, http.StatusInternalServerError, err.Error())
	}

	objectID := c.Params("obj")
	methodUpper := strings.ToUpper(c.Method())

	origin, err := parseOriginHostname(c.Get(fiber.HeaderOrigin))
	if err != nil {
		return s.writeJSONError(c, http.StatusBadRequest, err.Error())
	}

	referer, err := parseOriginHostname(c.Get(fiber.HeaderReferer))
	if err != nil {
		return s.writeJSONError(c, http.StatusBadRequest, err.Error())
	}

	if err := s.authorizer.Authorize(c.Context(), auth.Request{
		Method:     methodUpper,
		Token:      token,
		DatabaseID: databaseID,
		ObjectID:   objectID,
		Origin:     origin,
		Referer:    referer,
	}); err != nil {
		return s.writeJSONError(c, http.StatusUnauthorized, err.Error())
	}

	params, err := s.parseParams(c)
	if err != nil {
		return s.writeJSONError(c, http.StatusBadRequest, err.Error())
	}

	var result any
	if methodUpper == http.MethodPatch || (methodUpper == http.MethodGet && s.cfg.Tables[objectID] == nil) {
		result, err = s.executeScript(c, db, objectID, params)
	} else {
		result, err = s.executeTable(c.Context(), db, databaseID, objectID, c.Params("key"), methodUpper, params)
	}

	if err != nil {
		return s.handleDomainError(c, err)
	}

	jsonData, err := json.Marshal(result)
	if err != nil {
		return s.writeJSONError(c, http.StatusInternalServerError, err.Error())
	}

	c.Set(fiber.HeaderContentType, "application/json; charset=utf-8")
	return c.Status(http.StatusOK).Send(jsonData)
}

func (s *Server) executeScript(c fiber.Ctx, db *database.Database, objectID string, params map[string]any) (any, error) {
	scriptState := s.scripts[objectID]
	if scriptState == nil {
		return nil, fmt.Errorf("%w: script %s not found", auth.ErrObjectNotFound, objectID)
	}

	statements, err := scriptState.StatementsFor(db, s.cfg.DevMode)
	if err != nil {
		return nil, err
	}

	metaGetter := func(key string) string {
		switch key {
		case "host":
			return c.Host()
		case "remote_addr":
			return database.ExtractIPAddressFromHost(c.RequestCtx().RemoteAddr().String())
		case "method":
			return c.Method()
		case "path":
			return c.Path()
		case "query":
			return string(c.Request().URI().QueryString())
		case "user_agent":
			return c.Get(fiber.HeaderUserAgent)
		case "referer":
			return c.Get(fiber.HeaderReferer)
		default:
			return c.Get(key)
		}
	}

	return db.RunExec(c.Context(), statements, params, metaGetter)
}

func (s *Server) executeTable(ctx context.Context, db *database.Database, databaseID, objectID, dataID, methodUpper string, params map[string]any) (any, error) {
	table := s.cfg.Tables[objectID]
	if table == nil {
		return nil, fmt.Errorf("%w: table %s not found", auth.ErrObjectNotFound, objectID)
	}

	res, err := db.RunTable(ctx, methodUpper, table, dataID, params)
	if err != nil {
		if errors.Is(err, database.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: record %s not found for database %s and object %s", database.ErrRecordNotFound, dataID, databaseID, objectID)
		}
		return nil, err
	}

	return res, nil
}

func (s *Server) parseParams(c fiber.Ctx) (map[string]any, error) {
	rawQuery := string(c.Request().URI().QueryString())
	queryValues, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, fmt.Errorf("parsing query string: %w", err)
	}

	params := database.ValuesToMap(false, s.cfg.NullValue, queryValues)

	body := c.Body()
	if len(body) > 0 {
		var bodyData map[string]any
		if err := json.Unmarshal(body, &bodyData); err != nil {
			return nil, errors.New("invalid JSON in request body")
		}
		maps.Copy(params, bodyData)
	}

	return params, nil
}

func (s *Server) handleDomainError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, database.ErrDatabaseNotFound),
		errors.Is(err, database.ErrRecordNotFound),
		errors.Is(err, auth.ErrObjectNotFound):
		return s.writeJSONError(c, http.StatusNotFound, err.Error())
	case errors.Is(err, auth.ErrAccessDenied):
		return s.writeJSONError(c, http.StatusUnauthorized, err.Error())
	case errors.Is(err, database.ErrInvalidInput),
		errors.Is(err, database.ErrMissingParameter),
		errors.Is(err, database.ErrEmptyScript),
		errors.Is(err, database.ErrMethodNotSupported):
		return s.writeJSONError(c, http.StatusBadRequest, err.Error())
	default:
		return s.writeJSONError(c, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) writeJSONError(c fiber.Ctx, statusCode int, msg string) error {
	if statusCode >= http.StatusInternalServerError {
		s.logger.ErrorContext(c.Context(), "request failed", "status", statusCode, "error", msg)
	}

	return c.Status(statusCode).JSON(fiber.Map{"error": msg})
}

func extractBearerToken(headerVal string) string {
	if len(headerVal) >= 7 && strings.EqualFold(headerVal[:7], "bearer ") {
		return strings.TrimSpace(headerVal[7:])
	}
	return headerVal
}

func parseOriginHostname(raw string) (string, error) {
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return "", err
		}
		return parsed.Hostname(), nil
	}
	return raw, nil
}
