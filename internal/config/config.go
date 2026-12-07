// Package config loads and validates gosqlapi configuration using Viper.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/elgs/gosqlcrud"
	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

const (
	defaultBodyLimit    = 10 * 1024 * 1024 // 10MB
	defaultReadTimeout  = 30 * time.Second
	defaultWriteTimeout = 30 * time.Second
	defaultIdleTimeout  = 120 * time.Second
)

// Config holds the complete application configuration.
type Config struct {
	Web           WebConfig                  `json:"web" yaml:"web" mapstructure:"web"`
	Log           LogConfig                  `json:"log" yaml:"log" mapstructure:"log"`
	OTel          OTelConfig                 `json:"otel" yaml:"otel" mapstructure:"otel"`
	Databases     map[string]*DatabaseConfig `json:"databases" yaml:"databases" mapstructure:"databases"`
	Scripts       map[string]*ScriptConfig   `json:"scripts" yaml:"scripts" mapstructure:"scripts"`
	Tables        map[string]*TableConfig    `json:"tables" yaml:"tables" mapstructure:"tables"`
	Tokens        map[string][]*AccessConfig `json:"tokens" yaml:"tokens" mapstructure:"tokens"`
	ManagedTokens *ManagedTokensConfig       `json:"managed_tokens" yaml:"managed_tokens" mapstructure:"managed_tokens"`
	CacheTokens   bool                       `json:"cache_tokens" yaml:"cache_tokens" mapstructure:"cache_tokens"`
	NullValue     any                        `json:"null_value" yaml:"null_value" mapstructure:"null_value"`
	DevMode       bool                       `json:"dev_mode" yaml:"dev_mode" mapstructure:"dev_mode"`
}

// WebConfig holds HTTP/HTTPS listener, CORS, header, and OpenAPI settings.
type WebConfig struct {
	HTTPAddr     string            `json:"http_addr" yaml:"http_addr" mapstructure:"http_addr"`
	HTTPSAddr    string            `json:"https_addr" yaml:"https_addr" mapstructure:"https_addr"`
	CertFile     string            `json:"cert_file" yaml:"cert_file" mapstructure:"cert_file"`
	KeyFile      string            `json:"key_file" yaml:"key_file" mapstructure:"key_file"`
	CORS         bool              `json:"cors" yaml:"cors" mapstructure:"cors"`
	HTTPHeaders  map[string]string `json:"http_headers" yaml:"http_headers" mapstructure:"http_headers"`
	ReadTimeout  time.Duration     `json:"read_timeout" yaml:"read_timeout" mapstructure:"read_timeout"`
	WriteTimeout time.Duration     `json:"write_timeout" yaml:"write_timeout" mapstructure:"write_timeout"`
	IdleTimeout  time.Duration     `json:"idle_timeout" yaml:"idle_timeout" mapstructure:"idle_timeout"`
	BodyLimit    int               `json:"body_limit" yaml:"body_limit" mapstructure:"body_limit"`
	OpenAPI      OpenAPIConfig     `json:"openapi" yaml:"openapi" mapstructure:"openapi"`
}

// OpenAPIConfig configures OpenAPI spec generation and Swagger UI endpoints.
type OpenAPIConfig struct {
	Enabled         bool                             `json:"enabled" yaml:"enabled" mapstructure:"enabled"`
	Title           string                           `json:"title" yaml:"title" mapstructure:"title"`
	Description     string                           `json:"description" yaml:"description" mapstructure:"description"`
	SpecPath        string                           `json:"spec_path" yaml:"spec_path" mapstructure:"spec_path"`
	YAMLPath        string                           `json:"yaml_path" yaml:"yaml_path" mapstructure:"yaml_path"`
	DocsPath        string                           `json:"docs_path" yaml:"docs_path" mapstructure:"docs_path"`
	ServerURL       string                           `json:"server_url" yaml:"server_url" mapstructure:"server_url"`
	SecuritySchemes map[string]*SecuritySchemeConfig `json:"security_schemes,omitempty" yaml:"security_schemes,omitempty" mapstructure:"-"`
	Security        []map[string][]string            `json:"security,omitempty" yaml:"security,omitempty" mapstructure:"-"`
}

