//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

type GithubTestOptions struct {
	App                      *auth.AppConfig
	GithubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	GithubOAuth              *githuboauth.Client
	GithubRate               *githubrate.Counter
}
