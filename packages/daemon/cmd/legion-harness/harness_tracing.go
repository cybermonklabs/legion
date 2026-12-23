package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// tracingShutdownBound bounds the flush of a command's spans on its exit.
const tracingShutdownBound = 5 * time.Second

// startTracing installs the global tracer provider of a serving harness command, so the spans of
// its model calls reach a collector. It exports over OTLP only when OTEL_EXPORTER_OTLP_ENDPOINT or
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set; the exporter reads the other OTEL_* variables
// itself. The spans carry service.name legion-harness-<command>. stop flushes and shuts the
// provider down; with no endpoint set it does nothing.
func startTracing(ctx context.Context, command string) (stop func(), err error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" {
		return func() {}, nil
	}
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("the OTLP trace exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(attribute.String("service.name", "legion-harness-"+command)))
	if err != nil {
		return nil, fmt.Errorf("the trace resource: %w", err)
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))
	otel.SetTracerProvider(provider)
	return func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), tracingShutdownBound)
		defer cancel()
		_ = provider.Shutdown(shutdown)
	}, nil
}
