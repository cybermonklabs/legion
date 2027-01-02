package main

import (
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type reusedWriter struct{ header http.Header }

func (w *reusedWriter) Header() http.Header { return w.header }

func (*reusedWriter) Write(body []byte) (int, error) { return len(body), nil }

func (*reusedWriter) WriteHeader(int) {}

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process.
func TestObservingARequestAddsNoAllocation(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := accesslog.HandlerOn("/r", ok, nil, discard, nil)
	observer := accesslog.NewObserver(metrics.New(), []accesslog.TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
	observed := newHTTPServer(h, observer, httpanswer.Options{})
	bare := newHTTPServer(h, nil, httpanswer.Options{})
	observedRequest := httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(observed.BaseContext(nil))
	bareRequest := httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(bare.BaseContext(nil))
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

func serverErrorSeries(method, route string) string {
	return fmt.Sprintf(`%s{method=%q,route=%q}`, accesslog.ServerErrorsMetric, method, route)
}

func serverErrorsAtStart(t *testing.T) map[string]string {
	t.Helper()
	process := map[string]bool{}
	for _, row := range routing.All() {
		if row.Mux == routing.ProcessMux {
			process[row.Pattern] = true
		}
	}
	every, answered := map[string]bool{http.MethodHead: true, accesslog.OtherMethod: true}, map[string][]string{}
	for _, route := range api.DeclaredRoutes() {
		if route.Method != "" {
			every[route.Method] = true
		}
		if !process[route.Pattern] {
			answered[route.Pattern] = append(answered[route.Pattern], route.Method)
		}
	}
	if len(process) == 0 || len(answered) == 0 {
		t.Fatalf("the mount list holds %d routes of the process and %d of the router, so it shows nothing", len(process), len(answered))
	}
	for _, unnamed := range []string{"unmatched", "refused", "/assets/"} {
		answered[unnamed] = []string{""}
	}
	answered["/assets/{chunk}.js.map"] = []string{http.MethodGet}
	for _, tried := range []struct{ method, route string }{
		{http.MethodPost, "/api/v2/artifacts/{id}/asks"},
		{http.MethodPost, "/api/v2/issues/{key}/asks"},
		{http.MethodPatch, "/api/v2/asks/{id}"},
	} {
		answered[tried.route+"?dry_run=true"] = []string{tried.method}
	}
	series := map[string]string{}
	for route, methods := range answered {
		if slices.Contains(methods, "") {
			methods = slices.Collect(maps.Keys(every))
		}
		if slices.Contains(methods, http.MethodGet) {
			methods = append(methods, http.MethodHead)
		}
		for _, method := range methods {
			series[serverErrorSeries(method, route)] = "0"
		}
	}
	return series
}

func requireServerErrors(t *testing.T, when, scrape string, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for line := range strings.Lines(scrape) {
		if strings.HasPrefix(line, accesslog.ServerErrorsMetric+"{") {
			series, count, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "} ")
			got[series+"}"] = count
		}
	}
	for _, series := range slices.Sorted(maps.Keys(want)) {
		if count, found := got[series]; !found || count != want[series] {
			t.Errorf("%s: %s is %q (on the scrape: %t), want %s", when, series, count, found, want[series])
		}
	}
	for _, series := range slices.Sorted(maps.Keys(got)) {
		if _, wanted := want[series]; !wanted {
			t.Errorf("%s: the scrape holds %s %s, which no request can be counted under", when, series, got[series])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRequestSeriesIsOnMetrics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	const person = "alice@example.com"
	const route = "/api/v1/whoami"
	serve := func(t *testing.T) *httptest.Server {
		t.Helper()
		registry := metrics.New()
		observer := accesslog.NewObserver(registry, routes.TimedRoutes())
		handler := dispatchHandler(router, registry, database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, issuers{}, nil)
		server := httptest.NewUnstartedServer(nil)
		server.Config = newHTTPServer(handler, observer, httpanswer.Options{Metrics: registry})
		server.Start()
		t.Cleanup(server.Close)
		return server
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
		server := serve(t)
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
		for line := range strings.Lines(text) {
			if strings.Contains(line, `method="`+accesslog.OtherMethod+`"`) && !strings.HasPrefix(line, accesslog.ServerErrorsMetric) {
				t.Errorf("the scrape holds a request series of method %s: %s", accesslog.OtherMethod, line)
			}
		}
	})
	t.Run("server errors", func(t *testing.T) {
		t.Parallel()
		server, want := serve(t), serverErrorsAtStart(t)
		requireServerErrors(t, "before any request", scrape(t, server), want)
		const failing = "/auth/start"
		counted := map[string]string{}
		for _, request := range []struct {
			path, code string
			signIn     bool
			status     int
		}{
			{failing, "5xx", false, http.StatusServiceUnavailable},
			{route, "4xx", false, http.StatusUnauthorized},
			{route, "2xx", true, http.StatusOK},
		} {
			if status, body := send(t, server, http.MethodGet, request.path, request.signIn); status != request.status {
				t.Fatalf("GET %s answered %d %.200s, want %d", request.path, status, body, request.status)
			}
			counted[request.code] = fmt.Sprintf("%s_count{method=\"GET\",route=%q,code=%q} 1\n", accesslog.RequestDurationMetric, request.path, request.code)
		}
		testwait.Until(t, "the scrape to hold each of the three answers once", func() (string, bool) {
			text := scrape(t, server)
			return text, strings.Contains(text, counted["5xx"]) && strings.Contains(text, counted["4xx"]) && strings.Contains(text, counted["2xx"])
		})
		want[serverErrorSeries(http.MethodGet, failing)] = "1"
		requireServerErrors(t, "after a 503 of "+failing+" and a 401 and a 200 of "+route, scrape(t, server), want)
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
	if text, started := string(p.call(t, http.MethodGet, "/metrics", "", http.StatusOK)), serverErrorSeries(http.MethodGet, route)+" 0\n"; !strings.Contains(text, started) {
		t.Errorf("once the routes are open the scrape lacks %q:\n%s", started, text)
	}
	p.call(t, http.MethodGet, route, "", http.StatusOK)
	want := accesslog.RequestDurationMetric + `_count{method="GET",route="` + route + `",code="2xx"} 1`
	testwait.Until(t, "the scrape to hold the GET of "+route, func() (string, bool) {
		text := string(p.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
		return text, strings.Contains(text, want+"\n")
	})
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
}
