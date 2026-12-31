package github

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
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
