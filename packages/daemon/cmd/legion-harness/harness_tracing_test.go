package main

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace/noop"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

var genericHeaders = []string{"Authorization", "X-Generic", "X-Generic-Traces"}

type otlpCollector struct {
	url                      string
	mu                       sync.Mutex
	requests                 int
	headers, services, spans []string
}

func newOTLPCollector(t *testing.T) *otlpCollector {
	t.Helper()
	c := &otlpCollector{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.requests++
		for _, name := range genericHeaders {
			if v := r.Header.Get(name); v != "" {
				c.headers = append(c.headers, name+": "+v)
			}
		}
		body, _ := io.ReadAll(r.Body)
		var req collector.ExportTraceServiceRequest
		if r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/x-protobuf" ||
			r.Header.Get("Content-Encoding") != "" || proto.Unmarshal(body, &req) != nil {
			http.Error(w, "not an uncompressed protobuf OTLP trace export to /v1/traces", http.StatusBadRequest)
			return
		}
		for _, rs := range req.ResourceSpans {
			for _, kv := range rs.GetResource().GetAttributes() {
				if kv.Key == "service.name" {
					c.services = append(c.services, kv.GetValue().GetStringValue())
				}
			}
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					c.spans = append(c.spans, s.Name)
				}
			}
		}
		out, _ := proto.Marshal(&collector.ExportTraceServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

func (c *otlpCollector) got() (requests int, headers, services, spans []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests, c.headers, c.services, c.spans
}

func serveOneModelCall(t *testing.T) {
	t.Helper()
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
}

func setGenericOTLPEnvironment(t *testing.T, to string) {
	t.Helper()
	ca := httptest.NewTLSServer(http.NotFoundHandler())
	ca.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", to)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", to+"/v1/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer generic-token,X-Generic=generic")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "Authorization=generic-traces,X-Generic-Traces=generic")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", writeFile(t, "generic-ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw}))))
	t.Setenv("OTEL_EXPORTER_OTLP_COMPRESSION", "gzip")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/json")
	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_always_on")
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })
}

// A serving harness command exports its spans to the OTLP/HTTP URL in LEGION_HARNESS_OTLP_TRACES_ENDPOINT
// alone. The OTEL_EXPORTER_OTLP_* settings, which a pod sets for Oh My Pi's spans and the spend
// collector, reach nothing: with the harness's variable unset the command installs no tracer provider
// and sends nothing; beside it, a model call's span reaches the harness's URL, from service
// legion-harness-<command>, once the command stops, as uncompressed protobuf with none of their
// headers and without their certificate; and a redirect from the harness's URL is not followed.
// Controls: a harness that reads the generic endpoint, or installs a provider while its variable is
// unset, fails the first case; one that keeps a generic header, the certificate, the compression or
// the protocol, or installs no provider, fails the second; one that follows redirects fails the third,
// and one that sends nothing to its URL fails the second and the third.
func TestAModelCallsSpanReachesTheHarnessEndpointAlone(t *testing.T) {
	// Not parallel: it sets the process's OTLP environment and global tracer provider.
	for _, tc := range []struct{ name, own string }{
		{"the generic variables alone", ""},
		{"the harness's own URL beside them", "collector"},
		{"a redirect from the harness's URL to the generic collector", "redirect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generic := newOTLPCollector(t)
			setGenericOTLPEnvironment(t, generic.url)
			t.Setenv(tracesEndpointSetting, "")
			var own *otlpCollector
			var redirected atomic.Int32
			switch tc.own {
			case "":
				if err := os.Unsetenv(tracesEndpointSetting); err != nil {
					t.Fatal(err)
				}
			case "collector":
				own = newOTLPCollector(t)
				t.Setenv(tracesEndpointSetting, own.url+"/v1/traces")
			case "redirect":
				redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					redirected.Add(1)
					http.Redirect(w, r, generic.url+"/v1/traces", http.StatusTemporaryRedirect)
				}))
				t.Cleanup(redirect.Close)
				t.Setenv(tracesEndpointSetting, redirect.URL+"/v1/traces")
			}
			serveOneModelCall(t)
			if tc.own == "redirect" && redirected.Load() == 0 {
				t.Errorf("the harness's URL got no request, want the export that it redirects")
			}
			if n, headers, services, spans := generic.got(); n != 0 {
				t.Errorf("the generic collector got %d requests (headers %q) of spans %q from services %q, want none", n, headers, spans, services)
			}
			if tc.own == "" {
				if provider := otel.GetTracerProvider(); provider != (noop.TracerProvider{}) {
					t.Errorf("with %s unset the harness installed the tracer provider %T, want none", tracesEndpointSetting, provider)
				}
			}
			if own == nil {
				return
			}
			_, headers, services, spans := own.got()
			if len(spans) != 1 || spans[0] != "chat m1" || len(services) != 1 || services[0] != "legion-harness-driver" {
				t.Errorf("the harness's collector got spans %q from services %q, want [chat m1] from [legion-harness-driver]", spans, services)
			}
			if len(headers) != 0 {
				t.Errorf("the harness's collector got the generic headers %q, want none", headers)
			}
		})
	}
}

