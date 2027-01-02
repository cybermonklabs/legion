package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type appOwnersSource struct {
	installed, refused map[appauth.AppRole][]string
}

func (s appOwnersSource) lease(role appauth.AppRole, owner string) (appauth.Lease, error) {
	if slices.Contains(s.refused[role], owner) {
		return appauth.Lease{}, fmt.Errorf("%w (owner %s)", appauth.ErrNarrowingRefused, owner)
	}
	return appauth.Lease{Token: "ghs_" + string(role) + "_" + owner, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (s appOwnersSource) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return s.lease(role, owner)
}

func (s appOwnersSource) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return s.lease(role, owner)
}

func (s appOwnersSource) InstalledOwners(_ context.Context, role appauth.AppRole) ([]string, error) {
	return s.installed[role], nil
}

func bothApps(owners ...string) appOwnersSource {
	return appOwnersSource{installed: map[appauth.AppRole][]string{appauth.Implement: owners, appauth.Review: owners}}
}

type roleOwners struct{ implementer, reviewer, controller []string }

func TestAppOwnersAreTheInstalledOwnersTheRolesContainerHoldsADirectoryFor(t *testing.T) {
	t.Parallel()
	moved := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		served  []string
		source  appOwnersSource
		proved  bool
		built   []claim.Role
		repo    string
		tmux    roleOwners
	}{
		{
			name:   "every installed owner's lease is minted",
			served: []string{"acme/widgets"}, source: bothApps("acme", "globex"),
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "acme/widgets",
			tmux: roleOwners{[]string{"acme", "globex"}, []string{"acme", "globex"}, []string{"acme", "globex"}},
		},
		{
			name:   "an installed owner whose lease the role's own App is refused is left out",
			served: []string{"acme/widgets"},
			source: appOwnersSource{
				installed: bothApps("acme", "globex").installed,
				refused:   map[appauth.AppRole][]string{appauth.Implement: {"globex"}},
			},
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "acme/widgets",
			tmux: roleOwners{[]string{"acme"}, []string{"acme", "globex"}, []string{"acme", "globex"}},
		},
		{
			name:   "the pod's other App is not installed on an owner",
			served: []string{"acme/widgets"},
			source: appOwnersSource{installed: map[appauth.AppRole][]string{
				appauth.Implement: {"acme", "globex"}, appauth.Review: {"acme"},
			}},
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "acme/widgets",
			tmux: roleOwners{[]string{"acme", "globex"}, []string{"acme"}, []string{"acme"}},
		},
		{
			name:   "the pod's other App's mint leaves an owner out",
			served: []string{"acme/widgets"},
			source: appOwnersSource{
				installed: bothApps("acme", "globex").installed,
				refused:   map[appauth.AppRole][]string{appauth.Review: {"globex"}},
			},
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "acme/widgets",
			tmux: roleOwners{[]string{"acme", "globex"}, []string{"acme"}, []string{"acme"}},
		},
		{
			name:    "the alias directory of a resolving rename is no installed owner",
			renames: moved, served: []string{"cybermonklabs/legion"}, source: bothApps("cybermonklabs"),
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "sjawhar/legion",
			tmux: roleOwners{[]string{"cybermonklabs"}, []string{"cybermonklabs"}, []string{"cybermonklabs"}},
		},
		{
			name:   "the pod's other App has not been read yet",
			served: []string{"acme/widgets"}, source: bothApps("acme", "globex"),
			built: []claim.Role{claim.RoleImplementer}, repo: "acme/widgets",
			tmux: roleOwners{implementer: []string{"acme", "globex"}},
		},
		{
			name:   "no installations of either App read yet",
			served: []string{"acme/widgets", "zeta/tools"}, source: bothApps("globex"),
		},
		{
			name:   "the boot's proof of each App's key read its installations",
			served: []string{"acme/widgets"}, source: bothApps("acme", "globex"), proved: true,
			tmux: roleOwners{[]string{"acme", "globex"}, []string{"acme", "globex"}, []string{"acme", "globex"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := plan{repositories: newRepositories("LEGION", tc.renames), installed: appauth.NewInstalled(), left: appauth.NewLeftOut()}
			for _, repo := range tc.served {
				p.repositories.fill(ghrepo.MustParse(repo))
			}
			p.repositories.setLive(liveOf(t, "acme/widgets", "globex/gadgets", "sjawhar/legion"))
			if tc.proved {
				for _, app := range appauth.Roles {
					p.installed.RecordProof(app, tc.source.installed[app])
				}
			}
			credential := appauth.GitHubCredential(tc.source, p.repositories.servesRepository, p.repositories.renames, p.installed, p.left, appauth.RoleApps{}, quietLogger())
			for _, role := range tc.built {
				if _, err := credential(context.Background(), "", role, ghrepo.MustParse(tc.repo)); err != nil {
					t.Fatalf("build the %s's bundle for %s: %v", role, tc.repo, err)
				}
			}
			for role, want := range map[claim.Role][]string{
				claim.RoleImplementer: tc.tmux.implementer, claim.RoleReviewer: tc.tmux.reviewer, claim.RoleController: tc.tmux.controller,
			} {
				app, err := appauth.AppRoleFor(role, appauth.Planned{})
				if err != nil {
					t.Fatal(err)
				}
				if got := p.appOwners(app); !slices.Equal(got, want) {
					t.Errorf("appOwners(%s) = %q, want %q", role, got, want)
				}
			}
		})
	}
}

