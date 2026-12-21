package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// TestAHistoryCallIsCountedUnderItsOwnCaller: a read of a commit's pull requests made under the
// api caller kind (delivery's ReadCommitPulls) attributes a pull request from its commit history,
// and the counter (githubapp.WithRateCounter), whose recorder sees each call it counts with its
// caller kind (githubrate.Counter.SetRecorder), counts that history's call, its commit list's page,
// under the commit_history caller kind and no other, and every other call of the read under api.
func TestAHistoryCallIsCountedUnderItsOwnCaller(t *testing.T) {
	t.Parallel()
	counter := githubrate.NewCounter()
	var mu sync.Mutex
	recorded := map[string]int{}
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		recorded[call.Caller]++
	})
	const head = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	var served, listed atomic.Int64
	mux := http.NewServeMux()
	answer := func(pattern string, body func(r *http.Request) string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			served.Add(1)
			header := w.Header()
			header.Set("X-RateLimit-Resource", githubrate.Core)
			header.Set("X-RateLimit-Used", "1")
			header.Set("X-RateLimit-Limit", "5000")
			header.Set("X-RateLimit-Reset", reset)
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
			}
			_, _ = io.WriteString(w, body(r))
		})
	}
	answer("GET /repos/acme/widgets/installation", func(*http.Request) string {
		return `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`
	})
	answer("POST /app/installations/77/access_tokens", func(*http.Request) string {
		return fmt.Sprintf(`{"token":"ghs_history","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	answer("GET /repos/acme/widgets/commits/"+head+"/pulls", func(*http.Request) string {
		return `[{"number":7,"title":"Tidy the build","body":"","html_url":"https://github.com/acme/widgets/pull/7","state":"open",
			"updated_at":"2026-11-05T07:15:08Z","head":{"ref":"tidy","sha":"` + head + `","repo":{"full_name":"acme/widgets"}},
			"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}]`
	})
	answer("GET /repos/acme/widgets/pulls/7/commits", func(*http.Request) string {
		listed.Add(1)
		return `[{"sha":"` + head + `","commit":{"message":"Tidy the build"}}]`
	})
	github := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.history", PEM: fixtureAppPEM(t)}, github.URL, githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatal(err)
	}
	pulls, err := delivery.NewAttributor().ReadCommitPulls(githubrate.WithCaller(t.Context(), "api"), storetest.Open(t).Pool, client, nil, delivery.HeadAnswers{}, "acme/widgets", head, time.Now())
	if err != nil || len(pulls.Heads) != 1 || !pulls.Heads[0].AttributionComplete {
		t.Fatalf("the read answered %+v: %v; want pull request 7 attributed from its commit history", pulls, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if listed.Load() != 1 || recorded["commit_history"] != 1 {
		t.Errorf("the counter counted %d calls under commit_history, and GitHub served %d pages of the commit list; want one of each", recorded["commit_history"], listed.Load())
	}
	total := 0
	for _, calls := range recorded {
		total += calls
	}
	if want := int(served.Load()) - 1; recorded["api"] != want || total != int(served.Load()) {
		t.Errorf("the counter counted %v of the %d calls GitHub served; want the commit list's under commit_history and the other %d under api", recorded, served.Load(), want)
	}
}