// LogConfig configures structured logging via log/slog.
type LogConfig struct {
	Level  string `json:"level" yaml:"level" mapstructure:"level"`
	Format string `json:"format" yaml:"format" mapstructure:"format"`
}

// OTelConfig configures OpenTelemetry tracing, metrics, and log export.
type OTelConfig struct {
	Enabled        bool              `json:"enabled" yaml:"enabled" mapstructure:"enabled"`
	ServiceName    string            `json:"service_name" yaml:"service_name" mapstructure:"service_name"`
	Protocol       string            `json:"protocol" yaml:"protocol" mapstructure:"protocol"`
	Endpoint       string            `json:"endpoint" yaml:"endpoint" mapstructure:"endpoint"`
	Insecure       bool              `json:"insecure" yaml:"insecure" mapstructure:"insecure"`
	Headers        map[string]string `json:"headers" yaml:"headers" mapstructure:"headers"`
	SampleRatio    float64           `json:"sample_ratio" yaml:"sample_ratio" mapstructure:"sample_ratio"`
	TracesEnabled  bool              `json:"traces_enabled" yaml:"traces_enabled" mapstructure:"traces_enabled"`
	MetricsEnabled bool              `json:"metrics_enabled" yaml:"metrics_enabled" mapstructure:"metrics_enabled"`
	LogsEnabled    bool              `json:"logs_enabled" yaml:"logs_enabled" mapstructure:"logs_enabled"`
	TraceHeader    string            `json:"trace_header" yaml:"trace_header" mapstructure:"trace_header"`
}

// DatabaseConfig defines a SQL database driver type and connection string.
type DatabaseConfig struct {
	Type string `json:"type" yaml:"type" mapstructure:"type"`
	URL  string `json:"url" yaml:"url" mapstructure:"url"`
}

// AccessConfig defines permissions and allowed origins for an access token.
type AccessConfig struct {
	TargetDatabase     string   `json:"target_database" yaml:"target_database" mapstructure:"target_database" db:"target_database"`
	TargetObjectArray  []string `json:"target_objects" yaml:"target_objects" mapstructure:"target_objects"`
	TargetObjects      string   `json:"-" yaml:"-" mapstructure:"-" db:"target_objects"`
	ReadPrivate        bool     `json:"read_private" yaml:"read_private" mapstructure:"read_private" db:"read_private"`
	WritePrivate       bool     `json:"write_private" yaml:"write_private" mapstructure:"write_private" db:"write_private"`
	ExecPrivate        bool     `json:"exec_private" yaml:"exec_private" mapstructure:"exec_private" db:"exec_private"`
	AllowedOriginArray []string `json:"allowed_origins" yaml:"allowed_origins" mapstructure:"allowed_origins"`
	AllowedOrigins     string   `json:"-" yaml:"-" mapstructure:"-" db:"allowed_origins"`
}

// ManagedTokensConfig configures database-backed token lookup.
type ManagedTokensConfig struct {
	Database       string `json:"database" yaml:"database" mapstructure:"database"`
	TableName      string `json:"table_name" yaml:"table_name" mapstructure:"table_name"`
	Query          string `json:"query" yaml:"query" mapstructure:"query"`
	QueryPath      string `json:"query_path" yaml:"query_path" mapstructure:"query_path"`
	Token          string `json:"token" yaml:"token" mapstructure:"token"`
	TargetDatabase string `json:"target_database" yaml:"target_database" mapstructure:"target_database"`
	TargetObjects  string `json:"target_objects" yaml:"target_objects" mapstructure:"target_objects"`
	ReadPrivate    string `json:"read_private" yaml:"read_private" mapstructure:"read_private"`
	WritePrivate   string `json:"write_private" yaml:"write_private" mapstructure:"write_private"`
	ExecPrivate    string `json:"exec_private" yaml:"exec_private" mapstructure:"exec_private"`
	AllowedOrigins string `json:"allowed_origins" yaml:"allowed_origins" mapstructure:"allowed_origins"`
}

