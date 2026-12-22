package api

import (
	"strconv"

	"github.com/sjawhar/envoy/githubrate"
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
	registerGitHubQuota(registry, counter.EnableQuotaObservation())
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

func registerGitHubQuota(registry *metrics.Registry, quota *githubrate.QuotaObserver) {
	const prefix = "github_api_rate_limit_"
	const (
		used = iota
		remaining
		limit
		reset
		ratio
		observed
		latest
		refusal
		overflow
	)
	families := []metrics.GaugeFamily{
		used:      {Name: prefix + "used", Help: "Used quota in the observed response with peak utilization"},
		remaining: {Name: prefix + "remaining", Help: "Remaining quota from the same peak response"},
		limit:     {Name: prefix + "limit", Help: "Quota limit from the same peak response"},
		reset:     {Name: prefix + "reset_timestamp_seconds", Help: "Unix time of the reset in the same peak response"},
		ratio:     {Name: prefix + "utilization_ratio", Help: "Peak used quota divided by the limit from the same response"},
		observed:  {Name: prefix + "observed_timestamp_seconds", Help: "Unix time when the peak response arrived"},
		latest:    {Name: prefix + "latest_response_timestamp_seconds", Help: "Unix time of the latest usable response for the same reset, even if it was below the peak"},
		refusal:   {Name: prefix + "last_refusal_timestamp_seconds", Help: "Unix time of the latest actual upstream rate-limit refusal by class"},
		overflow:  {Name: prefix + "window_overflow", Help: "1 when an observed reset did not fit the retained window slots and coverage is incomplete"},
	}
	registry.NewGaugeGroupFunc(families, func() [][]metrics.GaugeSample {
		snapshot := quota.Snapshot()
		samples := make([][]metrics.GaugeSample, len(families))
		n := len(snapshot.Windows)
		windows := samples[:latest+1]
		backing := make([]metrics.GaugeSample, len(windows)*n)
		for i := range windows {
			windows[i] = backing[:n:n]
			backing = backing[n:]
		}
		samples[refusal] = make([]metrics.GaugeSample, 0, len(snapshot.Refusals))
		samples[overflow] = make([]metrics.GaugeSample, 0, len(snapshot.Overflow))
		for i, window := range snapshot.Windows {
			labels := quotaLabels(window.QuotaSource, [2]string{"window_slot", strconv.Itoa(window.Slot)})
			samples[used][i] = metrics.GaugeSample{Labels: labels, Value: int64(window.Used)}
			samples[remaining][i] = metrics.GaugeSample{Labels: labels, Value: int64(window.Remaining)}
			samples[limit][i] = metrics.GaugeSample{Labels: labels, Value: int64(window.Limit)}
			samples[reset][i] = metrics.GaugeSample{Labels: labels, Value: window.Reset.Unix()}
			samples[ratio][i] = metrics.GaugeSample{Labels: labels, FloatValue: window.Utilization}
			samples[observed][i] = metrics.GaugeSample{Labels: labels, Value: window.ObservedAt.Unix()}
			samples[latest][i] = metrics.GaugeSample{Labels: labels, Value: window.LatestAt.Unix()}
		}
		for _, event := range snapshot.Refusals {
			labels := quotaLabels(event.QuotaSource, [2]string{"class", event.Class})
			samples[refusal] = append(samples[refusal], metrics.GaugeSample{Labels: labels, Value: event.At.Unix()})
		}
		for _, source := range snapshot.Overflow {
			samples[overflow] = append(samples[overflow], metrics.GaugeSample{Labels: quotaLabels(source, [2]string{}), Value: 1})
		}
		return samples
	})
}

func quotaLabels(source githubrate.QuotaSource, extra [2]string) [][2]string {
	labels := make([][2]string, 0, 4)
	if source.Installation != "" {
		labels = append(labels, [2]string{"installation", source.Installation})
	}
	labels = append(labels, [2]string{"resource", source.Resource}, [2]string{"source", "response"})
	if extra[0] != "" {
		labels = append(labels, extra)
	}
	return labels
}
