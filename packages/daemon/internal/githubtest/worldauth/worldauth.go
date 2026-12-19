// Package worldauth is the stand-in GitHub's token source as the daemon takes one: an
// appauth.Source (the daemon's overrides.workflowTokens) whose leases are installation tokens of a
// githubtest.World's Apps, one App per Legion App role (githubtest.App.Role). It is a package of its
// own because githubtest cannot import appauth: the tests of appauth, githubrest and leakguard, which
// appauth imports, import githubtest.
package worldauth

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// Source is w's Apps as the daemon's token source.
func Source(w *githubtest.World) appauth.Source { return source{w} }

type source struct{ w *githubtest.World }

// Token is a lease of role's App on owner, at what its installation may do there.
func (s source) Token(_ context.Context, role appauth.AppRole, owner string, repositories []string) (appauth.Lease, error) {
	return s.lease(role, owner, repositories, false)
}

// ReadToken is a lease of role's App on owner that may only read.
func (s source) ReadToken(_ context.Context, role appauth.AppRole, owner string, repositories []string) (appauth.Lease, error) {
	return s.lease(role, owner, repositories, true)
}

// InstalledOwners are the owners role's App is installed on, lowercased and sorted.
func (s source) InstalledOwners(_ context.Context, role appauth.AppRole) ([]string, error) {
	app, ok := s.w.AppOfRole(string(role))
	if !ok {
		return nil, fmt.Errorf("the World has no App of role %s", role)
	}
	return s.w.InstalledOwners(app.Slug), nil
}

// lease mints the token for repositories of owner alone, as appauth's Tokens narrows each lease. It
// refuses what appauth's Manager refuses before it mints (an owner with no name, a request naming no
// repository and a name ghrepo.Parse refuses), and answers the World's refusals as the Manager answers
// GitHub's: appauth.ErrNotInstalled for an owner the App is not installed on, and
// appauth.ErrNarrowingRefused for a repository the installation does not hold.
func (s source) lease(role appauth.AppRole, owner string, repositories []string, read bool) (appauth.Lease, error) {
	if owner == "" || len(repositories) == 0 {
		return appauth.Lease{}, fmt.Errorf("a %s token names owner %q and repositories %v: a token needs both", role, owner, repositories)
	}
	for _, name := range repositories {
		if _, err := ghrepo.Parse(fmt.Sprintf("a repository the %s App's token on %s names", role, owner), owner+"/"+name); err != nil {
			return appauth.Lease{}, err
		}
	}
	app, ok := s.w.AppOfRole(string(role))
	if !ok {
		return appauth.Lease{}, fmt.Errorf("the World has no App of role %s", role)
	}
	grant, err := s.w.Token(app.Slug, owner, read, repositories...)
	switch {
	case errors.Is(err, githubtest.ErrNotInstalled):
		return appauth.Lease{}, fmt.Errorf("%w: %w", appauth.ErrNotInstalled, err)
	case errors.Is(err, githubtest.ErrNotHeld):
		return appauth.Lease{}, fmt.Errorf("%w (repositories %v of %s): %w", appauth.ErrNarrowingRefused, repositories, owner, err)
	case err != nil:
		return appauth.Lease{}, err
	}
	now := time.Now()
	return appauth.Lease{
		Token:     grant.Token,
		ExpiresAt: now.Add(time.Hour),
		// A minute old, so no caller waits for a token GitHub has just issued.
		Minted:       now.Add(-time.Minute),
		Identity:     appauth.GitIdentity{Name: app.Login, Email: fmt.Sprintf("%d+%s@users.noreply.github.com", app.ID, app.Login)},
		Installation: strconv.FormatInt(grant.Installation, 10),
	}, nil
}
