package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery/citargets"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"

	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

type GithubDeps struct {
	// GitHub calls the GitHub App API for architecture-source access checks and the web app's
	// GitHub reads; nil is the "no app credentials yet" state and answers ErrNoAppKey.
	GitHub *githubapp.Client
	// ResultsGitHub supplies repository reads for result attribution and comparison without a
	// GitHub App key. Other GitHub work must use GitHub.
	ResultsGitHub *githubapp.Client
	// GitHubConnections opens user tokens for verified browser principals only. Nil is public-only.
	GitHubConnections *dispatchgithub.Connections
	// GitHubOAuth is the GitHub App's OAuth client of the account link (DepsInput.GitHubOAuth): what
	// refreshes a linked account's expired token pair and revokes an unlinked account's token. Nil
	// refreshes and revokes nothing.
	GitHubOAuth *githuboauth.Client
}

func (d *Deps) ResultsGitHubForAPI() *githubapp.Client {
	if d.ResultsGitHub != nil {
		return d.ResultsGitHub
	}
	return d.GitHub
}

func (d *Deps) CITargetReader() *citargets.Reader {
	if d.GitHub != nil {
		return citargets.NewReader(d.GitHub)
	}
	return citargets.NewReader(d.ResultsGitHub)
}