// ScriptConfig defines a pre-defined SQL script endpoint.
type ScriptConfig struct {
	Database   string `json:"database" yaml:"database" mapstructure:"database"`
	SQL        string `json:"sql" yaml:"sql" mapstructure:"sql"`
	Path       string `json:"path" yaml:"path" mapstructure:"path"`
	PublicExec bool   `json:"public_exec" yaml:"public_exec" mapstructure:"public_exec"`
}

// TableConfig defines a table CRUD endpoint.
type TableConfig struct {
	Database        string   `json:"database" yaml:"database" mapstructure:"database"`
	Name            string   `json:"name" yaml:"name" mapstructure:"name"`
	PrimaryKey      string   `json:"primary_key" yaml:"primary_key" mapstructure:"primary_key"`
	ExportedColumns []string `json:"exported_columns" yaml:"exported_columns" mapstructure:"exported_columns"`
	PublicRead      bool     `json:"public_read" yaml:"public_read" mapstructure:"public_read"`
	PublicWrite     bool     `json:"public_write" yaml:"public_write" mapstructure:"public_write"`
	PageSize        int      `json:"page_size" yaml:"page_size" mapstructure:"page_size"`
	OrderBy         string   `json:"order_by" yaml:"order_by" mapstructure:"order_by"`
	ShowTotal       bool     `json:"show_total" yaml:"show_total" mapstructure:"show_total"`
}

// SetDefaults registers default configuration values on v.
// Registering scalar keys ensures Viper's Unmarshal resolves GOSQLAPI_* env overrides for them.
func SetDefaults(v *viper.Viper) {
	v.SetDefault("web.http_addr", "")
	v.SetDefault("web.https_addr", "")
	v.SetDefault("web.cert_file", "")
	v.SetDefault("web.key_file", "")
	v.SetDefault("web.cors", false)
	v.SetDefault("web.read_timeout", defaultReadTimeout)
	v.SetDefault("web.write_timeout", defaultWriteTimeout)
	v.SetDefault("web.idle_timeout", defaultIdleTimeout)
	v.SetDefault("web.body_limit", defaultBodyLimit)

	v.SetDefault("web.openapi.enabled", true)
	v.SetDefault("web.openapi.title", "gosqlapi")
	v.SetDefault("web.openapi.description", "Auto-generated REST API from SQL databases")
	v.SetDefault("web.openapi.spec_path", "/openapi.json")
	v.SetDefault("web.openapi.yaml_path", "/openapi.yaml")
	v.SetDefault("web.openapi.docs_path", "/docs")
	v.SetDefault("web.openapi.server_url", "")

	v.SetDefault("log.level", "info")
	v.SetDefault("log.format", "text")

	v.SetDefault("otel.enabled", false)
	v.SetDefault("otel.service_name", "")
	v.SetDefault("otel.protocol", "grpc")
	v.SetDefault("otel.endpoint", "")
	v.SetDefault("otel.insecure", false)
	v.SetDefault("otel.sample_ratio", 1.0)
	v.SetDefault("otel.traces_enabled", true)
	v.SetDefault("otel.metrics_enabled", true)
	v.SetDefault("otel.logs_enabled", true)
	v.SetDefault("otel.trace_header", "")

	v.SetDefault("cache_tokens", false)
	v.SetDefault("null_value", nil)
	v.SetDefault("dev_mode", false)
}

// ConfigureViper initializes defaults and GOSQLAPI_* environment bindings on v.
func ConfigureViper(v *viper.Viper) {
	SetDefaults(v)
	v.SetEnvPrefix("GOSQLAPI")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()
}

