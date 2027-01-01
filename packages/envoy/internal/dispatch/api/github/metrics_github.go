package github

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate/quotametrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const (
	snippetWaitSecondsMetric = "envoy_dispatch_github_snippet_wait_seconds"
	snippetWaitRefresh       = "refresh_token"
	snippetWaitRecheck       = "recheck_authority"
)

func RegisterSnippetWaitSeconds(registry *metrics.Registry) *metrics.FixedHistogram {
	return registry.NewFixedHistogram(snippetWaitSecondsMetric,
		"Seconds each snippet request waited for its linked account's token refresh (operation refresh_token) or repository authority recheck (operation recheck_authority), including the call's statements and waiting for shared work, once per invocation on success or error; excluded from envoy_dispatch_auth_duration_seconds; other counts an unknown operation",
		metrics.LimitBuckets, metrics.Label{Name: "operation", Values: []string{snippetWaitRefresh, snippetWaitRecheck}})
}

func (s *Server) TimeGitHubSnippetWait(operation string) func() {
	started := time.Now()
	return func() {
		s.GitHubSnippetWaitSeconds.Observe(time.Since(started).Seconds(), operation)
	}
}

const (
	gitHubRequestsMetric       = "envoy_dispatch_github_requests_total"
	gitHubRequestSecondsMetric = "envoy_dispatch_github_request_seconds"
	gitHubGraphQLPointsMetric  = "envoy_dispatch_github_graphql_points_total"
)

var gitHubRequestBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, githubapp.RequestTimeout.Seconds()}

// RegisterGitHubCalls must run before the first call to GitHub, so that the series miss no call
// that the counter counts.
func RegisterGitHubCalls(registry *metrics.Registry, counter *githubrate.Counter) {
	if registry == nil || counter == nil {
		return
	}
	quotametrics.Register(registry, counter.EnableQuotaObservation())
	requests := registry.NewCounter(gitHubRequestsMetric,
		"Calls this process made to GitHub, by installation (app-<id> for the App's JWT, none for neither), the budget GitHub's X-RateLimit-Resource named (none where it named none or there was no answer), caller kind and status class (2xx to 5xx, or error for no answer); a 304 and GET /rate_limit, which cost nothing, are not counted")
	seconds := registry.NewHistogram(gitHubRequestSecondsMetric,
		"Seconds from a call to GitHub to its answer's headers, or to its error, by budget and caller kind",
		gitHubRequestBuckets)
	points := registry.NewCounter(gitHubGraphQLPointsMetric,
		"GraphQL points this process's calls with an installation token measured, by installation and caller kind: the rise of an answer's X-RateLimit-Used over the largest this process's earlier answers in the window named, none for an answer with none before it; GitHub's used count covers the whole installation, so a rise can include points another holder spent")
	counter.SetRecorder(func(call githubrate.Call) {
		installation, resource, caller := [2]string{"installation", call.Installation}, [2]string{"resource", call.Resource}, [2]string{"caller", call.Caller}
		requests.Inc(installation, resource, caller, [2]string{"status_class", call.StatusClass})
		seconds.Observe(call.Duration.Seconds(), resource, caller)
		points.Add(int64(call.Points), installation, caller)
	})
}
