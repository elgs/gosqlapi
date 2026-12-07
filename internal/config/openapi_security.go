package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
)

const (
	securityTypeAPIKey        = "apiKey"
	securityTypeHTTP          = "http"
	securityTypeOAuth2        = "oauth2"
	securityTypeOpenIDConnect = "openIdConnect"
	defaultSecuritySchemeName = "bearerAuth"
)

// SecuritySchemeConfig configures an OpenAPI 3.0.3 Security Scheme Object.
type SecuritySchemeConfig struct {
	Type             string            `json:"type" yaml:"type" mapstructure:"type"`
	Description      string            `json:"description,omitempty" yaml:"description,omitempty" mapstructure:"description"`
	Name             string            `json:"name,omitempty" yaml:"name,omitempty" mapstructure:"name"`
	In               string            `json:"in,omitempty" yaml:"in,omitempty" mapstructure:"in"`
	Scheme           string            `json:"scheme,omitempty" yaml:"scheme,omitempty" mapstructure:"scheme"`
	BearerFormat     string            `json:"bearer_format,omitempty" yaml:"bearer_format,omitempty" mapstructure:"bearer_format"`
	Flows            *OAuthFlowsConfig `json:"flows,omitempty" yaml:"flows,omitempty" mapstructure:"flows"`
	OpenIDConnectURL string            `json:"open_id_connect_url,omitempty" yaml:"open_id_connect_url,omitempty" mapstructure:"open_id_connect_url"`
}

// OAuthFlowsConfig configures supported OAuth 2.0 flows for an oauth2 security scheme.
type OAuthFlowsConfig struct {
	Implicit          *OAuthFlowConfig `json:"implicit,omitempty" yaml:"implicit,omitempty" mapstructure:"implicit"`
	Password          *OAuthFlowConfig `json:"password,omitempty" yaml:"password,omitempty" mapstructure:"password"`
	ClientCredentials *OAuthFlowConfig `json:"client_credentials,omitempty" yaml:"client_credentials,omitempty" mapstructure:"client_credentials"`
	AuthorizationCode *OAuthFlowConfig `json:"authorization_code,omitempty" yaml:"authorization_code,omitempty" mapstructure:"authorization_code"`
}

// OAuthFlowConfig configures URLs and scopes for a single OAuth 2.0 flow.
type OAuthFlowConfig struct {
	AuthorizationURL string            `json:"authorization_url,omitempty" yaml:"authorization_url,omitempty" mapstructure:"authorization_url"`
	TokenURL         string            `json:"token_url,omitempty" yaml:"token_url,omitempty" mapstructure:"token_url"`
	RefreshURL       string            `json:"refresh_url,omitempty" yaml:"refresh_url,omitempty" mapstructure:"refresh_url"`
	Scopes           map[string]string `json:"scopes,omitempty" yaml:"scopes,omitempty" mapstructure:"scopes"`
}

// overlayRawOpenAPISecurity re-decodes web.openapi.security_schemes and web.openapi.security
// directly from the raw configuration payload so Viper's key lowercasing and dot-splitting
// do not corrupt mixed-case scheme names or dotted OAuth2 scopes (e.g. "User.Read").
func overlayRawOpenAPISecurity(openapiCfg *OpenAPIConfig, rawData []byte, format string) error {
	root, err := decodeRawConfigMap(rawData, format)
	if err != nil {
		return err
	}

	webMap, ok := lookupMapInsensitive(root, "web")
	if !ok {
		return nil
	}
	openapiMap, ok := lookupMapInsensitive(webMap, "openapi")
	if !ok {
		return nil
	}

	if rawSchemes, found := lookupAnyInsensitive(openapiMap, "security_schemes", "securitySchemes"); found {
		schemes, err := parseRawSecuritySchemes(rawSchemes)
		if err != nil {
			return fmt.Errorf("web.openapi.security_schemes: %w", err)
		}
		openapiCfg.SecuritySchemes = schemes
	}

	if rawSecurity, found := lookupAnyInsensitive(openapiMap, "security"); found {
		security, err := parseRawSecurityRequirements(rawSecurity)
		if err != nil {
			return fmt.Errorf("web.openapi.security: %w", err)
		}
		openapiCfg.Security = security
	}

	return nil
}