// Load reads configuration from configPath (or default search paths when empty),
// overlays environment variables and bound flags from v, and validates the result.
func Load(v *viper.Viper, configPath string) (*Config, error) {
	ConfigureViper(v)

	if err := readConfigFile(v, configPath); err != nil {
		return nil, err
	}

	var (
		rawData   []byte
		rawFormat string
	)
	if usedFile := v.ConfigFileUsed(); usedFile != "" {
		// #nosec G304 -- path was already resolved and read by Viper
		data, err := os.ReadFile(usedFile)
		if err != nil {
			return nil, fmt.Errorf("reading config file %q: %w", usedFile, err)
		}
		rawData = data
		rawFormat = strings.TrimPrefix(strings.ToLower(filepath.Ext(usedFile)), ".")
	}

	return decodeAndValidate(v, rawData, rawFormat)
}

func readConfigFile(v *viper.Viper, configPath string) error {
	if configPath != "" {
		v.SetConfigFile(configPath)
		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("reading config file %q: %w", configPath, err)
		}
		return nil
	}

	v.SetConfigName("gosqlapi")
	v.AddConfigPath(".")
	v.AddConfigPath("$HOME/.gosqlapi")
	v.AddConfigPath("/etc/gosqlapi")

	if err := v.ReadInConfig(); err != nil {
		if _, ok := errors.AsType[viper.ConfigFileNotFoundError](err); !ok {
			return fmt.Errorf("reading config: %w", err)
		}
	}

	return nil
}

// LoadFromBytes parses configuration from an in-memory buffer of the given format
// (e.g. "json", "yaml", "toml") using an isolated Viper instance.
func LoadFromBytes(data []byte, format string) (*Config, error) {
	v := viper.New()
	ConfigureViper(v)
	v.SetConfigType(format)

	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("reading %s config: %w", format, err)
	}

	return decodeAndValidate(v, data, format)
}

