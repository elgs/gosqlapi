package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/elgs/gosqlapi/internal/config"
)

type memoryLogExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *memoryLogExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range records {
		e.records = append(e.records, r.Clone())
	}
	return nil
}

func (e *memoryLogExporter) Shutdown(context.Context) error   { return nil }
func (e *memoryLogExporter) ForceFlush(context.Context) error { return nil }

func (e *memoryLogExporter) snapshot() []sdklog.Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]sdklog.Record, len(e.records))
	copy(out, e.records)
	return out
}

func TestSetup_Disabled(t *testing.T) {
	t.Parallel()

	p, err := Setup(t.Context(), config.OTelConfig{Enabled: false}, "1.0.0")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.False(t, p.LogsEnabled)
	assert.NotNil(t, p.TracerProvider)
	assert.NotNil(t, p.MeterProvider)
	assert.NotNil(t, p.LoggerProvider)
	assert.NotNil(t, p.Propagator)

	_, span := p.TracerProvider.Tracer("test").Start(t.Context(), "noop")
	assert.False(t, span.SpanContext().IsValid())
	span.End()

	require.NoError(t, p.Shutdown(t.Context()))
}

func TestSetup_InvalidProtocol(t *testing.T) {
	t.Parallel()

	_, err := Setup(t.Context(), config.OTelConfig{
		Enabled:  true,
		Protocol: "invalid",
	}, "1.0.0")
	require.Error(t, err)
}

func TestSetup_HTTPAndGRPC(t *testing.T) { //nolint:paralleltest // Setup registers global OTel providers.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	pHTTP, err := Setup(t.Context(), config.OTelConfig{
		Enabled:        true,
		ServiceName:    "gosqlapi-test",
		Protocol:       "http",
		Endpoint:       srv.URL,
		Insecure:       true,
		SampleRatio:    1.0,
		TracesEnabled:  true,
		MetricsEnabled: true,
		LogsEnabled:    true,
	}, "test")
	require.NoError(t, err)
	assert.True(t, pHTTP.LogsEnabled)

	_, span := pHTTP.TracerProvider.Tracer("test").Start(t.Context(), "http-test-span")
	assert.True(t, span.SpanContext().IsValid())
	span.End()

	shutdownCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, pHTTP.Shutdown(shutdownCtx))

	pGRPC, err := Setup(t.Context(), config.OTelConfig{
		Enabled:        true,
		ServiceName:    "gosqlapi-test",
		Protocol:       "grpc",
		Endpoint:       "127.0.0.1:4317",
		Insecure:       true,
		SampleRatio:    0.5,
		TracesEnabled:  true,
		MetricsEnabled: true,
		LogsEnabled:    true,
	}, "test")
	require.NoError(t, err)

	shutdownCtx2, cancel2 := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel2()
	_ = pGRPC.Shutdown(shutdownCtx2)
}

func TestTraceContextHandler(t *testing.T) {
	t.Parallel()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(tracetest.NewInMemoryExporter()))
	t.Cleanup(func() { _ = tp.Shutdown(t.Context()) })

	var buf bytes.Buffer
	handler := NewTraceContextHandler(slog.NewJSONHandler(&buf, nil)).
		WithAttrs([]slog.Attr{slog.String("component", "test")}).
		WithGroup("req")
	logger := slog.New(handler)

	// Without span context: no trace_id/span_id injected.
	logger.InfoContext(t.Context(), "plain log")
	var first map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &first))
	assert.NotContains(t, first, "trace_id")
	assert.NotContains(t, first, "span_id")

	// With active span context: trace_id and span_id injected.
	buf.Reset()
	ctx, span := tp.Tracer("test").Start(t.Context(), "op")
	defer span.End()

	logger.InfoContext(ctx, "traced log")
	var second map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &second))
	assert.Equal(t, "test", second["component"])
	reqGroup, ok := second["req"].(map[string]any)
	require.True(t, ok, "expected req group in %v", second)
	assert.Equal(t, span.SpanContext().TraceID().String(), reqGroup["trace_id"])
	assert.Equal(t, span.SpanContext().SpanID().String(), reqGroup["span_id"])
}

func TestNewLoggerHandler_FansOutToOTel(t *testing.T) {
	t.Parallel()

	logExp := &memoryLogExporter{}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(logExp)))
	t.Cleanup(func() { _ = lp.Shutdown(t.Context()) })

	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(tracetest.NewInMemoryExporter()))
	t.Cleanup(func() { _ = tp.Shutdown(t.Context()) })

	var buf bytes.Buffer
	logger := slog.New(NewLoggerHandler(slog.NewJSONHandler(&buf, nil), lp, true, "1.2.3"))

	ctx, span := tp.Tracer("test").Start(t.Context(), "request")
	defer span.End()

	logger.InfoContext(ctx, "hello otel", "key", "val")

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	assert.Equal(t, "hello otel", line["msg"])
	assert.Equal(t, span.SpanContext().TraceID().String(), line["trace_id"])
	assert.Equal(t, span.SpanContext().SpanID().String(), line["span_id"])

	records := logExp.snapshot()
	require.Len(t, records, 1)
	assert.Equal(t, "hello otel", records[0].Body().AsString())
	assert.Equal(t, trace.SpanContextFromContext(ctx).TraceID(), records[0].TraceID())
	assert.Equal(t, trace.SpanContextFromContext(ctx).SpanID(), records[0].SpanID())
}