func decodeRawConfigMap(rawData []byte, format string) (map[string]any, error) {
	var root map[string]any

	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		if err := json.Unmarshal(rawData, &root); err != nil {
			return nil, fmt.Errorf("decoding raw json config: %w", err)
		}
	case "yaml", "yml":
		if err := yaml.Unmarshal(rawData, &root); err != nil {
			return nil, fmt.Errorf("decoding raw yaml config: %w", err)
		}
	case "toml":
		if err := toml.Unmarshal(rawData, &root); err != nil {
			return nil, fmt.Errorf("decoding raw toml config: %w", err)
		}
	default:
		return nil, nil
	}

	return root, nil
}

func lookupAnyInsensitive(m map[string]any, keys ...string) (any, bool) {
	for _, want := range keys {
		if val, ok := m[want]; ok {
			return val, true
		}
	}
	for k, val := range m {
		for _, want := range keys {
			if strings.EqualFold(k, want) {
				return val, true
			}
		}
	}
	return nil, false
}

func lookupMapInsensitive(m map[string]any, keys ...string) (map[string]any, bool) {
	raw, ok := lookupAnyInsensitive(m, keys...)
	if !ok || raw == nil {
		return nil, false
	}
	sub, ok := toStringAnyMap(raw)
	return sub, ok
}

func toStringAnyMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			ks, ok := k.(string)
			if !ok {
				return nil, false
			}
			out[ks] = val
		}
		return out, true
	default:
		return nil, false
	}
}

func parseRawSecuritySchemes(raw any) (map[string]*SecuritySchemeConfig, error) {
	if raw == nil {
		return nil, nil
	}
	rawMap, ok := toStringAnyMap(raw)
	if !ok {
		return nil, fmt.Errorf("expected object, got %T", raw)
	}

	schemes := make(map[string]*SecuritySchemeConfig, len(rawMap))
	for name, entry := range rawMap {
		if entry == nil {
			schemes[name] = nil
			continue
		}
		entryMap, ok := toStringAnyMap(entry)
		if !ok {
			return nil, fmt.Errorf("scheme %q: expected object, got %T", name, entry)
		}
		scheme, err := parseRawSecurityScheme(entryMap)
		if err != nil {
			return nil, fmt.Errorf("scheme %q: %w", name, err)
		}
		schemes[name] = scheme
	}

	return schemes, nil
}

func parseRawSecurityScheme(m map[string]any) (*SecuritySchemeConfig, error) {
	var out SecuritySchemeConfig
	var err error

	if out.Type, err = readOptionalString(m, "type"); err != nil {
		return nil, err
	}
	if out.Description, err = readOptionalString(m, "description"); err != nil {
		return nil, err
	}
	if out.Name, err = readOptionalString(m, "name"); err != nil {
		return nil, err
	}
	if out.In, err = readOptionalString(m, "in"); err != nil {
		return nil, err
	}
	if out.Scheme, err = readOptionalString(m, "scheme"); err != nil {
		return nil, err
	}
	if out.BearerFormat, err = readOptionalString(m, "bearer_format", "bearerFormat"); err != nil {
		return nil, err
	}
	if out.OpenIDConnectURL, err = readOptionalString(m, "open_id_connect_url", "openIdConnectUrl"); err != nil {
		return nil, err
	}

	if rawFlows, ok := lookupAnyInsensitive(m, "flows"); ok && rawFlows != nil {
		flowsMap, ok := toStringAnyMap(rawFlows)
		if !ok {
			return nil, fmt.Errorf("flows: expected object, got %T", rawFlows)
		}
		flows, err := parseRawOAuthFlows(flowsMap)
		if err != nil {
			return nil, fmt.Errorf("flows: %w", err)
		}
		out.Flows = flows
	}

	return &out, nil
}

func parseRawOAuthFlows(m map[string]any) (*OAuthFlowsConfig, error) {
	var flows OAuthFlowsConfig
	var err error

	if flows.Implicit, err = parseOptionalFlow(m, "implicit"); err != nil {
		return nil, err
	}
	if flows.Password, err = parseOptionalFlow(m, "password"); err != nil {
		return nil, err
	}
	if flows.ClientCredentials, err = parseOptionalFlow(m, "client_credentials", "clientCredentials"); err != nil {
		return nil, err
	}
	if flows.AuthorizationCode, err = parseOptionalFlow(m, "authorization_code", "authorizationCode"); err != nil {
		return nil, err
	}

	return &flows, nil
}

