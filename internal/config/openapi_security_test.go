package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadFromBytes_OpenAPISecurity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		format string
		input  string
		verify func(t *testing.T, cfg *Config)
	}{
		{
			name:   "yaml snake_case oauth2 authorization_code preserves case and dotted scopes",
			format: "yaml",
			input: `web:
  openapi:
    security_schemes:
      oauth2Auth:
        type: oauth2
        description: OAuth2 login
        flows:
          authorization_code:
            authorization_url: https://auth.example.com/authorize
            token_url: https://auth.example.com/token
            refresh_url: https://auth.example.com/refresh
            scopes:
              User.Read: Read user profile
              https://api.example.com/data.read: Read API data
    security:
      - bearerAuth: []
      - oauth2Auth:
          - User.Read
`,
			verify: func(t *testing.T, cfg *Config) {
				t.Helper()
				scheme := cfg.Web.OpenAPI.SecuritySchemes["oauth2Auth"]
				require.NotNil(t, scheme)
				assert.Equal(t, "oauth2", scheme.Type)
				assert.Equal(t, "OAuth2 login", scheme.Description)
				require.NotNil(t, scheme.Flows)
				require.NotNil(t, scheme.Flows.AuthorizationCode)
				assert.Equal(t, "https://auth.example.com/authorize", scheme.Flows.AuthorizationCode.AuthorizationURL)
				assert.Equal(t, "https://auth.example.com/token", scheme.Flows.AuthorizationCode.TokenURL)
				assert.Equal(t, "https://auth.example.com/refresh", scheme.Flows.AuthorizationCode.RefreshURL)
				assert.Equal(t, map[string]string{
					"User.Read":                         "Read user profile",
					"https://api.example.com/data.read": "Read API data",
				}, scheme.Flows.AuthorizationCode.Scopes)
				assert.Equal(t, []map[string][]string{
					{"bearerAuth": {}},
					{"oauth2Auth": {"User.Read"}},
				}, cfg.Web.OpenAPI.Security)
			},
		},
		{
			name:   "yaml camelCase OpenAPI field names",
			format: "yaml",
			input: `web:
  openapi:
    securitySchemes:
      oauth2Auth:
        type: oauth2
        flows:
          authorizationCode:
            authorizationUrl: https://auth.example.com/authorize
            tokenUrl: https://auth.example.com/token
            refreshUrl: https://auth.example.com/refresh
            scopes:
              read:all: Read all
      oidcAuth:
        type: openIdConnect
        openIdConnectUrl: https://auth.example.com/.well-known/openid-configuration
      bearerAuth:
        type: http
        scheme: bearer
        bearerFormat: JWT
`,
			verify: func(t *testing.T, cfg *Config) {
				t.Helper()
				require.Contains(t, cfg.Web.OpenAPI.SecuritySchemes, "oauth2Auth")
				require.Contains(t, cfg.Web.OpenAPI.SecuritySchemes, "oidcAuth")
				require.Contains(t, cfg.Web.OpenAPI.SecuritySchemes, "bearerAuth")
				assert.Equal(t, "JWT", cfg.Web.OpenAPI.SecuritySchemes["bearerAuth"].BearerFormat)
				assert.Equal(t, "https://auth.example.com/.well-known/openid-configuration", cfg.Web.OpenAPI.SecuritySchemes["oidcAuth"].OpenIDConnectURL)
				ac := cfg.Web.OpenAPI.SecuritySchemes["oauth2Auth"].Flows.AuthorizationCode
				require.NotNil(t, ac)
				assert.Equal(t, "https://auth.example.com/authorize", ac.AuthorizationURL)
				assert.Equal(t, "https://auth.example.com/token", ac.TokenURL)
				assert.Equal(t, "https://auth.example.com/refresh", ac.RefreshURL)
			},
		},
		{
			name:   "json config",
			format: "json",
			input: `{
				"web": {
					"openapi": {
						"security_schemes": {
							"apiKeyHeader": {
								"type": "apiKey",
								"name": "X-API-Key",
								"in": "header"
							},
							"oauth2Auth": {
								"type": "oauth2",
								"flows": {
									"authorization_code": {
										"authorization_url": "https://auth.example.com/authorize",
										"token_url": "https://auth.example.com/token",
										"scopes": {
											"User.Read": "Read user"
										}
									}
								}
							}
						},
						"security": [
							{"apiKeyHeader": []},
							{"oauth2Auth": ["User.Read"]}
						]
					}
				}
			}`,
			verify: func(t *testing.T, cfg *Config) {
				t.Helper()
				apiKey := cfg.Web.OpenAPI.SecuritySchemes["apiKeyHeader"]
				require.NotNil(t, apiKey)
				assert.Equal(t, "apiKey", apiKey.Type)
				assert.Equal(t, "X-API-Key", apiKey.Name)
				assert.Equal(t, "header", apiKey.In)

				oauth := cfg.Web.OpenAPI.SecuritySchemes["oauth2Auth"]
				require.NotNil(t, oauth)
				require.NotNil(t, oauth.Flows)
				require.NotNil(t, oauth.Flows.AuthorizationCode)
				assert.Equal(t, "Read user", oauth.Flows.AuthorizationCode.Scopes["User.Read"])
				assert.Equal(t, []map[string][]string{
					{"apiKeyHeader": {}},
					{"oauth2Auth": {"User.Read"}},
				}, cfg.Web.OpenAPI.Security)
			},
		},
		{
			name:   "toml config",
			format: "toml",
			input: `[web.openapi.security_schemes.oauth2Auth]
type = "oauth2"

[web.openapi.security_schemes.oauth2Auth.flows.authorization_code]
authorization_url = "https://auth.example.com/authorize"
token_url = "https://auth.example.com/token"

[web.openapi.security_schemes.oauth2Auth.flows.authorization_code.scopes]
"User.Read" = "Read user"

[[web.openapi.security]]
oauth2Auth = ["User.Read"]
`,
			verify: func(t *testing.T, cfg *Config) {
				t.Helper()
				oauth := cfg.Web.OpenAPI.SecuritySchemes["oauth2Auth"]
				require.NotNil(t, oauth)
				require.NotNil(t, oauth.Flows)
				require.NotNil(t, oauth.Flows.AuthorizationCode)
				assert.Equal(t, "Read user", oauth.Flows.AuthorizationCode.Scopes["User.Read"])
				assert.Equal(t, []map[string][]string{
					{"oauth2Auth": {"User.Read"}},
				}, cfg.Web.OpenAPI.Security)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := LoadFromBytes([]byte(tt.input), tt.format)
			require.NoError(t, err)
			require.NotNil(t, cfg)
			tt.verify(t, cfg)
		})
	}
}