func TestAppOwnersOfAPlanRoleAreItsAppsOwners(t *testing.T) {
	t.Parallel()
	source := appOwnersSource{installed: map[appauth.AppRole][]string{appauth.Implement: {"acme", "globex"}, appauth.Review: {"acme"}}}
	p := plan{repositories: newRepositories("LEGION", ghrepo.Renames{}), installed: appauth.NewInstalled(), left: appauth.NewLeftOut()}
	p.repositories.fill(ghrepo.MustParse("acme/widgets"))
	p.repositories.setLive(liveOf(t, "acme/widgets", "globex/gadgets"))
	for _, app := range appauth.Roles {
		p.installed.RecordProof(app, source.installed[app])
	}
	for role, tc := range map[claim.Role]struct {
		planned appauth.Planned
		want    []string
	}{
		"builder": {appauth.Planned{Defines: true, Type: "implementation"}, []string{"acme", "globex"}},
		"critic":  {appauth.Planned{Defines: true, Type: "review"}, []string{"acme"}},
		"ghost":   {},
	} {
		app, err := appauth.AppRoleFor(role, tc.planned)
		if (err != nil) != (role == "ghost") {
			t.Fatalf("appauth.AppRoleFor(%s) = %q, %v; want an error for ghost alone", role, app, err)
		}
		if got := p.appOwners(app); !slices.Equal(got, tc.want) {
			t.Errorf("appOwners(%s) = %q, want %q", role, got, tc.want)
		}
	}
}

