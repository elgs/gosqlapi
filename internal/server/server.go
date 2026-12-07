// Package server implements the Fiber v3 HTTP/HTTPS API server for gosqlapi.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	fiberotel "github.com/gofiber/contrib/v3/otel"
	"github.com/gofiber/fiber/v3"
	fiberrecover "github.com/gofiber/fiber/v3/middleware/recover"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"golang.org/x/sync/errgroup"

	"github.com/elgs/gosqlapi/internal/auth"
	"github.com/elgs/gosqlapi/internal/config"
	"github.com/elgs/gosqlapi/internal/database"
	"github.com/elgs/gosqlapi/internal/openapi"
)

const shutdownTimeout = 30 * time.Second

// Option configures a Server instance.
type Option func(*Server)

// WithLogger sets the structured slog.Logger used by the server.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Server) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// WithVersion sets the server version reported in headers, /healthz, and OpenAPI info.
func WithVersion(version string) Option {
	return func(s *Server) {
		if version != "" {
			s.version = version
		}
	}
}

// WithTracerProvider sets the OpenTelemetry TracerProvider used by HTTP and downstream spans.
func WithTracerProvider(tp oteltrace.TracerProvider) Option {
	return func(s *Server) {
		if tp != nil {
			s.tracerProvider = tp
			s.tracerInjected = true
		}
	}
}

// WithMeterProvider sets the OpenTelemetry MeterProvider used by HTTP and database metrics.
func WithMeterProvider(mp otelmetric.MeterProvider) Option {
	return func(s *Server) {
		if mp != nil {
			s.meterProvider = mp
			s.meterInjected = true
		}
	}
}

// WithPropagator sets the OpenTelemetry TextMapPropagator used for HTTP trace context propagation.
func WithPropagator(p propagation.TextMapPropagator) Option {
	return func(s *Server) {
		if p != nil {
			s.propagator = p
			s.propInjected = true
		}
	}
}

// Server serves SQL tables, scripts, and OpenAPI specs over Fiber v3.
type Server struct {
	cfg            *config.Config
	dbManager      *database.Manager
	authorizer     *auth.Authorizer
	openapiGen     *openapi.Generator
	scripts        map[string]*database.ScriptState
	logger         *slog.Logger
	version        string
	tracerProvider oteltrace.TracerProvider
	meterProvider  otelmetric.MeterProvider
	propagator     propagation.TextMapPropagator
	tracerInjected bool
	meterInjected  bool
	propInjected   bool

	httpApp  *fiber.App
	httpsApp *fiber.App
	mu       sync.Mutex
}

// New constructs a Server from cfg and initializes database, auth, and OpenAPI components.
func New(cfg *config.Config, opts ...Option) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("config must not be nil")
	}

	s := &Server{
		cfg:     cfg,
		logger:  slog.New(slog.DiscardHandler),
		version: "dev",
		scripts: make(map[string]*database.ScriptState, len(cfg.Scripts)),
	}

	for _, opt := range opts {
		opt(s)
	}

	s.dbManager = database.NewManager(
		cfg.Databases,
		database.WithTracerProvider(s.tracerProvider),
		database.WithMeterProvider(s.meterProvider),
	)

	authorizer, err := auth.NewAuthorizer(cfg, s.dbManager, auth.WithTracerProvider(s.tracerProvider))
	if err != nil {
		_ = s.dbManager.Close()
		return nil, fmt.Errorf("initializing authorizer: %w", err)
	}
	s.authorizer = authorizer

	for id, scriptCfg := range cfg.Scripts {
		if scriptCfg == nil {
			continue
		}
		s.scripts[id] = database.NewScriptState(scriptCfg)
	}

	s.openapiGen = openapi.NewGenerator(
		cfg,
		openapi.WithVersion(s.version),
		openapi.WithIntrospector(s.dbManager),
		openapi.WithTracerProvider(s.tracerProvider),
	)

	s.httpApp = s.buildFiberApp()

	return s, nil
}

// Handler returns the primary Fiber app for in-process testing via app.Test.
func (s *Server) Handler() *fiber.App {
	return s.httpApp
}

