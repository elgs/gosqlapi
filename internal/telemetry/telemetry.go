// Package telemetry configures OpenTelemetry trace, metric, and log providers.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/elgs/gosqlapi/internal/config"
)

const (
	// InstrumentationName identifies gosqlapi instrumentation scopes.
	InstrumentationName = "github.com/elgs/gosqlapi"

	// ProtocolGRPC selects OTLP over gRPC.
	ProtocolGRPC = "grpc"
	// ProtocolHTTP selects OTLP over HTTP/protobuf.
	ProtocolHTTP = "http"
)

// Providers holds the configured OpenTelemetry providers and shutdown hooks.
type Providers struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	LoggerProvider otellog.LoggerProvider
	Propagator     propagation.TextMapPropagator
	LogsEnabled    bool

	shutdownFuncs []func(context.Context) error
}

// Setup initializes OpenTelemetry providers from cfg and registers active
// providers globally. When cfg.Enabled is false, no-op providers are returned.
func Setup(ctx context.Context, cfg config.OTelConfig, version string) (*Providers, error) {
	prop := newPropagator()
	if !cfg.Enabled {
		return &Providers{
			TracerProvider: tracenoop.NewTracerProvider(),
			MeterProvider:  metricnoop.NewMeterProvider(),
			LoggerProvider: lognoop.NewLoggerProvider(),
			Propagator:     prop,
		}, nil
	}

	proto, err := normalizeProtocol(cfg.Protocol)
	if err != nil {
		return nil, err
	}

	res, err := buildResource(ctx, cfg.ServiceName, version)
	if err != nil {
		return nil, err
	}

	p := &Providers{
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  metricnoop.NewMeterProvider(),
		LoggerProvider: lognoop.NewLoggerProvider(),
		Propagator:     prop,
	}

	otel.SetTextMapPropagator(prop)

	if err := p.setupTraces(ctx, cfg, proto, res); err != nil {
		_ = p.Shutdown(ctx)
		return nil, err
	}
	if err := p.setupMetrics(ctx, cfg, proto, res); err != nil {
		_ = p.Shutdown(ctx)
		return nil, err
	}
	if err := p.setupLogs(ctx, cfg, proto, res); err != nil {
		_ = p.Shutdown(ctx)
		return nil, err
	}

	return p, nil
}

// Shutdown flushes and shuts down all configured OpenTelemetry providers.
func (p *Providers) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}

	var errs []error
	for _, fn := range slices.Backward(p.shutdownFuncs) {
		if err := fn(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func newPropagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)
}

func normalizeProtocol(protocol string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "", ProtocolGRPC:
		return ProtocolGRPC, nil
	case ProtocolHTTP, "http/protobuf":
		return ProtocolHTTP, nil
	default:
		return "", fmt.Errorf("unsupported otel protocol %q", protocol)
	}
}

func buildResource(ctx context.Context, serviceName, version string) (*resource.Resource, error) {
	if serviceName == "" {
		serviceName = "gosqlapi"
	}
	if version == "" {
		version = "dev"
	}

	res, err := resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
		resource.WithProcess(),
		resource.WithOS(),
		resource.WithContainer(),
		resource.WithHost(),
		resource.WithSchemaURL(semconv.SchemaURL),
		resource.WithAttributes(
			semconv.ServiceName(serviceName),
			semconv.ServiceVersion(version),
		),
	)
	if err != nil && !errors.Is(err, resource.ErrPartialResource) && !errors.Is(err, resource.ErrSchemaURLConflict) {
		return nil, fmt.Errorf("creating otel resource: %w", err)
	}

	return res, nil
}

func (p *Providers) setupTraces(ctx context.Context, cfg config.OTelConfig, proto string, res *resource.Resource) error {
	if !cfg.TracesEnabled {
		return nil
	}

	var (
		exp sdktrace.SpanExporter
		err error
	)
	if proto == ProtocolHTTP {
		exp, err = otlptracehttp.New(ctx, buildOTLPOptions(cfg, otlpOptionFns[otlptracehttp.Option]{
			otlptracehttp.WithEndpoint, otlptracehttp.WithEndpointURL, otlptracehttp.WithInsecure, otlptracehttp.WithHeaders,
		})...)
	} else {
		exp, err = otlptracegrpc.New(ctx, buildOTLPOptions(cfg, otlpOptionFns[otlptracegrpc.Option]{
			otlptracegrpc.WithEndpoint, otlptracegrpc.WithEndpointURL, otlptracegrpc.WithInsecure, otlptracegrpc.WithHeaders,
		})...)
	}
	if err != nil {
		return fmt.Errorf("creating otel trace exporter: %w", err)
	}

	ratio := cfg.SampleRatio
	if ratio < 0 || ratio > 1 {
		ratio = 1.0
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))),
	)
	otel.SetTracerProvider(tp)
	p.TracerProvider = tp
	p.shutdownFuncs = append(p.shutdownFuncs, tp.Shutdown)

	return nil
}

