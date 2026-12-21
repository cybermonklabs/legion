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
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// Source is w's Apps as the daemon's token source.
func Source(w *githubtest.World) appauth.Source { return source{w} }

type source struct{ w *githubtest.World }

// Token is a write lease for the whole installation of role's App on owner.
func (s source) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return s.lease(role, owner, false)
}

// ReadToken is a read-only lease for the whole installation of role's App on owner.
func (s source) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return s.lease(role, owner, true)
}

// InstalledOwners are the owners role's App is installed on, lowercased and sorted.
func (s source) InstalledOwners(_ context.Context, role appauth.AppRole) ([]string, error) {
	app, ok := s.w.AppOfRole(string(role))
	if !ok {
		return nil, fmt.Errorf("the World has no App of role %s", role)
	}
	return s.w.InstalledOwners(app.Slug), nil
}

func (s source) lease(role appauth.AppRole, owner string, read bool) (appauth.Lease, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return appauth.Lease{}, fmt.Errorf("the %s App's token names no owner account to mint on", role)
	}
	app, ok := s.w.AppOfRole(string(role))
	if !ok {
		return appauth.Lease{}, fmt.Errorf("the World has no App of role %s", role)
	}
	grant, err := s.w.Token(app.Slug, owner, read)
	switch {
	case errors.Is(err, githubtest.ErrNotInstalled):
		return appauth.Lease{}, fmt.Errorf("%w: %w", appauth.ErrNotInstalled, err)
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