func (s *Server) buildFiberApp() *fiber.App {
	app := fiber.New(fiber.Config{
		AppName:      "gosqlapi",
		BodyLimit:    s.cfg.Web.BodyLimit,
		ReadTimeout:  s.cfg.Web.ReadTimeout,
		WriteTimeout: s.cfg.Web.WriteTimeout,
		IdleTimeout:  s.cfg.Web.IdleTimeout,
		ErrorHandler: s.errorHandler,
	})

	app.Use(fiberrecover.New(fiberrecover.Config{EnableStackTrace: true}))
	if s.cfg.OTel.Enabled || s.tracerInjected || s.meterInjected || s.propInjected {
		app.Use(s.otelMiddleware())
	}
	app.Use(s.requestLogger())
	app.Use(s.headersMiddleware())
	app.Use(s.corsMiddleware())

	app.Get("/healthz", s.handleHealth)

	if s.cfg.Web.OpenAPI.Enabled {
		app.Get(s.cfg.Web.OpenAPI.SpecPath, s.handleOpenAPIJSON)
		app.Get(s.cfg.Web.OpenAPI.YAMLPath, s.handleOpenAPIYAML)
		app.Get(s.cfg.Web.OpenAPI.DocsPath, s.handleOpenAPIDocs)
		app.Get(openapi.OAuth2RedirectPath(s.cfg.Web.OpenAPI.DocsPath), s.handleOpenAPIOAuth2Redirect)
	}

	app.Post("/.clear-tokens", s.handleClearTokens)
	app.All("/:db/:obj", s.handleObject)
	app.All("/:db/:obj/:key", s.handleObject)

	return app
}

func (s *Server) otelMiddleware() fiber.Handler {
	var opts []fiberotel.Option

	switch {
	case s.tracerProvider != nil:
		opts = append(opts, fiberotel.WithTracerProvider(s.tracerProvider))
	case s.cfg.OTel.Enabled && !s.cfg.OTel.TracesEnabled:
		opts = append(opts, fiberotel.WithTracerProvider(tracenoop.NewTracerProvider()))
	}

	switch {
	case s.meterProvider != nil:
		opts = append(opts, fiberotel.WithMeterProvider(s.meterProvider))
	case s.cfg.OTel.Enabled && !s.cfg.OTel.MetricsEnabled:
		opts = append(opts, fiberotel.WithoutMetrics(true))
	}

	if s.propagator != nil {
		opts = append(opts, fiberotel.WithPropagators(s.propagator))
	}
	if s.cfg.OTel.TraceHeader != "" {
		opts = append(opts, fiberotel.WithTraceResponseHeader(s.cfg.OTel.TraceHeader))
	}

	return fiberotel.New(opts...)
}

// Start runs configured HTTP and/or HTTPS listeners until ctx is canceled or a listener fails.
func (s *Server) Start(ctx context.Context) error {
	if s.cfg.Web.HTTPAddr == "" && s.cfg.Web.HTTPSAddr == "" {
		return errors.New("at least one of web.http_addr or web.https_addr must be set")
	}

	g, gCtx := errgroup.WithContext(ctx)

	if s.cfg.Web.HTTPAddr != "" {
		addr := s.cfg.Web.HTTPAddr
		s.logger.InfoContext(ctx, "listening on HTTP", "addr", addr)
		g.Go(func() error {
			return s.httpApp.Listen(addr, fiber.ListenConfig{
				DisableStartupMessage: true,
				GracefulContext:       gCtx,
				ShutdownTimeout:       shutdownTimeout,
			})
		})
	}

	if s.cfg.Web.HTTPSAddr != "" {
		addr := s.cfg.Web.HTTPSAddr
		s.mu.Lock()
		httpsApp := s.buildFiberApp()
		s.httpsApp = httpsApp
		s.mu.Unlock()

		s.logger.InfoContext(ctx, "listening on HTTPS", "addr", addr)
		g.Go(func() error {
			return httpsApp.Listen(addr, fiber.ListenConfig{
				CertFile:              s.cfg.Web.CertFile,
				CertKeyFile:           s.cfg.Web.KeyFile,
				DisableStartupMessage: true,
				GracefulContext:       gCtx,
				ShutdownTimeout:       shutdownTimeout,
			})
		})
	}

	listenErr := g.Wait()

	closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	shutdownErr := s.Shutdown(closeCtx)

	return errors.Join(listenErr, shutdownErr)
}

// Shutdown gracefully stops active Fiber apps and closes all database connections.
func (s *Server) Shutdown(ctx context.Context) error {
	var errs []error

	if s.httpApp != nil {
		if err := s.httpApp.ShutdownWithContext(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	s.mu.Lock()
	httpsApp := s.httpsApp
	s.mu.Unlock()

	if httpsApp != nil {
		if err := httpsApp.ShutdownWithContext(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	if s.dbManager != nil {
		if err := s.dbManager.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