func TestClaimBundlesIncludeAllInstalledOwnersWithoutReadingProjectRepositories(t *testing.T) {
	t.Parallel()
	installed := appauth.NewInstalled()
	credential := appauth.GitHubCredential(bothApps("acme", "globex"), func(ghrepo.Repository) bool { return true },
		ghrepo.Renames{}, installed, appauth.NewLeftOut(), appauth.RoleApps{}, quietLogger())
	for _, tc := range []struct {
		issue, repo, app, dflt string
		role                   claim.Role
	}{
		{"LEGION-1", "acme/widgets", "review", "acme", claim.RoleArchitect},
		{"LEGION-1", "acme/widgets", "implement", "acme", claim.RoleImplementer},
		{"LEGION-2", "globex/gadgets", "review", "globex", claim.RoleReviewer},
		{"LEGION-404", "acme/other", "review", "acme", claim.RoleArchitect},
	} {
		bundle, err := credential(context.Background(), tc.issue, tc.role, ghrepo.MustParse(tc.repo))
		if err != nil {
			t.Fatalf("%s on %s: %v", tc.role, tc.issue, err)
		}
		if bundle.Default != tc.dflt || !slices.Equal(bundle.DirNames(), []string{"acme", "globex"}) {
			t.Fatalf("%s on %s: default %q, directories %v; want %q and both installed owners",
				tc.role, tc.issue, bundle.Default, bundle.DirNames(), tc.dflt)
		}
		for _, owner := range []string{"acme", "globex"} {
			token, err := ghconfig.TokenFromHosts([]byte(bundle.Dirs[owner].Hosts))
			want := "ghs_" + tc.app + "_" + owner
			if err != nil || token != want {
				t.Errorf("%s on %s, %s token = %q, %v; want %q", tc.role, tc.issue, owner, token, err, want)
			}
		}
	}
}

type countedOwners struct {
	owners []string
	reads  map[appauth.AppRole]int
}

func (c countedOwners) InstalledOwners(_ context.Context, role appauth.AppRole) ([]string, error) {
	c.reads[role]++
	return c.owners, nil
}

func TestTheKeyProofReadsOneAppOnceAndRecordsItForBothRoles(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		oneApp bool
		reads  map[appauth.AppRole]int
	}{
		"two Apps":               {reads: map[appauth.AppRole]int{appauth.Implement: 1, appauth.Review: 1}},
		"one App for both roles": {oneApp: true, reads: map[appauth.AppRole]int{appauth.Implement: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			source := countedOwners{owners: []string{"acme"}, reads: map[appauth.AppRole]int{}}
			p := plan{repositories: newRepositories("LEGION", ghrepo.Renames{}), installed: appauth.NewInstalled(), left: appauth.NewLeftOut()}
			p.repositories.fill(ghrepo.MustParse("acme/widgets"))
			p.repositories.setLive(liveOf(t, "acme/widgets"))
			if err := proveAppKeys(context.Background(), source.InstalledOwners, p.installed, tc.oneApp, newStartWaits(productionAppCalls()), quietLogger()); err != nil {
				t.Fatalf("proveAppKeys: %v", err)
			}
			if !maps.Equal(source.reads, tc.reads) {
				t.Errorf("the key proof read the Apps' installations %v times, want %v", source.reads, tc.reads)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				app, err := appauth.AppRoleFor(role, appauth.Planned{})
				if err != nil {
					t.Fatal(err)
				}
				if got := p.appOwners(app); !slices.Equal(got, source.owners) {
					t.Errorf("appOwners(%s) = %q, want %q, the owners the boot's proof read", role, got, source.owners)
				}
			}
		})
	}
}

