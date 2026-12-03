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
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A server built with the process's registry and its one Counter serves on /metrics each call
// made through the Counter's transport: a read with a registered installation token, a call the
// App's JWT signs, a pair of GraphQL queries whose second raised GitHub's used count by 12, and a
// search, each under its installation, the budget GitHub named, its caller kind and its status
// class, with the time each took by budget and caller kind and the GraphQL points by installation
// and caller kind. No series names a repository, a path or a token. The top bucket of the time is
// the GitHub client's own bound on a call.
func TestMetricsServeEachGitHubCountByInstallationBudgetAndCaller(t *testing.T) {
	t.Parallel()
	registry, counter := metrics.New(), githubrate.NewCounter()
	served := register(http.NewServeMux(), t.Context(), Deps{Metrics: registry, GitHubRate: counter})
	t.Cleanup(func() { waitBackgroundOf(t, served) })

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
		response.Body.Close()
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
	if top := gitHubRequestBuckets[len(gitHubRequestBuckets)-1]; top != githubapp.RequestTimeout.Seconds() {
		t.Errorf("the top bucket is %g s, want the client's bound on a call, githubapp.RequestTimeout, %g s", top, githubapp.RequestTimeout.Seconds())
	}
}
