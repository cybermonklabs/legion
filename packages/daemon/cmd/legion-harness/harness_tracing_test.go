package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace/noop"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/agentdef"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/modelcall"
)

// A serving harness command installs a tracer provider from the OTEL_* variables, so a model
// call's span reaches the collector they name, from service legion-harness-<command>, once the
// command stops. Control: with no provider installed the span goes nowhere, and the test fails.
func TestAModelCallsSpanReachesTheCollector(t *testing.T) {
	// Not parallel: it sets the process's OTLP environment and global tracer provider.
	var mu sync.Mutex
	var services, spans []string
	collectorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req collector.ExportTraceServiceRequest
		if r.URL.Path != "/v1/traces" || proto.Unmarshal(body, &req) != nil {
			http.Error(w, "not an OTLP trace export", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, rs := range req.ResourceSpans {
			for _, kv := range rs.GetResource().GetAttributes() {
				if kv.Key == "service.name" {
					services = append(services, kv.GetValue().GetStringValue())
				}
			}
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					spans = append(spans, s.Name)
				}
			}
		}
		out, _ := proto.Marshal(&collector.ExportTraceServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(out)
	}))
	defer collectorSrv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collectorSrv.URL)
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	ctx := context.Background()
	stop, err := startTracing(ctx, "driver")
	if err != nil {
		t.Fatal(err)
	}
	client := modelcall.Client{Model: func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
		return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "hi"}}, Finish: "stop", Model: "m1"}}, nil
	}}
	route := modelcall.Route{Route: agentdef.Route{Provider: "fake", Model: "m1"}, Model: agentloop.Model{ID: "m1"}}
	build := func(modelcall.Route) (modelcall.Request, error) {
		return modelcall.Request{OutputTokens: 16, Time: 1e9}, nil
	}
	if _, err := client.Call(ctx, []modelcall.Route{route}, 0, build, nil); err != nil {
		t.Fatal(err)
	}
	stop()
	mu.Lock()
	defer mu.Unlock()
	if len(spans) != 1 || spans[0] != "chat m1" || len(services) != 1 || services[0] != "legion-harness-driver" {
		t.Fatalf("the collector got spans %q from services %q, want [chat m1] from [legion-harness-driver]", spans, services)
	}
}
