// The implement App the Stage 4a harness mints provisioning tokens from: the fake GitHub's, through
// a token command the fake takes (kindtest.Rig.AppTokenCommand). The rig is live_test.go.

package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fakegithub"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// implementTokens is the harness's ProvisionTokens: the implement App's installation token on
// the owner of the repository it is minted for, narrowed to reading, from the token command the
// rig hands the harness (resolveApp), so the harness holds no App key. repos are the run's
// repositories, the first the run's own. installed and left are the two records the bundles
// write and the directory set reads — the owners each App's last bundle read installed, and
// what those mints find GitHub refuses — as the daemon's three share one pair
// (appauth.Installed, appauth.LeftOut, internal/daemon's sandboxRuntime).
type implementTokens struct {
	apps      *appauth.Manager
	repos     []ghrepo.Repository
	installed *appauth.Installed
	left      *appauth.LeftOut
}

func (t implementTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	// The reading lease and nothing else, as the daemon's own adapter mints it (internal/daemon's
	// implementTokens): a refusal is returned as it came, since the App is this run's own and a
	// refusal here is a misconfigured proof that must fail the run loudly.
	lease, err := t.apps.ReadToken(ctx, appauth.Implement, repo.Owner())
	return lease.Token, err
}

// Credential is the credential the harness's bundles are over (appauth.BundlesOf): the daemon's
// own bundle (appauth.GitHubCredential) over the owners the implement App is installed on, with
// every lease minted as that App, the one the harness holds — at most one directory per owner, each
// holding that owner's lease at the App's permissions cut to its grant (INFRA-2543). Every role is
// rendered as the implementer's, so Stage 4a proves the files reach each role, follow the lease
// and pick the directory a command names, not which App a role writes as; Stage 4b's daemon
// hands each role its own.
func (t implementTokens) Credential(ctx context.Context, _ claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	return appauth.GitHubCredential(implementApp{t.apps}, servesOneOf(t.repositories), ghrepo.Renames{},
		t.installed, t.left, nil, slog.Default())(ctx, claim.RoleImplementer, repo)
}

// ControllerCredential is the harness's ControllerCredential (Options.ControllerCredential): the
// controller's own bundle by default owner (appauth.ControllerCredential), which a controller
// pod's refresh asks for the owner its Secret records. It mints as the implement App, the one App
// the harness holds, where the daemon's own mints as the review App (implementApp).
func (t implementTokens) ControllerCredential(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
	return appauth.ControllerCredential(implementApp{t.apps}, servesOneOf(t.repositories), ghrepo.Renames{},
		t.installed, t.left, slog.Default())(ctx, defaultOwner)
}

// implementApp mints every lease, and reads every installation, as the implement App, whichever
// App role asks: the harness holds that App alone.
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

// ProjectDirs is the harness's GitHubDirs (Options.GitHubDirs): the directories a bundle built
// now for repo would hold (appauth.GitHubDirs), from the record the last bundle of each App
// wrote, which is what Credential renders, so the two answers move together as the daemon's own
// do.
func (t implementTokens) ProjectDirs(repo ghrepo.Repository, roles []appauth.AppRole) []string {
	return appauth.GitHubDirs(servesOneOf(t.repositories), ghrepo.Renames{}, t.installed, t.left, roles, repo)
}

// repositories is the run's repositories, which the harness serves (servesOneOf) as the daemon
// serves a repository GitHub answers both role Apps installed on (internal/daemon's
// servesRepository).
func (t implementTokens) repositories() []ghrepo.Repository { return t.repos }

// resolveApp mints the implement App's tokens through the token command newKindLiveEnv set up,
// which releases the fake GitHub's installation tokens as the secrets broker's github-app secret
// releases the real App's. The token manager runs it in token mode (appauth's TokenCommand) for
// each of the run's two repositories' owners, reading the App's identity from the fake GitHub as
// GitHub's API, and with those tokens reads each repository's default branch as GitHub names it,
// the base every launch on it provisions at. No key reaches the harness.
func (r *liveRig) resolveApp() (err error) {
	github := r.env.kind.GitHub.Client()
	apps := appauth.New(config.GitHubApps{Implement: config.GitHubApp{AppID: r.env.appID, TokenCommand: r.env.appTokenCommand}},
		appauth.Options{BaseURL: fakegithub.API, HTTPClient: github})
	// The rig owns the manager once it is stored in r.tokens, and closes it in close; until then a
	// failure closes it here, so a token command still running never outlives the harness.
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
		if branches[i], err = defaultBranch(r.ctx, github, lease.Token, repo); err != nil {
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

// defaultBranch is repo's default branch as GitHub's REST API names it (GET /repos/{owner}/{name}),
// read with token through client.
func defaultBranch(ctx context.Context, client *http.Client, token string, repo ghrepo.Repository) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fakegithub.API+"/repos/"+repo.String(), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("read %s's default branch: %w", repo, err)
	}
	defer response.Body.Close()
	var answer struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK || answer.DefaultBranch == "" {
		return "", fmt.Errorf("GET /repos/%s answered %d naming default branch %q (%v)", repo, response.StatusCode, answer.DefaultBranch, err)
	}
	return answer.DefaultBranch, nil
}
