//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
)

type GithubTestOptions struct {
	App                      *auth.AppConfig
	GithubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	GithubOAuth              *githuboauth.Client
	GithubRate               *githubrate.Counter
}