func (p *Providers) setupMetrics(ctx context.Context, cfg config.OTelConfig, proto string, res *resource.Resource) error {
	if !cfg.MetricsEnabled {
		return nil
	}

	var (
		exp sdkmetric.Exporter
		err error
	)
	if proto == ProtocolHTTP {
		exp, err = otlpmetrichttp.New(ctx, buildOTLPOptions(cfg, otlpOptionFns[otlpmetrichttp.Option]{
			otlpmetrichttp.WithEndpoint, otlpmetrichttp.WithEndpointURL, otlpmetrichttp.WithInsecure, otlpmetrichttp.WithHeaders,
		})...)
	} else {
		exp, err = otlpmetricgrpc.New(ctx, buildOTLPOptions(cfg, otlpOptionFns[otlpmetricgrpc.Option]{
			otlpmetricgrpc.WithEndpoint, otlpmetricgrpc.WithEndpointURL, otlpmetricgrpc.WithInsecure, otlpmetricgrpc.WithHeaders,
		})...)
	}
	if err != nil {
		return fmt.Errorf("creating otel metric exporter: %w", err)
	}

	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)),
		sdkmetric.WithResource(res),
	)
	otel.SetMeterProvider(mp)
	p.MeterProvider = mp
	p.shutdownFuncs = append(p.shutdownFuncs, mp.Shutdown)

	if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
		return fmt.Errorf("starting runtime metrics: %w", err)
	}

	return nil
}

func (p *Providers) setupLogs(ctx context.Context, cfg config.OTelConfig, proto string, res *resource.Resource) error {
	if !cfg.LogsEnabled {
		return nil
	}

	var (
		exp sdklog.Exporter
		err error
	)
	if proto == ProtocolHTTP {
		exp, err = otlploghttp.New(ctx, buildOTLPOptions(cfg, otlpOptionFns[otlploghttp.Option]{
			otlploghttp.WithEndpoint, otlploghttp.WithEndpointURL, otlploghttp.WithInsecure, otlploghttp.WithHeaders,
		})...)
	} else {
		exp, err = otlploggrpc.New(ctx, buildOTLPOptions(cfg, otlpOptionFns[otlploggrpc.Option]{
			otlploggrpc.WithEndpoint, otlploggrpc.WithEndpointURL, otlploggrpc.WithInsecure, otlploggrpc.WithHeaders,
		})...)
	}
	if err != nil {
		return fmt.Errorf("creating otel log exporter: %w", err)
	}

	lp := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)),
		sdklog.WithResource(res),
	)
	otel.SetLoggerProvider(lp)
	p.LoggerProvider = lp
	p.LogsEnabled = true
	p.shutdownFuncs = append(p.shutdownFuncs, lp.Shutdown)

	return nil
}

type otlpOptionFns[Opt any] struct {
	withEndpoint    func(string) Opt
	withEndpointURL func(string) Opt
	withInsecure    func() Opt
	withHeaders     func(map[string]string) Opt
}

func buildOTLPOptions[Opt any](cfg config.OTelConfig, fns otlpOptionFns[Opt]) []Opt {
	var opts []Opt
	if cfg.Endpoint != "" {
		if hasScheme(cfg.Endpoint) {
			opts = append(opts, fns.withEndpointURL(cfg.Endpoint))
		} else {
			opts = append(opts, fns.withEndpoint(cfg.Endpoint))
		}
	}
	if cfg.Insecure {
		opts = append(opts, fns.withInsecure())
	}
	if len(cfg.Headers) > 0 {
		opts = append(opts, fns.withHeaders(cfg.Headers))
	}
	return opts
}

func hasScheme(endpoint string) bool {
	return strings.Contains(endpoint, "://")
}