func parseOptionalFlow(m map[string]any, keys ...string) (*OAuthFlowConfig, error) {
	raw, ok := lookupAnyInsensitive(m, keys...)
	if !ok || raw == nil {
		return nil, nil
	}
	flowMap, ok := toStringAnyMap(raw)
	if !ok {
		return nil, fmt.Errorf("%s: expected object, got %T", keys[0], raw)
	}

	var flow OAuthFlowConfig
	var err error

	if flow.AuthorizationURL, err = readOptionalString(flowMap, "authorization_url", "authorizationUrl"); err != nil {
		return nil, fmt.Errorf("%s: %w", keys[0], err)
	}
	if flow.TokenURL, err = readOptionalString(flowMap, "token_url", "tokenUrl"); err != nil {
		return nil, fmt.Errorf("%s: %w", keys[0], err)
	}
	if flow.RefreshURL, err = readOptionalString(flowMap, "refresh_url", "refreshUrl"); err != nil {
		return nil, fmt.Errorf("%s: %w", keys[0], err)
	}

	if rawScopes, ok := lookupAnyInsensitive(flowMap, "scopes"); ok && rawScopes != nil {
		scopesMap, ok := toStringAnyMap(rawScopes)
		if !ok {
			return nil, fmt.Errorf("%s.scopes: expected object, got %T", keys[0], rawScopes)
		}
		scopes := make(map[string]string, len(scopesMap))
		for k, v := range scopesMap {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("%s.scopes[%q]: expected string, got %T", keys[0], k, v)
			}
			scopes[k] = s
		}
		flow.Scopes = scopes
	}

	return &flow, nil
}

func parseRawSecurityRequirements(raw any) ([]map[string][]string, error) {
	if raw == nil {
		return nil, nil
	}

	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case []map[string]any:
		items = make([]any, len(v))
		for i, item := range v {
			items[i] = item
		}
	default:
		return nil, fmt.Errorf("expected array, got %T", raw)
	}

	reqs := make([]map[string][]string, 0, len(items))
	for idx, item := range items {
		reqMap, ok := toStringAnyMap(item)
		if !ok {
			return nil, fmt.Errorf("entry %d: expected object, got %T", idx, item)
		}
		req := make(map[string][]string, len(reqMap))
		for schemeName, rawScopes := range reqMap {
			scopes, err := parseStringSlice(rawScopes)
			if err != nil {
				return nil, fmt.Errorf("entry %d scheme %q: %w", idx, schemeName, err)
			}
			req[schemeName] = scopes
		}
		reqs = append(reqs, req)
	}

	return reqs, nil
}

func parseStringSlice(raw any) ([]string, error) {
	if raw == nil {
		return []string{}, nil
	}

	switch s := raw.(type) {
	case []string:
		if s == nil {
			return []string{}, nil
		}
		return s, nil
	case []any:
		out := make([]string, 0, len(s))
		for i, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("scope[%d]: expected string, got %T", i, item)
			}
			out = append(out, str)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("expected array of strings, got %T", raw)
	}
}

func readOptionalString(m map[string]any, keys ...string) (string, error) {
	raw, ok := lookupAnyInsensitive(m, keys...)
	if !ok || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s: expected string, got %T", keys[0], raw)
	}
	return s, nil
}

func (c *Config) validateOpenAPISecurity() error {
	for name, scheme := range c.Web.OpenAPI.SecuritySchemes {
		if strings.TrimSpace(name) == "" {
			return errors.New("web.openapi.security_schemes: scheme name must not be empty")
		}
		if scheme == nil {
			return fmt.Errorf("web.openapi.security_schemes[%q]: scheme must not be null", name)
		}
		if err := validateSecurityScheme(name, scheme); err != nil {
			return err
		}
	}

	return validateSecurityRequirements(c.Web.OpenAPI.SecuritySchemes, c.Web.OpenAPI.Security)
}

