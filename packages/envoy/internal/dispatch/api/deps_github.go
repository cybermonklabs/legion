package api

import (
	"errors"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type githubDeps struct {
	// GitHub calls the GitHub App API for architecture-source access checks and the web app's
	// GitHub reads; nil is the "no app credentials yet" state and answers ErrNoAppKey.
	GitHub *githubapp.Client
	// ResultsGitHub supplies repository reads for result attribution and comparison without a
	// GitHub App key. Other GitHub work must use GitHub.
	ResultsGitHub *githubapp.Client
	// GitHubConnections opens user tokens for verified browser principals only. Nil is public-only.
	GitHubConnections *store.GitHubConnections
	// GitHubOAuth is the GitHub App's OAuth client of the account link (DepsInput.GitHubOAuth): what
	// refreshes a linked account's expired token pair and revokes an unlinked account's token. Nil
	// refreshes and revokes nothing.
	GitHubOAuth             *githuboauth.Client
	invalidateGitHubHead    func(repository, head string, number int)
	invalidateGitHubAnswers func()
}

type GitHubDepsInput struct {
	// App is the loaded GitHub App credentials (nil when unconfigured);
	// GitHubAPIBase overrides the GitHub API origin (DISPATCH_GITHUB_API_BASE).
	App                      *auth.AppConfig
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	// GitHubTokenKeys seal connection tokens. Empty keys disable linked-reader access.
	GitHubTokenKeys auth.SigningKeys
	// GitHubOAuth is the GitHub App's OAuth client of the account link, which the router builds of
	// its GitHub-link settings (routes.GitHubLink) where they are complete; see Deps.GitHubOAuth.
	GitHubOAuth *githuboauth.Client
	// GitHubRate is the process's one count of its calls to GitHub, which the GitHub client
	// counts on (githubapp.WithRateCounter), the rate reading reports and the GitHub series on
	// /metrics record (RegisterGitHubCalls, which cmd/dispatch calls); nil counts none.
	GitHubRate        *githubrate.Counter
	GitHubConditional *githubapp.ConditionalReads
	// InvalidateGitHubHead expires the proxy's cache on a local database notification.
	InvalidateGitHubHead func(repository, head string, number int)
	// InvalidateGitHubAnswers expires proxy answers after a gap in database notices.
	InvalidateGitHubAnswers func()
}

func newGitHubDeps(input GitHubDepsInput, database *store.Store) (githubDeps, error) {
	// The GitHub client counts its calls on the process's one Counter for the rate reading, and
	// obeys and records the rate limits every process shares (github_rate_limits): GitHub budgets
	// the App and each installation, not this process.
	options := []githubapp.Option{
		githubapp.WithRateCounter(input.GitHubRate),
		githubapp.WithConditionalReads(input.GitHubConditional),
	}
	if database != nil {
		options = append(options, githubapp.WithLimits(ratelimit.New(database.Pool)))
	}
	var client, resultsGitHub *githubapp.Client
	var err error
	if input.ResultsGitHubTokenSource != nil {
		if err := RefuseMixedGitHubCredentials(input.App, input.ResultsGitHubTokenSource); err != nil {
			return githubDeps{}, err
		}
		resultsGitHub, err = githubapp.NewRepositoryReader(input.GitHubAPIBase, input.ResultsGitHubTokenSource, options...)
	} else {
		client, err = githubapp.New(input.App, input.GitHubAPIBase, options...)
	}
	if err != nil {
		return githubDeps{}, err
	}
	var connections *store.GitHubConnections
	if database != nil && !input.GitHubTokenKeys.Empty() {
		connections = store.NewGitHubConnections(database.Pool, input.GitHubTokenKeys)
	}
	return githubDeps{
		GitHub: client, ResultsGitHub: resultsGitHub, GitHubConnections: connections,
		GitHubOAuth: input.GitHubOAuth, invalidateGitHubHead: input.InvalidateGitHubHead,
		invalidateGitHubAnswers: input.InvalidateGitHubAnswers,
	}, nil
}

// RefuseMixedGitHubCredentials keeps the results-only token out of the App client's jobs.
func RefuseMixedGitHubCredentials(app *auth.AppConfig, source githubapp.RepositoryTokenSource) error {
	if source != nil && app != nil && app.PEM != "" {
		return errors.New("DISPATCH_GITHUB_READ_BROKER_PROFILE cannot be used with a GitHub App private key")
	}
	return nil
}

func (d *Deps) resultsGitHub() *githubapp.Client {
	if d.ResultsGitHub != nil {
		return d.ResultsGitHub
	}
	return d.GitHub
}
