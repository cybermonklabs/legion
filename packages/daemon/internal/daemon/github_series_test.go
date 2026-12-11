package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/metrics"
)

type githubSeriesFailure struct{}

func (githubSeriesFailure) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("connection failed")
}

func githubSeriesRegistry() *metrics.Registry {
	return metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Apps: []string{"implement", "review", "other"}, GitHubCallers: []string{"pull_request_reads", "outbox", "other", callerRateReading}})
}

func githubSeriesText(reg *metrics.Registry) string {
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return w.Body.String()
}

func TestGitHubRequestsCountByInstallationCallerAndStatus(t *testing.T) {
	github := rateStandIn(t, rateInstallation{id: "4242", owner: "acme", repository: "acme/widgets"})
	target, err := url.Parse(github.url)
	if err != nil { t.Fatal(err) }
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "core")
		switch r.URL.Path {
		case "/200": w.WriteHeader(200)
		case "/304": w.WriteHeader(304)
		case "/403": w.WriteHeader(403); fmt.Fprint(w, `{"message":"secondary rate limit"}`)
		case "/429": w.WriteHeader(429)
		case "/repos/o/r/issues/1/comments": w.WriteHeader(201)
		default: proxy.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	apps := config.GitHubApps{Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key}}
	tokens, counter := countingTokens(apps, server.URL, quietLogger())
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	t.Cleanup(tokens.Close)
	reg := githubSeriesRegistry()
	wireGitHubMetrics(counter, reg)
	ctx := context.Background()
	if _, err := tokens.ListInstallations(ctx, appauth.Implement); err != nil { t.Fatal(err) }
	lease, err := tokens.Token(ctx, appauth.Implement, "acme")
	if err != nil { t.Fatal(err) }
	send := func(method, path, caller string) {
		t.Helper()
		req, err := http.NewRequestWithContext(githubrate.WithCaller(ctx, caller), method, server.URL+path, nil)
		if err != nil { t.Fatal(err) }
		req.Header.Set("Authorization", "Bearer "+lease.Token)
		response, err := githubrest.HTTPClient().Do(req)
		if err != nil { t.Fatal(err) }
		response.Body.Close()
	}
	for _, path := range []string{"/200", "/304", "/403", "/429"} { send(http.MethodGet, path, "pull_request_reads") }
	send(http.MethodPost, "/repos/o/r/issues/1/comments", "outbox")
	unidentified, err := http.NewRequestWithContext(githubrate.WithCaller(ctx, "outbox"), http.MethodGet, server.URL+"/200", nil)
	if err != nil { t.Fatal(err) }
	response, err := githubrest.HTTPClient().Do(unidentified)
	if err != nil { t.Fatal(err) }
	response.Body.Close()
	failed, err := http.NewRequestWithContext(githubrate.WithCaller(ctx, "outbox"), http.MethodGet, server.URL+"/failed", nil)
	if err != nil { t.Fatal(err) }
	failed.Header.Set("Authorization", "Bearer "+lease.Token)
	if _, err := counter.Transport(githubSeriesFailure{}).RoundTrip(failed); err == nil { t.Fatal("expected a transport error") }
	body := githubSeriesText(reg)
	for _, code := range []string{"200", "304", "403", "429"} {
		want := fmt.Sprintf(`legion_github_requests_total{app="implement",bucket="core",caller="pull_request_reads",code="%s",installation="4242",project="TEST"} 1`, code)
		if !strings.Contains(body, want) { t.Errorf("missing %s\n%s", want, body) }
	}
	for _, want := range []string{
		`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="201",installation="4242",project="TEST"} 1`,
		`legion_github_requests_total{app="implement",bucket="core",caller="other",code="200",installation="none",project="TEST"}`,
		`legion_github_requests_total{app="implement",bucket="other",caller="outbox",code="error",installation="4242",project="TEST"} 1`,
		`legion_github_requests_total{app="other",bucket="core",caller="outbox",code="200",installation="none",project="TEST"} 1`,
		`legion_github_content_writes_total{app="implement",project="TEST"} 1`,
	} { if !strings.Contains(body, want) { t.Errorf("missing %s\n%s", want, body) } }
}

func TestGitHubRateReadingPublishesBothBuckets(t *testing.T) {
	github := rateStandIn(t, rateInstallation{id: "42", owner: "acme", repository: "acme/widgets"})
	apps := config.GitHubApps{Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key}}
	rig := newRateRig(t, github, apps)
	reg := githubSeriesRegistry()
	rig.reader.setMetrics(reg)
	rig.reader.pass(context.Background())
	body := githubSeriesText(reg)
	for _, want := range []string{
		`legion_github_rate_used{app="implement",bucket="core",installation="42",project="TEST"} 420`,
		`legion_github_rate_limit{app="implement",bucket="core",installation="42",project="TEST"} 5000`,
		`legion_github_rate_used{app="implement",bucket="graphql",installation="42",project="TEST"} 42`,
		`legion_github_rate_limit{app="implement",bucket="graphql",installation="42",project="TEST"} 5000`,
	} { if !strings.Contains(body, want) { t.Errorf("missing %s\n%s", want, body) } }
}

func TestGitHubContentWritesIncludeTheBranchResetMutation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/git/ref/heads/main":
			fmt.Fprint(w, `{"ref":"refs/heads/main","object":{"sha":"base","type":"commit"}}`)
		case "/repos/acme/widgets/git/ref/heads/work":
			fmt.Fprint(w, `{"ref":"refs/heads/work","object":{"sha":"merged","type":"commit"}}`)
		case "/repos/acme/widgets":
			fmt.Fprint(w, `{"node_id":"R_1"}`)
		case "/graphql":
			fmt.Fprint(w, `{"data":{"updateRefs":{"clientMutationId":null},"viewer":{"login":"bot"}}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	counter := githubrate.NewCounter()
	counter.RegisterInstallation("token", "4242", "implement")
	reg := githubSeriesRegistry()
	wireGitHubMetrics(counter, reg)
	githubrest.SetTransport(counter.Transport(nil))
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	rest := githubrest.Client{Token: "token", API: server.URL + "/repos/acme/widgets"}
	graph := githubrest.Client{Token: "token", API: server.URL + "/graphql"}
	ctx := context.Background()
	if _, err := ghbranch.Reset(ctx, rest, graph, ghrepo.MustParse("acme/widgets"), "work", "main", "", "merged", nil); err != nil { t.Fatal(err) }
	for _, query := range []string{`query { viewer { login } }`, `{ viewer { login } }`} {
		var answer map[string]any
		if err := graph.GraphQL(ctx, query, nil, &answer); err != nil { t.Fatal(err) }
	}
	body := githubSeriesText(reg)
	want := `legion_github_content_writes_total{app="implement",project="TEST"} 1`
	if !strings.Contains(body, want) { t.Fatalf("missing %s\n%s", want, body) }
}