// A role of a type that a deployment defines, such as curation, keeps main's owner route where
// github_role_sessions is on, under an App key and under a token_command alike. The supervisor's lease for it,
// from deps.GitHubLeaseRole and from a task's type, is supervise.NoGitHubRoleStep, so its messages take no Cipher
// GitHub role step (supervise's TestARoleOfATypeThatNamesNoLeaseTakesNoGitHubRoleStep) and its worker keeps the
// owner route. That route's credential is main's: the App key mints the review App for it, and the token_command
// refuses it a token (appauth.ErrUnknownRoleType) with no run of the command and no request to GitHub.
func TestARoleOfADeploymentsTypeKeepsMainsOwnerRouteUnderEitherCredential(t *testing.T) {
	t.Parallel()
	const curator, builder claim.Role = "curator", "builder"
	types := map[claim.Role]stepplan.Type{curator: "curation", builder: stepplan.TypeImplementation}
	var reads atomic.Int32
	apps := appauth.RoleApps{Plan: func(_ context.Context, _ string, role claim.Role) (appauth.Planned, error) {
		reads.Add(1)
		return appauth.Planned{Defines: true, Type: types[role]}, nil
	}}
	runs := filepath.Join(t.TempDir(), "runs")
	var requests atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(github.Close)
	commanded := config.GitHubApp{AppID: "12345", TokenCommand: fmt.Sprintf(`echo run >>%q; printf '{"installations":{}}'`, runs)}
	tokens := appauth.New(config.GitHubApps{Implement: commanded, Review: commanded, OneAppForBothRoles: true},
		appauth.Options{BaseURL: github.URL, HTTPClient: github.Client(), Stderr: io.Discard})
	t.Cleanup(tokens.Close)
	// activity counts the runs of the token_command and the requests to GitHub.
	activity := func() int {
		data, err := os.ReadFile(runs)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "run\n") + int(requests.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	repo := ghrepo.MustParse("acme/widgets")
	served := func(ghrepo.Repository) bool { return true }
	attempt := dispatch.WorkflowAttempt{RoleType: "curation", Definition: dispatch.WorkflowTask{ID: "curate", Role: string(curator)}}
	for _, tc := range []struct {
		name    string
		source  appauth.Source
		command bool
	}{
		{name: "an App key", source: bothApps("acme")},
		{name: "a token_command", source: tokens, command: true},
	} {
		reads.Store(0)
		deps := supervise.Deps{GitHubLeaseRole: gitHubLeaseRoleOf(apps)}
		lease, err := deps.GitHubLeaseRole(ctx, "LEGION-1", curator)
		if lease != supervise.NoGitHubRoleStep || err != nil || reads.Load() != 1 {
			t.Errorf("%s: the supervisor's lease for the curator = %q, %v after %d reads of the role; want %q after one",
				tc.name, lease, err, reads.Load(), supervise.NoGitHubRoleStep)
		}
		lease, err = selectedTaskGitHubRole(ctx, deps, dispatch.WorkflowSnapshot{Issue: "LEGION-1"}, attempt, curator, "")
		if lease != supervise.NoGitHubRoleStep || err != nil || reads.Load() != 1 {
			t.Errorf("%s: the lease of a curation task = %q, %v after %d reads of the role; want %q and no further read",
				tc.name, lease, err, reads.Load(), supervise.NoGitHubRoleStep)
		}
		credential := appauth.GitHubCredential(tc.source, served, ghrepo.Renames{}, appauth.NewInstalled(), appauth.NewLeftOut(), apps, quietLogger())
		bundle, err := credential(ctx, "LEGION-1", curator, repo)
		if tc.command {
			if !errors.Is(err, appauth.ErrUnknownRoleType) || len(bundle.Dirs) != 0 || activity() != 0 {
				t.Errorf("%s: the curator's owner route = %v holding %q after %d runs and requests; want main's appauth.ErrUnknownRoleType, no directory and none",
					tc.name, err, bundle.DirNames(), activity())
			}
			continue
		}
		token, tokenErr := ghconfig.TokenFromHosts([]byte(bundle.Dirs["acme"].Hosts))
		if err != nil || bundle.Default != "acme" || tokenErr != nil || token != "ghs_review_acme" {
			t.Errorf("%s: the curator's owner route = %v, default %q, token %q (%v); want main's review App for acme",
				tc.name, err, bundle.Default, token, tokenErr)
		}
	}
	// The control: the same token_command runs, or the Manager asks GitHub, for a role whose type names a lease,
	// so a count of none above is no blind count.
	credential := appauth.GitHubCredential(tokens, served, ghrepo.Renames{}, appauth.NewInstalled(), appauth.NewLeftOut(), apps, quietLogger())
	if _, err := credential(ctx, "LEGION-1", builder, repo); activity() == 0 {
		t.Errorf("the builder's owner route under the token_command ran the command and asked GitHub no time (%v): the count cannot see a run", err)
	}
}
