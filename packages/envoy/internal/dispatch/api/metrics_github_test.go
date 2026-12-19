package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The process's registry, with RegisterGitHubCalls run on it and the process's one Counter,
// serves on /metrics each call made through the Counter's transport: a read with a registered
// installation token, a call the App's JWT signs, a pair of GraphQL queries whose second raised
// GitHub's used count by 12, and a search, each under its installation, the budget GitHub named,
// its caller kind and its status class, with the time each took by budget and caller kind and the
// GraphQL points by installation and caller kind. No series names a repository, a path or a token.
// The top bucket of the time is the GitHub client's own bound on a call.
func TestMetricsServeEachGitHubCountByInstallationBudgetAndCaller(t *testing.T) {
	t.Parallel()
	registry, counter := metrics.New(), githubrate.NewCounter()
	RegisterGitHubCalls(registry, counter)

	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	var queries atomic.Int64
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		resource, used := githubrate.Core, 4213
		switch {
		case r.URL.Path == "/graphql":
			resource, used = githubrate.GraphQL, 100+12*int(queries.Add(1)-1)
		case strings.HasPrefix(r.URL.Path, "/search/"):
			resource, used = "search", 3
		}
		header := w.Header()
		header.Set("X-RateLimit-Resource", resource)
		header.Set("X-RateLimit-Used", strconv.Itoa(used))
		header.Set("X-RateLimit-Limit", "5000")
		header.Set("X-RateLimit-Reset", reset)
		_, _ = io.WriteString(w, `{}`)
	}})
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}
	get := func(ctx context.Context, method, path, authorization string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, method, github.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", authorization)
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		if err := response.Body.Close(); err != nil {
			t.Fatalf("%s %s: close the answer's body: %v", method, path, err)
		}
	}
	api := githubrate.WithCaller(context.Background(), "api")
	ciReconcile := githubrate.WithCaller(context.Background(), "ci_reconcile")
	get(api, http.MethodGet, "/repos/acme/widgets/pulls/1", "Bearer ghs_first")
	get(githubrate.WithApp(githubrate.WithCaller(context.Background(), "webhook_redelivery"), "4242"), http.MethodGet, "/app/hook/deliveries?per_page=100", "Bearer app-jwt")
	get(ciReconcile, http.MethodPost, "/graphql", "Bearer ghs_first")
	get(ciReconcile, http.MethodPost, "/graphql", "Bearer ghs_first")
	get(api, http.MethodGet, "/search/issues?q=repo%3Aacme%2Fwidgets", "Bearer ghs_first")

	scraped := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scraped, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	text := scraped.Body.String()
	for _, want := range []string{
		`envoy_dispatch_github_requests_total{installation="101",resource="core",caller="api",status_class="2xx"} 1`,
		`envoy_dispatch_github_requests_total{installation="app-4242",resource="core",caller="webhook_redelivery",status_class="2xx"} 1`,
		`envoy_dispatch_github_requests_total{installation="101",resource="graphql",caller="ci_reconcile",status_class="2xx"} 2`,
		`envoy_dispatch_github_requests_total{installation="101",resource="search",caller="api",status_class="2xx"} 1`,
		`envoy_dispatch_github_request_seconds_count{resource="core",caller="api"} 1`,
		`envoy_dispatch_github_request_seconds_count{resource="core",caller="webhook_redelivery"} 1`,
		`envoy_dispatch_github_request_seconds_count{resource="graphql",caller="ci_reconcile"} 2`,
		`envoy_dispatch_github_request_seconds_count{resource="search",caller="api"} 1`,
		`envoy_dispatch_github_request_seconds_bucket{resource="graphql",caller="ci_reconcile",le="20"} 2`,
		`envoy_dispatch_github_graphql_points_total{installation="101",caller="ci_reconcile"} 12`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("/metrics holds no line %s:\n%s", want, text)
		}
	}
	if points := strings.Count(text, "\nenvoy_dispatch_github_graphql_points_total{"); points != 1 {
		t.Errorf("/metrics holds %d GraphQL points series, want the one GraphQL pair's:\n%s", points, text)
	}
	for _, private := range []string{"acme", "widgets", "ghs_first", "app-jwt", "/repos", "/graphql", "/search"} {
		if strings.Contains(text, private) {
			t.Errorf("/metrics names %q:\n%s", private, text)
		}
	}
}

// R1's GitHub calls by installation are the calls GitHub charges: sum by (installation) of
// envoy_dispatch_github_requests_total{status_class!="error"}. A charged call with an installation
// token adds 1 there under its installation; a 304 and a GET /rate_limit with the same token cost
// nothing and add nothing to any series; a call refused before GitHub answers is counted only under
// status_class="error", so it adds nothing to the sum either.
func TestGitHubCallsCountOnlyChargedCalls(t *testing.T) {
	t.Parallel()
	registry, counter := metrics.New(), githubrate.NewCounter()
	RegisterGitHubCalls(registry, counter)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", githubrate.Core)
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}})
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	counter.Register("ghs_charged", "202")
	client := &http.Client{Transport: counter.Transport(nil)}
	call := func(base, path, etag string) error {
		request, err := http.NewRequestWithContext(githubrate.WithCaller(context.Background(), "api"), http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer ghs_charged")
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, response.Body)
		return response.Body.Close()
	}
	charged := func() (sum, errors int64) {
		t.Helper()
		scraped := httptest.NewRecorder()
		registry.Handler().ServeHTTP(scraped, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.SplitSeq(scraped.Body.String(), "\n") {
			labels, value, ok := strings.Cut(strings.TrimPrefix(line, GitHubRequestsMetric+"{"), "} ")
			if !ok || !strings.HasPrefix(line, GitHubRequestsMetric+"{") || !strings.Contains(labels, `installation="202"`) {
				continue
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("%s: the count is no integer: %v", line, err)
			}
			if strings.Contains(labels, `status_class="error"`) {
				errors += n
			} else {
				sum += n
			}
		}
		return sum, errors
	}

	if err := call(github.URL, "/repos/acme/widgets/pulls/1", ""); err != nil {
		t.Fatal(err)
	}
	if sum, errors := charged(); sum != 1 || errors != 0 {
		t.Fatalf("after one charged call the installation's charged sum is %d and its error count %d, want 1 and 0", sum, errors)
	}
	if err := call(github.URL, "/repos/acme/widgets/pulls/1", `"etag-1"`); err != nil {
		t.Fatal(err)
	}
	if err := call(github.URL, "/rate_limit", ""); err != nil {
		t.Fatal(err)
	}
	if sum, errors := charged(); sum != 1 || errors != 0 {
		t.Errorf("a 304 and a GET /rate_limit moved the installation's charged sum to %d and its error count to %d, want 1 and 0", sum, errors)
	}
	if err := call(refused.URL, "/repos/acme/widgets/pulls/1", ""); err == nil {
		t.Fatal("a call to a closed listener got an answer")
	}
	if sum, errors := charged(); sum != 1 || errors != 1 {
		t.Errorf("a refused call left the installation's charged sum at %d and its error count at %d, want 1 and 1", sum, errors)
	}
}
