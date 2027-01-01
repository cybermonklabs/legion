package tmux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type appLeaseTokens struct{ leaseTokens }

func (appLeaseTokens) Token(_ context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(app) + "-write-" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

type renewingAppLeaseTokens struct {
	leaseTokens
	round      int
	duringMint func()
}

func (a *renewingAppLeaseTokens) Token(_ context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	if a.duringMint != nil {
		a.duringMint()
	}
	return appauth.Lease{Token: fmt.Sprintf("%s-write-%s-%d", app, owner, a.round), ExpiresAt: staticCredentialExpiry}, nil
}

func TestOutsideTaskRefreshKeepsTheOriginalRepositoryApp(t *testing.T) {
	t.Parallel()
	type selectedRepositoryRole struct{}
	const outsideRole claim.Role = "source-builder"
	repo := ghrepo.MustParse("acme/widgets")
	tokens := &renewingAppLeaseTokens{}
	var loc runtime.Locator
	var revoked bool
	apps := appauth.RoleApps{
		Plan: func(ctx context.Context, _ string, role claim.Role) (appauth.Planned, error) {
			if role != outsideRole {
				return appauth.Planned{}, nil
			}
			if selected, _ := ctx.Value(selectedRepositoryRole{}).(bool); selected {
				return appauth.Planned{Defines: true, Type: plan.TypeReview}, nil
			}
			return appauth.Planned{Defines: true, Type: plan.TypeImplementation}, nil
		},
		OutsideTask: func(_ context.Context, got runtime.Locator) (*appauth.OutsideTaskLease, error) {
			if got.Claim != loc.Claim || got.Incarnation != loc.Incarnation || !got.OutsideTask {
				return nil, fmt.Errorf("the original process was %s/%s", loc.Claim, loc.Incarnation)
			}
			if revoked {
				return nil, errors.New("the original task grant was revoked")
			}
			return &appauth.OutsideTaskLease{
				Repository: repo, Role: outsideRole, Planned: appauth.Planned{Defines: true, Type: plan.TypeReview},
			}, nil
		},
	}
	log := slog.New(slog.DiscardHandler)
	f := newFakeServerRuntimeWith(t, nil, log, func(opts *Options) {
		opts.GitHubBundles = appauth.GitHubBundles(tokens, servesOneOf(repo), ghrepo.Renames{}, nil, nil, apps, log)
	})
	spec := f.spec(t, outsideRole)
	spec.TaskScope, spec.PlanRole = true, true
	spec.RoleType = string(plan.TypeReview)
	ctx := t.Context()
	var err error
	loc, err = f.Spawn(context.WithValue(ctx, selectedRepositoryRole{}, true), spec)
	if err != nil {
		t.Fatal(err)
	}
	root := ghconfig.Dir(runtime.GHConfigDir(f.stateDir, spec.Claim), "acme")
	check := func(want string) {
		t.Helper()
		if got := readHostsToken(t, root); got != want {
			t.Fatalf("the original task's credential = %q, want %q", got, want)
		}
	}
	check("review-write-acme-0")
	tokens.round = 1
	f.refreshGitHubCredentials(ctx)
	check("review-write-acme-1")

	restarted := &Runtime{
		stateDir: f.stateDir, newGitHubBundles: f.newGitHubBundles, tracked: map[string]*trackedProcess{},
		claimRole: func(context.Context, claim.Token) (claim.Role, error) { return outsideRole, nil },
		claimRepository: func(context.Context, claim.Token) (ghrepo.Repository, error) {
			return ghrepo.MustParse("sjawhar/team"), nil
		},
		log: log, writeBundle: ghconfig.WriteBundle,
	}
	restarted.adoptExactly([]runtime.Locator{loc})
	tokens.round = 2
	restarted.refreshGitHubCredentials(ctx)
	check("review-write-acme-2")
	tokens.duringMint = func() {
		revoked = true
		tokens.duringMint = nil
	}
	tokens.round = 3
	restarted.refreshGitHubCredentials(ctx)
	check("review-write-acme-2")
	if !revoked {
		t.Fatal("the refresh did not reach the original App's mint")
	}
	tokens.round = 4
	restarted.refreshGitHubCredentials(ctx)
	check("review-write-acme-2")
}

func TestTheRefresherPassesOverAPaneWhoseRoleNamesNoApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const checker, critic claim.Role = "checker", "critic"
	var logs strings.Builder
	repo := ghrepo.MustParse("sjawhar/widgets")
	planned := func(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if issue == "LEGION-52" && role == critic {
			return appauth.Planned{Defines: true, Type: plan.TypeReview}, nil
		}
		return appauth.Planned{}, nil
	}
	r := &Runtime{
		stateDir: t.TempDir(),
		newGitHubBundles: appauth.GitHubBundles(appLeaseTokens{}, servesOneOf(repo), ghrepo.Renames{}, nil, nil,
			appauth.RoleApps{Plan: planned}, slog.Default()),

		controllerCredential: staticControllerCredential,
		claimRepository:      func(context.Context, claim.Token) (ghrepo.Repository, error) { return repo, nil },
		claimRole:            func(context.Context, claim.Token) (claim.Role, error) { return checker, nil },
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	token := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken("omp", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	launched, adopted, refreshed := token("LEGION-50", checker), token("LEGION-51", checker), token("LEGION-52", critic)
	for i, pane := range []struct {
		token claim.Token
		issue string
		role  claim.Role
	}{{launched, "LEGION-50", checker}, {adopted, "", ""}, {refreshed, "LEGION-52", critic}} {
		var at ghrepo.Repository
		if pane.issue != "" {
			at = repo
		}
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: pane.token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, pane.issue, at, "sjawhar", pane.role)
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	written := ghconfig.Bundle{Default: "sjawhar", Dirs: map[string]ghconfig.Rendered{
		"sjawhar": ghconfig.Render("ghs_checker_launch_lease", string(appauth.Implement), staticCredentialExpiry),
	}}
	if _, err := ghconfig.WriteBundle(root(launched), written, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}

	r.refreshGitHubCredentials(ctx)

	if failed := logLines(logs.String(), "refresh failed"); len(failed) != 0 {
		t.Errorf("the refresher logged %q, want no failure for a pane whose role names no App", failed)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(launched), "sjawhar")); got != "ghs_checker_launch_lease" {
		t.Errorf("the checker's pane's sjawhar hosts.yml holds %q, want the lease its launch wrote", got)
	}
	if _, err := os.Stat(root(adopted)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refresher made a gh directory for the adopted checker's pane (%v), want none", err)
	}
	if got, want := readHostsToken(t, ghconfig.Dir(root(refreshed), "sjawhar")), "review-write-sjawhar"; got != want {
		t.Errorf("the critic's pane's sjawhar hosts.yml holds %q, want the review App's refreshed %q", got, want)
	}
}

func TestARefreshKeepsTokenCommandLeasesOfTheSameAppApartByRole(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			fmt.Fprint(w, `{"data":{"viewer":{"login":"review-app[bot]"}}}`)
		case r.URL.Path == "/apps/review-app":
			fmt.Fprint(w, `{"id":12345,"slug":"review-app"}`)
		case r.URL.Path == "/users/review-app[bot]":
			fmt.Fprint(w, `{"id":100000001}`)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	expiry := staticCredentialExpiry.Format(time.RFC3339)
	command := fmt.Sprintf(`printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_acme_%%s","expires_at":"%s"},"sjawhar":{"installation_id":2,"token":"ghs_sjawhar_%%s","expires_at":"%s"}}}' "$LEGION_GITHUB_ROLE" "$LEGION_GITHUB_ROLE"`, expiry, expiry)
	manager := appauth.New(config.GitHubApps{Review: config.GitHubApp{AppID: "12345", TokenCommand: command}}, appauth.Options{
		BaseURL: server.URL, HTTPClient: server.Client(),
		Now: func() time.Time { return staticCredentialExpiry.Add(-time.Hour) },
		Log: slog.New(slog.DiscardHandler),
	})
	defer manager.Close()

	widgets := ghrepo.MustParse("acme/widgets")
	tools := ghrepo.MustParse("sjawhar/tools")
	r := &Runtime{
		stateDir:             t.TempDir(),
		newGitHubBundles:     appauth.GitHubBundles(manager, servesOneOf(widgets, tools), ghrepo.Renames{}, nil, nil, appauth.RoleApps{}, slog.Default()),
		controllerCredential: staticControllerCredential,
		log:                  slog.New(slog.DiscardHandler),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	panes := []struct {
		issue string
		role  claim.Role
		repo  ghrepo.Repository
		token claim.Token
	}{
		{issue: "LEGION-43", role: claim.RoleTester, repo: widgets},
		{issue: "LEGION-43", role: claim.RoleReviewer, repo: widgets},
		{issue: "LEGION-44", role: claim.RoleTester, repo: tools},
	}
	for i := range panes {
		pane := &panes[i]
		token, err := claim.NewToken("omp", pane.issue, pane.role)
		if err != nil {
			t.Fatal(err)
		}
		pane.token = token
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, pane.issue, pane.repo, pane.repo.Owner(), pane.role)
	}
	for walk := range 2 {
		r.refreshGitHubCredentials(context.Background())
		for _, pane := range panes {
			root := runtime.GHConfigDir(r.stateDir, pane.token)
			for _, owner := range []string{"acme", "sjawhar"} {
				want := "ghs_" + owner + "_" + string(pane.role)
				if got := readHostsToken(t, ghconfig.Dir(root, owner)); got != want {
					t.Errorf("walk %d: %s's %s lease = %q, want %q", walk+1, pane.token, owner, got, want)
				}
			}
		}
	}
}
