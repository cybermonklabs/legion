package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type reusedWriter struct{ header http.Header }

func (w *reusedWriter) Header() http.Header { return w.header }

func (*reusedWriter) Write(body []byte) (int, error) { return len(body), nil }

func (*reusedWriter) WriteHeader(int) {}

func baseOf(s *http.Server) context.Context {
	if s.BaseContext == nil {
		return context.Background()
	}
	return s.BaseContext(nil)
}

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process.
func TestObservingARequestAddsNoAllocation(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := accesslog.HandlerOn("/r", ok, nil, discard)
	observer := accesslog.NewObserver(metrics.New(), []string{http.MethodGet})
	observed := newHTTPServer(h, time.Now, observer)
	bare := newHTTPServer(h, time.Now, nil)
	observedRequest := httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(baseOf(observed))
	bareRequest := httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(baseOf(bare))
	allocs := func(serve func()) float64 {
		fewest := testing.AllocsPerRun(1000, serve)
		for range 2 {
			fewest = min(fewest, testing.AllocsPerRun(1000, serve))
		}
		return fewest
	}
	for _, answer := range []struct{ name, contentType string }{
		{"a reply", "application/json; charset=utf-8"},
		{"an event stream", "text/event-stream"},
	} {
		t.Run(answer.name, func(t *testing.T) {
			observedWriter := &reusedWriter{header: http.Header{"Content-Type": {answer.contentType}}}
			bareWriter := &reusedWriter{header: http.Header{"Content-Type": {answer.contentType}}}
			observed.Handler.ServeHTTP(observedWriter, observedRequest)
			bare.Handler.ServeHTTP(bareWriter, bareRequest)
			observedAllocs := allocs(func() { observed.Handler.ServeHTTP(observedWriter, observedRequest) })
			bareAllocs := allocs(func() { bare.Handler.ServeHTTP(bareWriter, bareRequest) })
			perRequest := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				bare.Handler.ServeHTTP(w, r.WithContext(accesslog.WithObserver(r.Context(), observer)))
			})
			wrappedAllocs := allocs(func() { perRequest.ServeHTTP(bareWriter, bareRequest) })
			if wrappedAllocs < bareAllocs+1 {
				t.Fatalf("the control: a per-request wrapper serves a request in %v allocations, %v bare, so the comparison cannot see one", wrappedAllocs, bareAllocs)
			}
			if observedAllocs > bareAllocs {
				t.Fatalf("observing a request adds %v allocations a request (%v observed, %v bare)", observedAllocs-bareAllocs, observedAllocs, bareAllocs)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRequestSeriesIsOnMetrics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	const person = "alice@example.com"
	const route = "/api/v1/whoami"
	serve := func(t *testing.T, observed bool) (*httptest.Server, *metrics.Registry) {
		t.Helper()
		registry := metrics.New()
		var observer *accesslog.Observer
		if observed {
			observer = accesslog.NewObserver(registry, mountedMethods())
		}
		handler := dispatchHandler(router, registry, database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
		server := httptest.NewUnstartedServer(nil)
		server.Config = newHTTPServer(handler, time.Now, observer)
		server.Start()
		t.Cleanup(server.Close)
		return server, registry
	}
	send := func(t *testing.T, server *httptest.Server, method, path string, signIn bool) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if signIn {
			request = signedIn(t, request, person)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("%s %s: read the body: %v", method, path, err)
		}
		return response.StatusCode, string(body)
	}
	requests := func(t *testing.T, server *httptest.Server) {
		t.Helper()
		for _, request := range []struct {
			method, path string
			signIn       bool
		}{
			{http.MethodGet, "/healthz", false},
			{http.MethodGet, route, true},
			{http.MethodHead, route, true},
		} {
			if status, body := send(t, server, request.method, request.path, request.signIn); status != http.StatusOK {
				t.Fatalf("%s %s answered %d %.200s, want 200", request.method, request.path, status, body)
			}
		}
	}
	scrape := func(t *testing.T, server *httptest.Server) string {
		t.Helper()
		status, body := send(t, server, http.MethodGet, "/metrics", false)
		if status != http.StatusOK {
			t.Fatalf("GET /metrics answered %d %.200s, want 200", status, body)
		}
		return body
	}
	get := accesslog.RequestDurationMetric + `_count{method="GET",route="` + route + `",code="2xx"} 1`
	head := accesslog.RequestDurationMetric + `_count{method="HEAD",route="` + route + `",code="2xx"} 1`

	t.Run("observed", func(t *testing.T) {
		t.Parallel()
		server, _ := serve(t, true)
		requests(t, server)
		text := testwait.Until(t, "the scrape to hold the GET and the HEAD of "+route, func() (string, bool) {
			text := scrape(t, server)
			return text, strings.Contains(text, get+"\n") && strings.Contains(text, head+"\n")
		})
		for _, untimed := range []string{"/healthz", "/metrics"} {
			if strings.Contains(text, `route="`+untimed+`"`) {
				t.Errorf("the scrape holds a request series of %s:\n%s", untimed, text)
			}
		}
		if strings.Contains(text, `method="`+accesslog.OtherMethod+`"`) {
			t.Errorf("the scrape holds a request series of method %s:\n%s", accesslog.OtherMethod, text)
		}
	})
	t.Run("control: no observer", func(t *testing.T) {
		t.Parallel()
		server, registry := serve(t, false)
		requests(t, server)
		if text := scrape(t, server); strings.Contains(text, accesslog.RequestDurationMetric) {
			t.Fatalf("the scrape of a server with no observer holds the request series:\n%s", text)
		}
		if text := string(registry.Text(accesslog.RequestDurationMetric)); text != "" {
			t.Fatalf("the registry of a server with no observer holds the request series:\n%s", text)
		}
	})
}

func TestAStepOnProcessTimesItsRequestsUnderTheirMethods(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	const route = "/api/v1/whoami"
	p.call(t, http.MethodGet, route, "", http.StatusOK)
	want := accesslog.RequestDurationMetric + `_count{method="GET",route="` + route + `",code="2xx"} 1`
	testwait.Until(t, "the scrape to hold the GET of "+route, func() (string, bool) {
		text := string(p.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
		return text, strings.Contains(text, want+"\n")
	})
	testwait.Until(t, "the scrape to hold a sample of both closing gauges, which the process reads on a loop of its own from its start", func() (string, bool) {
		text := string(p.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
		return text, strings.Contains(text, "\nenvoy_dispatch_projects_closing ") && strings.Contains(text, "\nenvoy_dispatch_projects_closing_oldest_seconds ")
	})
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
}
