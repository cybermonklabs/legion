//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func githubTestInput(options apitest.GithubTestOptions) api.GitHubDepsInput {
	return api.GitHubDepsInput{
		App:                      options.App,
		GitHubAPIBase:            options.GithubAPIBase,
		ResultsGitHubTokenSource: options.ResultsGitHubTokenSource,
		GitHubTokenKeys:          apitest.TestSigningKey,
		GitHubOAuth:              options.GithubOAuth,
		GitHubRate:               options.GithubRate,
	}
}
