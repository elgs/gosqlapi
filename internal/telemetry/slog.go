package telemetry

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/trace"
)

// TraceContextHandler wraps an slog.Handler to inject trace_id and span_id
// attributes from the record context when an active span is present.
type TraceContextHandler struct {
	next slog.Handler
}

// NewTraceContextHandler wraps next with automatic trace_id and span_id correlation.
func NewTraceContextHandler(next slog.Handler) *TraceContextHandler {
	return &TraceContextHandler{next: next}
}

// Enabled delegates level filtering to the wrapped handler.
func (h *TraceContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle adds trace_id and span_id when ctx carries a valid SpanContext.
func (h *TraceContextHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r = r.Clone()
		r.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs returns a wrapped handler carrying the given attributes.
func (h *TraceContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &TraceContextHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup returns a wrapped handler scoped to the given group name.
func (h *TraceContextHandler) WithGroup(name string) slog.Handler {
	return &TraceContextHandler{next: h.next.WithGroup(name)}
}

// NewLoggerHandler wraps base with trace_id/span_id correlation and, when
// logsEnabled is true, fans out log records to the OpenTelemetry LoggerProvider.
func NewLoggerHandler(base slog.Handler, lp otellog.LoggerProvider, logsEnabled bool, version string) slog.Handler {
	correlated := NewTraceContextHandler(base)
	if !logsEnabled || lp == nil {
		return correlated
	}

	var opts []otelslog.Option
	opts = append(opts, otelslog.WithLoggerProvider(lp))
	if version != "" {
		opts = append(opts, otelslog.WithVersion(version))
	}

	otelHandler := otelslog.NewHandler(InstrumentationName, opts...)
	return slog.NewMultiHandler(correlated, otelHandler)
}
