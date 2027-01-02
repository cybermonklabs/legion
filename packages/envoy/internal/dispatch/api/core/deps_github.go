package core

import (
	"strings"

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
	BranchPass  BranchPass
}

// A BranchPass is where the repository_branches pass reads default branches: nowhere where Runs is
// false, each repository where Repository is "", and Repository alone otherwise. A verified close
// waits for a read of a repository's default branch only where the pass reads it: elsewhere no read
// comes on a schedule, so the close counts a merge on its stored record of the branch.
type BranchPass struct {
	Runs       bool
	Repository string
}

// Reads says whether the pass reads repo's default branch.
func (p BranchPass) Reads(repo string) bool {
	return p.Runs && (p.Repository == "" || strings.EqualFold(p.Repository, repo))
}

func (d *Deps) ResultsGitHubForAPI() *githubapp.Client {
	if d.ResultsGitHub != nil {
		return d.ResultsGitHub
	}
	return d.GitHub
}