func decodeAndValidate(v *viper.Viper, rawData []byte, rawFormat string) (*Config, error) {
	var cfg Config
	decodeHook := viper.DecodeHook(mapstructure.ComposeDecodeHookFunc(
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.StringToSliceHookFunc(","),
	))

	if err := v.Unmarshal(&cfg, decodeHook); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if len(rawData) > 0 {
		if err := overlayRawOpenAPISecurity(&cfg.Web.OpenAPI, rawData, rawFormat); err != nil {
			return nil, err
		}
	}

	if strings.EqualFold(os.Getenv("env"), "dev") {
		cfg.DevMode = true
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// Validate normalizes defaults and verifies all identifiers and TLS settings.
func (c *Config) Validate() error {
	if err := c.validateWeb(); err != nil {
		return err
	}
	if err := c.validateOTel(); err != nil {
		return err
	}
	if err := c.validateOpenAPISecurity(); err != nil {
		return err
	}
	if err := c.validateTables(); err != nil {
		return err
	}
	return c.validateManagedTokens()
}

func (c *Config) validateOTel() error {
	if c.OTel.ServiceName == "" {
		c.OTel.ServiceName = os.Getenv("OTEL_SERVICE_NAME")
	}
	if c.OTel.ServiceName == "" {
		c.OTel.ServiceName = "gosqlapi"
	}

	proto := strings.ToLower(strings.TrimSpace(c.OTel.Protocol))
	switch proto {
	case "", "grpc":
		c.OTel.Protocol = "grpc"
	case "http", "http/protobuf":
		c.OTel.Protocol = "http"
	default:
		return fmt.Errorf("unsupported otel.protocol %q (expected grpc or http)", c.OTel.Protocol)
	}

	if math.IsNaN(c.OTel.SampleRatio) || c.OTel.SampleRatio < 0 || c.OTel.SampleRatio > 1 {
		return fmt.Errorf("otel.sample_ratio must be between 0.0 and 1.0, got %v", c.OTel.SampleRatio)
	}

	return nil
}

func (c *Config) validateWeb() error {
	if c.Web.BodyLimit <= 0 {
		c.Web.BodyLimit = defaultBodyLimit
	}
	if c.Web.ReadTimeout <= 0 {
		c.Web.ReadTimeout = defaultReadTimeout
	}
	if c.Web.WriteTimeout <= 0 {
		c.Web.WriteTimeout = defaultWriteTimeout
	}
	if c.Web.IdleTimeout <= 0 {
		c.Web.IdleTimeout = defaultIdleTimeout
	}
	if c.Web.OpenAPI.Title == "" {
		c.Web.OpenAPI.Title = "gosqlapi"
	}
	if c.Web.OpenAPI.SpecPath == "" {
		c.Web.OpenAPI.SpecPath = "/openapi.json"
	}
	if c.Web.OpenAPI.YAMLPath == "" {
		c.Web.OpenAPI.YAMLPath = "/openapi.yaml"
	}
	if c.Web.OpenAPI.DocsPath == "" {
		c.Web.OpenAPI.DocsPath = "/docs"
	}

	if c.Web.HTTPSAddr != "" && (c.Web.CertFile == "" || c.Web.KeyFile == "") {
		return errors.New("web.cert_file and web.key_file are required when web.https_addr is set")
	}

	return nil
}

func (c *Config) validateTables() error {
	for name, table := range c.Tables {
		if table == nil {
			continue
		}
		if !gosqlcrud.ValidIdentifier(table.Name) {
			return fmt.Errorf("bad table name %q for table %q", table.Name, name)
		}
		if table.PrimaryKey == "" {
			table.PrimaryKey = "ID"
		}
		if !gosqlcrud.ValidIdentifier(table.PrimaryKey) {
			return fmt.Errorf("bad primary key %q on table %q", table.PrimaryKey, table.Name)
		}
		for _, column := range table.ExportedColumns {
			if !gosqlcrud.ValidIdentifier(column) {
				return fmt.Errorf("bad exported column %q on table %q", column, table.Name)
			}
		}
		if table.OrderBy != "" {
			if err := validateOrderByTerms(table.OrderBy); err != nil {
				return fmt.Errorf("bad order_by %q on table %q: %w", table.OrderBy, table.Name, err)
			}
		}
	}

	return nil
}

func (c *Config) validateManagedTokens() error {
	if c.ManagedTokens == nil || c.ManagedTokens.Query != "" || c.ManagedTokens.QueryPath != "" {
		return nil
	}

	applyManagedTokenDefaults(c.ManagedTokens)
	for _, id := range []string{
		c.ManagedTokens.TargetDatabase,
		c.ManagedTokens.TargetObjects,
		c.ManagedTokens.ReadPrivate,
		c.ManagedTokens.WritePrivate,
		c.ManagedTokens.ExecPrivate,
		c.ManagedTokens.AllowedOrigins,
		c.ManagedTokens.TableName,
		c.ManagedTokens.Token,
	} {
		if !gosqlcrud.ValidIdentifier(id) {
			return fmt.Errorf("bad managed_tokens identifier %q", id)
		}
	}

	return nil
}

func applyManagedTokenDefaults(m *ManagedTokensConfig) {
	if m.TableName == "" {
		m.TableName = "TOKENS"
	}
	if m.Token == "" {
		m.Token = "TOKEN"
	}
	if m.TargetDatabase == "" {
		m.TargetDatabase = "TARGET_DATABASE"
	}
	if m.TargetObjects == "" {
		m.TargetObjects = "TARGET_OBJECTS"
	}
	if m.ReadPrivate == "" {
		m.ReadPrivate = "READ_PRIVATE"
	}
	if m.WritePrivate == "" {
		m.WritePrivate = "WRITE_PRIVATE"
	}
	if m.ExecPrivate == "" {
		m.ExecPrivate = "EXEC_PRIVATE"
	}
	if m.AllowedOrigins == "" {
		m.AllowedOrigins = "ALLOWED_ORIGINS"
	}
}

func validateOrderByTerms(orderBy string) error {
	for part := range strings.SplitSeq(orderBy, ",") {
		fields := strings.Fields(strings.TrimSpace(part))
		if len(fields) == 0 || len(fields) > 2 || !gosqlcrud.ValidIdentifier(fields[0]) {
			return fmt.Errorf("invalid order term %q", part)
		}
		if len(fields) == 2 {
			dir := strings.ToUpper(fields[1])
			if dir != "ASC" && dir != "DESC" {
				return fmt.Errorf("invalid sort direction %q", fields[1])
			}
		}
	}
	return nil
}
