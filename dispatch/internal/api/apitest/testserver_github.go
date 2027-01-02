//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
)

type GithubTestOptions struct {
	App                      *auth.AppConfig
	GithubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	GithubOAuth              *githuboauth.Client
	GithubRate               *githubrate.Counter
}
