package worldauth

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
)

func Source(w *githubtest.World) appauth.Source { return source{w} }

type source struct{ w *githubtest.World }

func (s source) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return s.lease(role, owner, false)
}

func (s source) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return s.lease(role, owner, true)
}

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
		Token:        grant.Token,
		ExpiresAt:    now.Add(time.Hour),
		Minted:       now.Add(-time.Minute),
		Identity:     appauth.GitIdentity{Name: app.Login, Email: fmt.Sprintf("%d+%s@users.noreply.github.com", app.ID, app.Login)},
		Installation: strconv.FormatInt(grant.Installation, 10),
	}, nil
}