func validateSecurityScheme(name string, scheme *SecuritySchemeConfig) error {
	switch scheme.Type {
	case securityTypeAPIKey:
		if strings.TrimSpace(scheme.Name) == "" {
			return fmt.Errorf("web.openapi.security_schemes[%q]: name is required for apiKey", name)
		}
		switch scheme.In {
		case "query", "header", "cookie":
			return nil
		default:
			return fmt.Errorf("web.openapi.security_schemes[%q]: in must be query, header, or cookie", name)
		}
	case securityTypeHTTP:
		if strings.TrimSpace(scheme.Scheme) == "" {
			return fmt.Errorf("web.openapi.security_schemes[%q]: scheme is required for http", name)
		}
		return nil
	case securityTypeOAuth2:
		return validateOAuth2Scheme(name, scheme.Flows)
	case securityTypeOpenIDConnect:
		return validateRequiredURL(fmt.Sprintf("web.openapi.security_schemes[%q]", name), "open_id_connect_url", scheme.OpenIDConnectURL)
	default:
		return fmt.Errorf("web.openapi.security_schemes[%q]: unsupported type %q", name, scheme.Type)
	}
}

func validateOAuth2Scheme(name string, flows *OAuthFlowsConfig) error {
	if flows == nil {
		return fmt.Errorf("web.openapi.security_schemes[%q]: flows is required for oauth2", name)
	}
	if flows.Implicit == nil && flows.Password == nil && flows.ClientCredentials == nil && flows.AuthorizationCode == nil {
		return fmt.Errorf("web.openapi.security_schemes[%q]: at least one oauth2 flow must be configured", name)
	}

	checks := []struct {
		flowName    string
		flow        *OAuthFlowConfig
		needAuthURL bool
		needTokURL  bool
	}{
		{"implicit", flows.Implicit, true, false},
		{"password", flows.Password, false, true},
		{"client_credentials", flows.ClientCredentials, false, true},
		{"authorization_code", flows.AuthorizationCode, true, true},
	}

	for _, check := range checks {
		if check.flow == nil {
			continue
		}
		if err := validateOAuthFlow(name, check.flowName, check.flow, check.needAuthURL, check.needTokURL); err != nil {
			return err
		}
	}

	return nil
}

func validateOAuthFlow(schemeName, flowName string, flow *OAuthFlowConfig, needAuthURL, needTokURL bool) error {
	prefix := fmt.Sprintf("web.openapi.security_schemes[%q].flows.%s", schemeName, flowName)

	if needAuthURL {
		if err := validateRequiredURL(prefix, "authorization_url", flow.AuthorizationURL); err != nil {
			return err
		}
	} else if flow.AuthorizationURL != "" {
		if err := validateOptionalURL(prefix, "authorization_url", flow.AuthorizationURL); err != nil {
			return err
		}
	}

	if needTokURL {
		if err := validateRequiredURL(prefix, "token_url", flow.TokenURL); err != nil {
			return err
		}
	} else if flow.TokenURL != "" {
		if err := validateOptionalURL(prefix, "token_url", flow.TokenURL); err != nil {
			return err
		}
	}

	if flow.RefreshURL != "" {
		if err := validateOptionalURL(prefix, "refresh_url", flow.RefreshURL); err != nil {
			return err
		}
	}

	return nil
}

func validateRequiredURL(contextName, fieldName, raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%s: %s is required", contextName, fieldName)
	}
	return validateOptionalURL(contextName, fieldName, raw)
}

func validateOptionalURL(contextName, fieldName, raw string) error {
	if _, err := url.Parse(raw); err != nil {
		return fmt.Errorf("%s: invalid %s %q: %w", contextName, fieldName, raw, err)
	}
	return nil
}

func validateSecurityRequirements(schemes map[string]*SecuritySchemeConfig, reqs []map[string][]string) error {
	for i, req := range reqs {
		for schemeName, scopes := range req {
			schemeType, ok := resolveSchemeType(schemes, schemeName)
			if !ok {
				return fmt.Errorf("web.openapi.security[%d]: unknown security scheme %q", i, schemeName)
			}
			if len(scopes) > 0 && schemeType != securityTypeOAuth2 && schemeType != securityTypeOpenIDConnect {
				return fmt.Errorf("web.openapi.security[%d]: scopes are only valid for oauth2 or openIdConnect schemes, not %q (%s)", i, schemeName, schemeType)
			}
		}
	}
	return nil
}

func resolveSchemeType(schemes map[string]*SecuritySchemeConfig, name string) (string, bool) {
	if scheme, ok := schemes[name]; ok && scheme != nil {
		return scheme.Type, true
	}
	if name == defaultSecuritySchemeName {
		return securityTypeHTTP, true
	}
	return "", false
}
