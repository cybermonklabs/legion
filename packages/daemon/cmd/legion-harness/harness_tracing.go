package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const tracingShutdownBound = 5 * time.Second

const exportRequestBound = 10 * time.Second

const tracesEndpointSetting = "LEGION_HARNESS_OTLP_TRACES_ENDPOINT"

func startTracing(ctx context.Context, command string) (stop func(), err error) {
	endpoint := os.Getenv(tracesEndpointSetting)
	if endpoint == "" {
		return func() {}, nil
	}
	if err := checkTracesEndpoint(endpoint); err != nil {
		return nil, err
	}
	exporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(endpoint),
		otlptracehttp.WithHeaders(map[string]string{}),
		otlptracehttp.WithTLSClientConfig(nil),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		otlptracehttp.WithEncoding(otlptracehttp.EncodingProtobuf),
		otlptracehttp.WithHTTPClient(&http.Client{Timeout: exportRequestBound, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}),
	)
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

func checkTracesEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("%s does not parse as a URL", tracesEndpointSetting)
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	switch {
	case u.Scheme != "http" && u.Scheme != "https", u.Hostname() == "", u.Port() != "" && (err != nil || port == 0):
		return fmt.Errorf("%s is not an http or https URL with a host name and a port from 1 to 65535", tracesEndpointSetting)
	case u.User != nil, u.RawQuery != "", u.ForceQuery, u.Fragment != "", u.EscapedPath() != u.Path:
		return fmt.Errorf("%s holds user info, a query, a fragment or an escaped path, which the OTLP exporter drops or rewrites", tracesEndpointSetting)
	}
	return nil
}