func TestLoad_OpenAPISecurityFromFile(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "gosqlapi.yaml")
	content := `web:
  openapi:
    security_schemes:
      oauth2Auth:
        type: oauth2
        flows:
          authorizationCode:
            authorizationUrl: https://auth.example.com/authorize
            tokenUrl: https://auth.example.com/token
            scopes:
              User.Read: Read user
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))

	cfg, err := Load(viper.New(), cfgPath)
	require.NoError(t, err)
	scheme := cfg.Web.OpenAPI.SecuritySchemes["oauth2Auth"]
	require.NotNil(t, scheme)
	require.NotNil(t, scheme.Flows)
	require.NotNil(t, scheme.Flows.AuthorizationCode)
	assert.Equal(t, "Read user", scheme.Flows.AuthorizationCode.Scopes["User.Read"])
}

func TestLoadFromBytes_OpenAPISecurityValidationErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		format  string
		input   string
		errPart string
	}{
		{
			name:    "unsupported scheme type",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      custom:\n        type: mutualTLS\n",
			errPart: "unsupported type",
		},
		{
			name:    "empty scheme name",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      \"  \":\n        type: http\n        scheme: bearer\n",
			errPart: "scheme name must not be empty",
		},
		{
			name:    "null scheme object",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      custom: null\n",
			errPart: "must not be null",
		},
		{
			name:    "apiKey missing name",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      k:\n        type: apiKey\n        in: header\n",
			errPart: "name is required",
		},
		{
			name:    "apiKey invalid in",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      k:\n        type: apiKey\n        name: X-Key\n        in: body\n",
			errPart: "in must be query, header, or cookie",
		},
		{
			name:    "http missing scheme",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      h:\n        type: http\n",
			errPart: "scheme is required",
		},
		{
			name:    "oauth2 missing flows",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n",
			errPart: "flows is required",
		},
		{
			name:    "oauth2 empty flows",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows: {}\n",
			errPart: "at least one oauth2 flow",
		},
		{
			name:    "oauth2 implicit missing authorization_url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          implicit: {}\n",
			errPart: "authorization_url is required",
		},
		{
			name:    "oauth2 password missing token_url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          password: {}\n",
			errPart: "token_url is required",
		},
		{
			name:    "oauth2 client_credentials missing token_url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          client_credentials: {}\n",
			errPart: "token_url is required",
		},
		{
			name:    "oauth2 authorization_code missing authorization_url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          authorization_code:\n            token_url: https://auth.example.com/token\n",
			errPart: "authorization_url is required",
		},
		{
			name:    "oauth2 authorization_code missing token_url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          authorization_code:\n            authorization_url: https://auth.example.com/authorize\n",
			errPart: "token_url is required",
		},
		{
			name:    "oauth2 invalid authorization_url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          authorization_code:\n            authorization_url: \"://bad\"\n            token_url: https://auth.example.com/token\n",
			errPart: "invalid authorization_url",
		},
		{
			name:    "openIdConnect missing url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      oidc:\n        type: openIdConnect\n",
			errPart: "open_id_connect_url is required",
		},
		{
			name:    "openIdConnect invalid url",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      oidc:\n        type: openIdConnect\n        open_id_connect_url: \"://bad\"\n",
			errPart: "invalid open_id_connect_url",
		},
		{
			name:    "security references unknown scheme",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security:\n      - missing: []\n",
			errPart: "unknown security scheme",
		},
		{
			name:    "security scopes on bearerAuth http scheme",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security:\n      - bearerAuth:\n          - read\n",
			errPart: "scopes are only valid for oauth2 or openIdConnect",
		},
		{
			name:    "malformed security_schemes type",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes: not-an-object\n",
			errPart: "expected object",
		},
		{
			name:    "malformed security array type",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security: not-an-array\n",
			errPart: "expected array",
		},
		{
			name:    "malformed scopes value type",
			format:  "yaml",
			input:   "web:\n  openapi:\n    security_schemes:\n      o:\n        type: oauth2\n        flows:\n          implicit:\n            authorization_url: https://auth.example.com/auth\n            scopes:\n              read: 123\n",
			errPart: "expected string",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := LoadFromBytes([]byte(tt.input), tt.format)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errPart)
		})
	}
}
