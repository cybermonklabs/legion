package stagefault

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// GitHubVariable names, in a staging candidate daemon's environment, the root of a local GitHub
// stand-in (githubtest/cmd/standin) that the daemon reads as GitHub's REST API in place of
// api.github.com, with StandInTokens as its App tokens: a single-node run of the staging scenario
// (scripts/e2e/plugin-resend-single-node.sh) reaches no real GitHub and holds no App key. A daemon
// whose environment names none reads GitHub as a production daemon does.
const GitHubVariable = "LEGION_STAGE_GITHUB_API"

// GitHubOwnerVariable names the account the stand-in's repositories belong to, on which
// StandInTokens answers both Apps installed.
const GitHubOwnerVariable = "LEGION_STAGE_GITHUB_OWNER"

// StandInToken is the token of every lease StandInTokens mints; the stand-in takes any token.
const StandInToken = "stage-stand-in-token"

// StandInTokens is the App token source of a daemon on the GitHub stand-in: each role's App is
// installed on Owner alone, its bot login is legion-<role>[bot], and each lease is StandInToken for
// an hour. It forgets nothing, since it mints every lease afresh.
type StandInTokens struct {
	Owner string
}

var (
	_ appauth.Source        = StandInTokens{}
	_ appauth.Installations = StandInTokens{}
	_ appauth.Logins        = StandInTokens{}
	_ appauth.Forgetter     = StandInTokens{}
)

func (s StandInTokens) lease(role appauth.AppRole) appauth.Lease {
	now := time.Now()
	login := "legion-" + string(role) + "[bot]"
	return appauth.Lease{
		Token: StandInToken, Minted: now, ExpiresAt: now.Add(time.Hour), Installation: "stand-in-" + string(role),
		Identity: appauth.GitIdentity{Name: login, Email: login + "@users.noreply.github.com"},
	}
}

// Token is a write lease of role's App.
func (s StandInTokens) Token(_ context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	return s.lease(role), nil
}

// ReadToken is a read lease of role's App, the same token.
func (s StandInTokens) ReadToken(_ context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	return s.lease(role), nil
}

// AppLogin is role's App's bot login.
func (s StandInTokens) AppLogin(_ context.Context, role appauth.AppRole) (string, error) {
	return "legion-" + string(role) + "[bot]", nil
}

// Forget drops nothing.
func (StandInTokens) Forget(appauth.AppRole, string) {}

// InstalledOn is whether repo is Owner's.
func (s StandInTokens) InstalledOn(_ context.Context, _ appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return strings.EqualFold(repo.Owner(), s.Owner), nil
}

// InstalledUnder answers as InstalledOn does: the stand-in redirects no name.
func (s StandInTokens) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return s.InstalledOn(ctx, role, repo)
}

// InstalledOwners is Owner, lowercased.
func (s StandInTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{strings.ToLower(s.Owner)}, nil
}
