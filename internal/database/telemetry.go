package database

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/elgs/gosqlcrud"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/dbconv"
	"go.opentelemetry.io/otel/trace"
)

const instrumentationName = "github.com/elgs/gosqlapi/internal/database"

// DBSystemName maps a gosqlcrud dialect to the OpenTelemetry db.system.name attribute value.
func DBSystemName(dbType gosqlcrud.DbType) dbconv.SystemNameAttr {
	switch dbType {
	case gosqlcrud.SQLite:
		return dbconv.SystemNameSQLite
	case gosqlcrud.MySQL:
		return dbconv.SystemNameMySQL
	case gosqlcrud.PostgreSQL:
		return dbconv.SystemNamePostgreSQL
	case gosqlcrud.SQLServer:
		return dbconv.SystemNameMicrosoftSQLServer
	case gosqlcrud.Oracle:
		return dbconv.SystemNameOracleDB
	default:
		return dbconv.SystemNameOtherSQL
	}
}

func (d *Database) configureTelemetry(name string, tp trace.TracerProvider, mp metric.MeterProvider) {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	if mp == nil {
		mp = otel.GetMeterProvider()
	}

	d.name = name
	d.tracer = tp.Tracer(instrumentationName, trace.WithSchemaURL(semconv.SchemaURL))
	// NewClientOperationDuration only errors if the underlying meter fails; fallback is noop.
	d.opDuration, _ = dbconv.NewClientOperationDuration(
		mp.Meter(instrumentationName, metric.WithSchemaURL(semconv.SchemaURL)),
	)
}

func (d *Database) startOp(
	ctx context.Context,
	operation string,
	collection string,
	queryText string,
	extra ...attribute.KeyValue,
) (context.Context, func(error)) {
	if d.tracer == nil {
		d.configureTelemetry(d.name, nil, nil)
	}

	sysName := DBSystemName(d.DBType())
	spanName := operation
	if spanName == "" {
		spanName = "db.operation"
	} else if collection != "" {
		spanName = operation + " " + collection
	}

	attrs := make([]attribute.KeyValue, 0, 5+len(extra))
	attrs = append(attrs, semconv.DBSystemNameKey.String(string(sysName)))
	if d.name != "" {
		attrs = append(attrs, semconv.DBNamespace(d.name))
	}
	if operation != "" {
		attrs = append(attrs, semconv.DBOperationName(operation))
	}
	if collection != "" {
		attrs = append(attrs, semconv.DBCollectionName(collection))
	}
	if queryText != "" {
		attrs = append(attrs, semconv.DBQueryText(queryText))
	}
	attrs = append(attrs, extra...)

	start := time.Now()
	ctx, span := d.tracer.Start(ctx, spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)

	return ctx, func(err error) {
		metricAttrs := make([]attribute.KeyValue, 0, 4)
		if d.name != "" {
			metricAttrs = append(metricAttrs, d.opDuration.AttrNamespace(d.name))
		}
		if operation != "" {
			metricAttrs = append(metricAttrs, d.opDuration.AttrOperationName(operation))
		}
		if collection != "" {
			metricAttrs = append(metricAttrs, d.opDuration.AttrCollectionName(collection))
		}
		if err != nil && !errors.Is(err, ErrRecordNotFound) {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			metricAttrs = append(metricAttrs, d.opDuration.AttrErrorType(dbconv.ErrorTypeOther))
		}

		d.opDuration.Record(ctx, time.Since(start).Seconds(), sysName, metricAttrs...)
		span.End()
	}
}

func sqlOperationName(sqlText string) string {
	fields := strings.Fields(sqlText)
	if len(fields) == 0 {
		return "EXEC"
	}
	return strings.ToUpper(fields[0])
}