// Each serving command stops before it opens its database, with an error that names
// LEGION_HARNESS_OTLP_TRACES_ENDPOINT as an operator writes it, when that variable holds no http or
// https URL with a host name and a port from 1 to 65535, or holds user info, a query, a fragment or an
// escaped path, which the exporter would drop or rewrite. The error does not repeat any part of the
// value, which can hold a credential.
// Controls: with the variable unset, or holding a plain URL, each command gets past tracing and stops
// at its database file; a harness that only checks that the value parses, reads a port as a host,
// skips the port range, or keeps those URL parts starts with such a value, and one that prints the
// value or the parser's error shows its secret.
func TestAHarnessEndpointThatIsNoURLStopsTheCommand(t *testing.T) {
	// Not parallel: it sets the process's OTLP environment and global tracer provider.
	const setting = "LEGION_HARNESS_OTLP_TRACES_ENDPOINT"
	missing := t.TempDir() + "/missing-dsn"
	serve := []string{"--postgres-dsn-file", missing, "--stdio", "--stdio-actor", "person:a@example.com"}
	commands := []struct {
		args []string
		next string
	}{
		{append([]string{"gateway"}, serve...), missing},
		{append([]string{"run"}, serve...), missing},
		{[]string{"driver", "--postgres-dsn-file", missing}, missing},
		{[]string{"executor"}, "--postgres-dsn-file names no file"},
	}
	for _, tc := range []struct {
		name, value string
		refused     bool
	}{
		{"unset", "", false},
		{"a plain URL", "http://127.0.0.1:9/v1/traces", false},
		{"an IPv6 URL", "https://[::1]:9/v1/traces", false},
		{"no scheme", "localhost:4318", true},
		{"no scheme before a path", "spend.internal.theorem.dev/v1/traces", true},
		{"ftp", "ftp://collector.example/v1/traces", true},
		{"no host", "http://", true},
		{"a port and no host name", "http://:4318/v1/traces", true},
		{"port zero", "http://collector.example:0/v1/traces", true},
		{"a port above 65535", "http://collector.example:65536/v1/traces", true},
		{"no parse", "http://[::1", true},
		{"no parse with a password", "http://user:secret", true},
		{"user info", "http://user:secret@collector.example/v1/traces", true},
		{"a query", "http://collector.example/v1/traces?token=secret", true},
		{"a fragment", "http://collector.example/v1/traces#secret", true},
		{"an escaped path", "http://collector.example/secret%2Ftenant/v1/traces", true},
		{"an escaped space the exporter trims", "http://collector.example/v1/traces%20", true},
	} {
		for _, c := range commands {
			t.Run(c.args[0]+"/"+tc.name, func(t *testing.T) {
				setGenericOTLPEnvironment(t, "http://127.0.0.1:9")
				t.Setenv(setting, tc.value)
				if tc.value == "" {
					if err := os.Unsetenv(setting); err != nil {
						t.Fatal(err)
					}
				}
				code, _, stderr := harnessRun(t, c.args...)
				named, next := strings.Contains(stderr, setting), strings.Contains(stderr, c.next)
				switch {
				case tc.refused && (code != 1 || !named || next):
					t.Errorf("legion-harness %s with %s=%q exited %d, stderr %q; want exit 1 and an error naming %s before the database", c.args[0], setting, tc.value, code, stderr, setting)
				case tc.refused && strings.Contains(stderr, "secret"):
					t.Errorf("legion-harness %s with %s=%q wrote stderr %q, which repeats the value's secret", c.args[0], setting, tc.value, stderr)
				case !tc.refused && (code != 1 || named || !next):
					t.Errorf("legion-harness %s with %s=%q exited %d, stderr %q; want exit 1 at the database file (%q) and no error naming %s", c.args[0], setting, tc.value, code, stderr, c.next, setting)
				}
			})
		}
	}
}
