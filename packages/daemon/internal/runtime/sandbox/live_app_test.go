//go:build e2e

package sandbox

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type implementTokens struct {
	apps      *appauth.Manager
	repos     []ghrepo.Repository
	installed *appauth.Installed
	left      *appauth.LeftOut
}

func (t implementTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	lease, err := t.apps.ReadToken(ctx, appauth.Implement, repo.Owner())
	return lease.Token, err
}

func (t implementTokens) Credential(ctx context.Context, issue string, _ claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	return appauth.GitHubCredential(t.apps, servesOneOf(t.repositories), ghrepo.Renames{},
		t.installed, t.left, appauth.RoleApps{},
		slog.Default())(ctx, issue, claim.RoleImplementer, repo)
}

func (t implementTokens) ControllerCredential(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
	return appauth.ControllerCredential(implementApp{t.apps}, servesOneOf(t.repositories), ghrepo.Renames{},
		t.installed, t.left,
		slog.Default())(ctx, defaultOwner)
}

type implementApp struct{ apps *appauth.Manager }

func (a implementApp) Token(ctx context.Context, _ appauth.AppRole, owner string) (appauth.Lease, error) {
	return a.apps.Token(ctx, appauth.Implement, owner)
}

func (a implementApp) ReadToken(ctx context.Context, _ appauth.AppRole, owner string) (appauth.Lease, error) {
	return a.apps.ReadToken(ctx, appauth.Implement, owner)
}

func (a implementApp) InstalledOwners(ctx context.Context, _ appauth.AppRole) ([]string, error) {
	return a.apps.InstalledOwners(ctx, appauth.Implement)
}

func (t implementTokens) ProjectDirs(repo ghrepo.Repository, roles []appauth.AppRole) []string {
	return appauth.GitHubDirs(servesOneOf(t.repositories), ghrepo.Renames{}, t.installed, t.left, roles, repo)
}

func (t implementTokens) repositories() []ghrepo.Repository { return t.repos }

func (r *liveRig) resolveApp() (err error) {
	apps := appauth.New(config.GitHubApps{Implement: config.GitHubApp{AppID: r.env.appID, TokenCommand: r.env.appTokenCommand}}, appauth.Options{})
	defer func() {
		if err != nil {
			apps.Close()
		}
	}()
	branches := make([]string, 2)
	var identity runtime.GitIdentity
	for i, repo := range []ghrepo.Repository{r.env.repo, r.env.repoSecondOwner} {
		lease, err := apps.Token(r.ctx, appauth.Implement, repo.Owner())
		if err != nil {
			return fmt.Errorf("minting the implement App's installation token for %s: %w", repo.Owner(), err)
		}
		if branches[i], err = ghbranch.DefaultBranch(r.ctx, githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI("", repo)}, repo); err != nil {
			return err
		}
		if i == 0 {
			identity = lease.Identity
		}
	}
	r.tokens = implementTokens{apps: apps, repos: []ghrepo.Repository{r.env.repo, r.env.repoSecondOwner},
		installed: appauth.NewInstalled(), left: appauth.NewLeftOut()}
	r.identity, r.defaultBranch, r.secondDefaultBranch = identity, branches[0], branches[1]
	return nil
}
