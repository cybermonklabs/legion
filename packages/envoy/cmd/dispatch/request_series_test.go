package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reusedWriter is a response writer that keeps nothing and allocates nothing: its header is one
// map it reuses, so a count of a request's allocations counts the server's alone.
type reusedWriter struct{ header http.Header }

func (w *reusedWriter) Header() http.Header { return w.header }

func (*reusedWriter) Write(body []byte) (int, error) { return len(body), nil }

func (*reusedWriter) WriteHeader(int) {}

// baseOf is the context net/http's Serve builds each of s's requests on: what s.BaseContext
// answers where it is set, and context.Background() where it is not.
func baseOf(s *http.Server) context.Context {
	if s.BaseContext == nil {
		return context.Background()
	}
	return s.BaseContext(nil)
}

// Timing a request into the request series adds no allocation to it: the server main runs
// (newHTTPServer) with an observer serves a request, once the request's series exists, with no
// more allocations than the same server with none. The observer rides the server's base context,
// which net/http builds once for its listener, and not a wrapper that builds a context and a
// request for each request. The answer carries the Content-Type of an API answer, a reply, or of
// an event stream, timed at its first byte: the observer reads it to decide which. The control
// measures that wrapper on the server with no observer and sees the comparison count what it adds.
//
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
	// allocs is the fewest allocations a request of three measures of 1000 requests each: an
	// allocation of the server's comes with every request of each measure, and one of a goroutine
	// the test binary runs beside it (TestMain's early builds) with some.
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
			// Each writer's header holds the answer's Content-Type from the start, so the handler
			// sets no header and allocates none.
			observedWriter := &reusedWriter{header: http.Header{"Content-Type": {answer.contentType}}}
			bareWriter := &reusedWriter{header: http.Header{"Content-Type": {answer.contentType}}}
			// The first request makes the request's series.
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

// The request series' methods are every method a route is mounted under, with HEAD beside GET,
// so no mounted method is counted as other. The mounted routes are read from the API table, its
// test hooks included, and from the mounts declared beside it, which this binary links as the
// process does: the control rows show each source was read.
func TestTheMountedMethodsAreEveryDeclaredMethodWithHEAD(t *testing.T) {
	t.Parallel()
	declared := api.DeclaredRoutes()
	for _, row := range []api.MountedRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/whoami"},
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/_test/ask-attributes"},
		{Method: http.MethodGet, Pattern: "/ws/live"},
		{Method: http.MethodGet, Pattern: "/healthz"},
		{Method: http.MethodPost, Pattern: "/auth/github/start"},
		{Pattern: "/"},
	} {
		if !slices.Contains(declared, row) {
			t.Errorf("the declared routes lack %q %s", row.Method, row.Pattern)
		}
	}
	want := []string{http.MethodHead}
	for _, route := range declared {
		if route.Method != "" {
			want = append(want, route.Method)
		}
	}
	slices.Sort(want)
	want = slices.Compact(want)
	if got := mountedMethods(); !slices.Equal(got, want) {
		t.Fatalf("mountedMethods() = %q, want %q", got, want)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if !slices.Contains(want, method) {
			t.Errorf("the mounted methods %q lack %s", want, method)
		}
	}
}

// The request series is on the server's /metrics. The root handler as serve builds it
// (dispatchHandler around the router), on the server main runs with an observer, times a request
// to a route of the API table, a HEAD on that GET route under HEAD, and neither a probe nor a
// scrape, which write no request line. The control is the same server with no observer, whose
// scrape holds no request series.
func TestTheRequestSeriesIsOnMetrics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	const person = "alice@example.com"
	const route = "/api/v1/whoami"
	// serve answers a server main runs around router with observer, which may be nil, and its
	// registry.
	serve := func(t *testing.T, observed bool) (*httptest.Server, *metrics.Registry) {
		t.Helper()
		registry := metrics.New()
		var observer *accesslog.Observer
		if observed {
			observer = accesslog.NewObserver(registry, mountedMethods())
		}
		handler := dispatchHandler(router, registry, database, healthProbeOf(t, database), nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
		server := httptest.NewUnstartedServer(nil)
		server.Config = newHTTPServer(handler, time.Now, observer)
		server.Start()
		t.Cleanup(server.Close)
		return server, registry
	}
	// send sends method path to server, signed in as person where signIn is set, and answers the
	// status and body, read to the end.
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
	// requests sends a probe, then a GET and a HEAD of route signed in, each answered 200.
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
		// A request is observed as its handler returns, which can come after its client read the
		// answer: the scrape is read until it holds both.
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

// A step-on process times its requests into the request series as a step-off one does. Its server
// listens before the database, on an observer with no method yet, and serve mounts the router's
// methods on it before the readiness gate opens, so a request to a route of the API table, once
// /readyz is ready, is in the series under its own method and not under accesslog.OtherMethod.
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
	// A request is observed as its handler returns, which can come after its client read the
	// answer: the scrape is read until it holds it.
	testwait.Until(t, "the scrape to hold the GET of "+route, func() (string, bool) {
		text := string(p.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
		return text, strings.Contains(text, want+"\n")
	})
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
}
