package api

import (
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// githubDeps holds the github module's part of Deps.
type githubDeps struct {
	// GitHub calls the GitHub App API for architecture-source access checks and the web app's
	// GitHub reads; nil is the "no app credentials yet" state and answers ErrNoAppKey.
	GitHub *githubapp.Client
	// GitHubConnections opens user tokens for verified browser principals only. Nil is public-only.
	GitHubConnections *store.GitHubConnections
	// GitHubOAuth is the GitHub App's OAuth client of the account link (DepsInput.GitHubOAuth): what
	// refreshes a linked account's expired token pair and revokes an unlinked account's token. Nil
	// refreshes and revokes nothing.
	GitHubOAuth *githuboauth.Client
}

// GitHubDepsInput holds the github module's part of DepsInput.
type GitHubDepsInput struct {
	// App is the loaded GitHub App credentials (nil when unconfigured);
	// GitHubAPIBase overrides the GitHub API origin (DISPATCH_GITHUB_API_BASE).
	App           *auth.AppConfig
	GitHubAPIBase string
	// GitHubTokenKeys seal connection tokens. Empty keys disable linked-reader access.
	GitHubTokenKeys auth.SigningKeys
	// GitHubOAuth is the GitHub App's OAuth client of the account link, which the router builds of
	// its GitHub-link settings (routes.GitHubLink) where they are complete; see Deps.GitHubOAuth.
	GitHubOAuth *githuboauth.Client
	// GitHubRate is the process's one count of its calls to GitHub, which the GitHub client
	// counts on (githubapp.WithRateCounter), the rate reading reports and the GitHub series on
	// /metrics record (RegisterGitHubCalls, which cmd/dispatch calls); nil counts none.
	GitHubRate *githubrate.Counter
}

func newGitHubDeps(input GitHubDepsInput, database *store.Store) (githubDeps, error) {
	// The GitHub client counts its calls on the process's one Counter for the rate reading, and
	// obeys and records the rate limits every process shares (github_rate_limits): GitHub budgets
	// the App and each installation, not this process.
	options := []githubapp.Option{githubapp.WithRateCounter(input.GitHubRate)}
	if database != nil {
		options = append(options, githubapp.WithLimits(ratelimit.New(database.Pool)))
	}
	client, err := githubapp.New(input.App, input.GitHubAPIBase, options...)
	if err != nil {
		return githubDeps{}, err
	}
	var connections *store.GitHubConnections
	if database != nil && !input.GitHubTokenKeys.Empty() {
		connections = store.NewGitHubConnections(database.Pool, input.GitHubTokenKeys)
	}
	return githubDeps{GitHub: client, GitHubConnections: connections, GitHubOAuth: input.GitHubOAuth}, nil
}
