package core

import "github.com/sjawhar/envoy/internal/metrics"

type ServerGitHubState struct {
	GithubSnippets           GitHubSnippetFiles      `json:"-" dispatch:"private"`
	GitHubSnippetWaitSeconds *metrics.FixedHistogram `json:"-" dispatch:"private"`
}
