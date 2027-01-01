//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"
)

func githubTestInput(options apitest.GithubTestOptions) github.GitHubDepsInput {
	return github.GitHubDepsInput{
		App:                      options.App,
		GitHubAPIBase:            options.GithubAPIBase,
		ResultsGitHubTokenSource: options.ResultsGitHubTokenSource,
		GitHubTokenKeys:          apitest.TestSigningKey,
		GitHubOAuth:              options.GithubOAuth,
		GitHubRate:               options.GithubRate,
	}
}
