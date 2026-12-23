package api

import (
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/quotametrics"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The series of the process's calls to GitHub, each told to the recorder of the process's one
// githubrate.Counter (RegisterGitHubCalls). No label holds a repository, a path or a token: the
// installation is GitHub's installation id, app-<id> for a call the App's JWT signs, or none; the
// resource is the budget GitHub's X-RateLimit-Resource names, or none; the caller is one of the
// process's fixed caller kinds (githubrate.WithCaller); and the status class is one of five. The
// load test's judge reads the count of calls by its name, GitHubRequestsMetric.
const (
	GitHubRequestsMetric       = "envoy_dispatch_github_requests_total"
	gitHubRequestSecondsMetric = "envoy_dispatch_github_request_seconds"
	gitHubGraphQLPointsMetric  = "envoy_dispatch_github_graphql_points_total"
)

// gitHubRequestBuckets are the bounds, in seconds, of the time a call to GitHub takes to its
// answer's headers. The top bound is the client's own bound on one call, so a call that ran into
// it lands in the top bucket or past it.
var gitHubRequestBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, githubapp.RequestTimeout.Seconds()}

// RegisterGitHubCalls adds the process's request metrics and its quota response snapshot.
// Dispatch calls it once at startup, before starting any GitHub traffic.
func RegisterGitHubCalls(registry *metrics.Registry, counter *githubrate.Counter) {
	if registry == nil || counter == nil {
		return
	}
	quotametrics.Register(registry, counter.EnableQuotaObservation())
	requests := registry.NewCounter(GitHubRequestsMetric,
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
