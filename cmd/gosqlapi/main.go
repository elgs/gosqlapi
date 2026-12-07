// Package main is the CLI entrypoint for gosqlapi.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
	_ "github.com/elgs/gosqlapi/internal/drivers"
	"github.com/elgs/gosqlapi/internal/openapi"
	"github.com/elgs/gosqlapi/internal/server"
	"github.com/elgs/gosqlapi/internal/telemetry"
)

const otelShutdownTimeout = 10 * time.Second

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var (
		configPath  string
		showVersion bool
		cfg         *config.Config
	)

	v := viper.New()

	rootCmd := &cobra.Command{
		Use:           "gosqlapi",
		Short:         "Turn any SQL database into a RESTful API with OpenAPI docs",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if showVersion || cmd.Name() == "version" {
				return nil
			}

			if err := bindFlags(v, cmd); err != nil {
				return err
			}

			loaded, err := config.Load(v, configPath)
			if err != nil {
				return err
			}
			cfg = loaded
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if showVersion {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), version)
				return err
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			providers, err := telemetry.Setup(ctx, cfg.OTel, version)
			if err != nil {
				return err
			}

			logger := newLogger(cfg.Log, cmd.ErrOrStderr(), providers)
			defer func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), otelShutdownTimeout)
				defer cancel()
				if shutdownErr := providers.Shutdown(shutdownCtx); shutdownErr != nil {
					logger.Error("shutting down OpenTelemetry", "error", shutdownErr)
				}
			}()

			srvOpts := []server.Option{
				server.WithLogger(logger),
				server.WithVersion(version),
			}
			if cfg.OTel.Enabled {
				srvOpts = append(srvOpts, server.WithPropagator(providers.Propagator))
				if cfg.OTel.TracesEnabled {
					srvOpts = append(srvOpts, server.WithTracerProvider(providers.TracerProvider))
				}
				if cfg.OTel.MetricsEnabled {
					srvOpts = append(srvOpts, server.WithMeterProvider(providers.MeterProvider))
				}
			}

			srv, err := server.New(cfg, srvOpts...)
			if err != nil {
				return err
			}

			return srv.Start(ctx)
		},
	}

	pflags := rootCmd.PersistentFlags()
	pflags.StringVarP(&configPath, "config", "c", "", "configuration file path (json, yaml, toml)")
	pflags.String("http-addr", "", "HTTP listen address")
	pflags.String("https-addr", "", "HTTPS listen address")
	pflags.String("log-level", "info", "log level (debug, info, warn, error)")
	pflags.String("log-format", "text", "log format (text, json)")
	pflags.Bool("openapi-enabled", true, "expose OpenAPI spec and Swagger UI endpoints")
	pflags.Bool("otel-enabled", false, "enable OpenTelemetry tracing, metrics, and logs")
	pflags.String("otel-endpoint", "", "OpenTelemetry OTLP collector endpoint")
	pflags.String("otel-protocol", "grpc", "OpenTelemetry OTLP protocol (grpc or http)")
	pflags.String("otel-service-name", "", "OpenTelemetry service.name attribute")
	pflags.Bool("otel-insecure", false, "disable TLS for OpenTelemetry OTLP exporter")
	rootCmd.Flags().BoolVarP(&showVersion, "version", "v", false, "print version and exit")

	rootCmd.AddCommand(newVersionCmd())
	rootCmd.AddCommand(newOpenAPICmd(&cfg))
	rootCmd.AddCommand(newValidateCmd())

	return rootCmd
}

func bindFlags(v *viper.Viper, cmd *cobra.Command) error {
	bindings := map[string]string{
		"web.http_addr":       "http-addr",
		"web.https_addr":      "https-addr",
		"log.level":           "log-level",
		"log.format":          "log-format",
		"web.openapi.enabled": "openapi-enabled",
		"otel.enabled":        "otel-enabled",
		"otel.endpoint":       "otel-endpoint",
		"otel.protocol":       "otel-protocol",
		"otel.service_name":   "otel-service-name",
		"otel.insecure":       "otel-insecure",
	}

	for key, flagName := range bindings {
		flag := cmd.Flags().Lookup(flagName)
		if flag == nil {
			continue
		}
		if err := v.BindPFlag(key, flag); err != nil {
			return fmt.Errorf("binding flag %q: %w", flagName, err)
		}
	}

	return nil
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "gosqlapi version %s (commit: %s, built: %s)\n", version, commit, date)
			return err
		},
	}
}

func newOpenAPICmd(cfgPtr **config.Config) *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "openapi",
		Short: "Generate and print the OpenAPI 3.0.3 specification",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg := *cfgPtr
			dbMgr := database.NewManager(cfg.Databases)
			defer func() {
				_ = dbMgr.Close()
			}()

			gen := openapi.NewGenerator(cfg, openapi.WithVersion(version), openapi.WithIntrospector(dbMgr))
			spec := gen.Generate(cmd.Context(), "")

			var (
				out []byte
				err error
			)

			switch strings.ToLower(format) {
			case "json":
				out, err = spec.MarshalJSONBytes()
			case "yaml", "yml":
				out, err = spec.MarshalYAMLBytes()
			default:
				return fmt.Errorf("unsupported openapi format %q (expected json or yaml)", format)
			}

			if err != nil {
				return err
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(out))
			return err
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "json", "output format (json or yaml)")
	return cmd
}

func newValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Validate configuration file and identifiers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "configuration is valid")
			return err
		},
	}
}

func newLogger(logCfg config.LogConfig, w io.Writer, providers *telemetry.Providers) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(logCfg.Level) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	opts := &slog.HandlerOptions{Level: level}
	var base slog.Handler
	if strings.EqualFold(logCfg.Format, "json") {
		base = slog.NewJSONHandler(w, opts)
	} else {
		base = slog.NewTextHandler(w, opts)
	}

	if providers != nil {
		return slog.New(telemetry.NewLoggerHandler(base, providers.LoggerProvider, providers.LogsEnabled, version))
	}
	return slog.New(telemetry.NewTraceContextHandler(base))
}
