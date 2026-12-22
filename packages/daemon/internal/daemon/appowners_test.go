package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// appOwnersSource is the GitHub App token source of plan.appOwners' test: each App installed on
// the owners installed names for it, and every lease of an owner refused names for it refused as
// GitHub refuses a narrowing (appauth.ErrNarrowingRefused). That is one of the four answers a
// bundle leaves an owner's directory out over, the one it says as "permissions refused"
// (appauth's leaveOutReason).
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

// bothApps is a source whose two Apps are installed on the same owners and refuse nothing.
func bothApps(owners ...string) appOwnersSource {
	return appOwnersSource{installed: map[appauth.AppRole][]string{appauth.Implement: owners, appauth.Review: owners}}
}

// roleOwners is what plan.appOwners answers three roles under one runtime: the implementer and
// the reviewer, which run as the two Apps and share an issue pod under Kubernetes, and the
// project controller, which runs as the review App in a pod or pane of its own.
type roleOwners struct{ implementer, reviewer, controller []string }

// A launch's addressing names the installed owners for which the role's container holds
// a directory. Each token reaches every repository held by its installation there, including
// repositories outside this project's work.
//
// An owner whose lease GitHub refuses is still in the installations the bundle read, and the
// bundle holds no directory for it. The alias directory a resolving rename puts in the bundle is
// the other way round, a directory for an account the App is not installed on. Neither is
// named. The runtimes differ in what is read: a tmux pane holds its own role's bundle, while
// under Kubernetes a role's owners are read for both Apps of its pod (sandbox.PodAppRoles), as
// the drift check reads the pod, so an owner the other App is not installed on, or one the other
// App's mint left out, is not named, whichever App the role runs as. The project controller's pod holds the
// review App alone and answers alike under both runtimes. The owners an App was read installed on
// come from the boot's proof of its key first (proveAppKeys, appauth.Installed.RecordProof) and
// then from its last bundle; until either has read every App the container's directories come
// from, there is no read to report and the answer is none.
func TestAppOwnersAreTheInstalledOwnersTheRolesContainerHoldsADirectoryFor(t *testing.T) {
	t.Parallel()
	moved := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		// served are the names both role Apps answered installed on (repositories.fill).
		served []string
		source appOwnersSource
		// proved is whether the boot's proof of each App's key recorded the owners source
		// answers for it, before any bundle is built.
		proved bool
		// built are the roles whose bundles are built for repo before the launches are asked.
		built []claim.Role
		repo  string
		tmux  roleOwners
		pod   roleOwners
	}{
		{
			name:   "every installed owner's lease is minted",
			served: []string{"acme/widgets"}, source: bothApps("acme", "globex"),
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "acme/widgets",
			tmux: roleOwners{[]string{"acme", "globex"}, []string{"acme", "globex"}, []string{"acme", "globex"}},
			pod:  roleOwners{[]string{"acme", "globex"}, []string{"acme", "globex"}, []string{"acme", "globex"}},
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
			// The issue pod holds no globex directory at all, so the reviewer, whose own App
			// mints globex, is not told it either; the controller's pod is the review App's own.
			pod: roleOwners{[]string{"acme"}, []string{"acme"}, []string{"acme", "globex"}},
		},
		{
			name:   "the pod's other App is not installed on an owner",
			served: []string{"acme/widgets"},
			source: appOwnersSource{installed: map[appauth.AppRole][]string{
				appauth.Implement: {"acme", "globex"}, appauth.Review: {"acme"},
			}},
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "acme/widgets",
			tmux: roleOwners{[]string{"acme", "globex"}, []string{"acme"}, []string{"acme"}},
			pod:  roleOwners{[]string{"acme"}, []string{"acme"}, []string{"acme"}},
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
			pod:  roleOwners{[]string{"acme"}, []string{"acme"}, []string{"acme"}},
		},
		{
			name:    "the alias directory of a resolving rename is no installed owner",
			renames: moved, served: []string{"cybermonklabs/legion"}, source: bothApps("cybermonklabs"),
			built: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, repo: "sjawhar/legion",
			tmux: roleOwners{[]string{"cybermonklabs"}, []string{"cybermonklabs"}, []string{"cybermonklabs"}},
			pod:  roleOwners{[]string{"cybermonklabs"}, []string{"cybermonklabs"}, []string{"cybermonklabs"}},
		},
		{
			// The review App's installations are read by no bundle and no proof yet, so no role
			// that runs as it, and no role of an issue pod, whose owners are read for both Apps,
			// has a read to report: the answer is none for each, never the owners of a repository.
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
			pod:  roleOwners{[]string{"acme", "globex"}, []string{"acme", "globex"}, []string{"acme", "globex"}},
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
			// Each bundle is built as a runtime builds it, over the plan's own two records, so
			// what a row reads is what a real mint recorded.
			credential := appauth.GitHubCredential(tc.source, p.repositories.servesRepository, p.repositories.renames, p.installed, p.left, appauth.RoleApps{}, quietLogger())
			for _, role := range tc.built {
				if _, err := credential(context.Background(), "", role, ghrepo.MustParse(tc.repo)); err != nil {
					t.Fatalf("build the %s's bundle for %s: %v", role, tc.repo, err)
				}
			}
			for runtimeName, want := range map[string]roleOwners{"tmux": tc.tmux, "kubernetes": tc.pod} {
				owners := p.appOwners(runtimeName)
				for role, want := range map[claim.Role][]string{
					claim.RoleImplementer: want.implementer, claim.RoleReviewer: want.reviewer, claim.RoleController: want.controller,
				} {
					app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
					if err != nil {
						t.Fatal(err)
					}
					if got := owners(app, role); !slices.Equal(got, want) {
						t.Errorf("under %s, appOwners(%s) = %q, want %q: the installed owners the %s's container holds a directory for",
							runtimeName, role, got, want, role)
					}
				}
			}
		})
	}
}

// A role the deployment defines is named the owners of the App its github_app setting names, read
// from the plan's one map of the deployment's roles (plan.deploymentApps): in a pane, which holds
// its role's own App's bundle, the checker, set to implement, is named the implement App's owners
// and the critic, set to review, the review App's. A role nothing defines holds no bundle, so its
// addressing names no owner.
func TestAppOwnersOfADeploymentRoleAreItsAppsOwners(t *testing.T) {
	t.Parallel()
	source := appOwnersSource{installed: map[appauth.AppRole][]string{appauth.Implement: {"acme", "globex"}, appauth.Review: {"acme"}}}
	p := plan{repositories: newRepositories("LEGION", ghrepo.Renames{}), installed: appauth.NewInstalled(), left: appauth.NewLeftOut(),
		deploymentApps: appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}}
	p.repositories.fill(ghrepo.MustParse("acme/widgets"))
	p.repositories.setLive(liveOf(t, "acme/widgets", "globex/gadgets"))
	for _, app := range appauth.Roles {
		p.installed.RecordProof(app, source.installed[app])
	}
	owners := p.appOwners("tmux")
	for role, want := range map[claim.Role][]string{"checker": {"acme", "globex"}, "critic": {"acme"}, "ghost": nil} {
		// The App each launch resolves its role to (resolveClaimRole); ghost resolves to none, the
		// empty App, which holds no bundle.
		app, err := appauth.AppRoleFor(role, p.deploymentApps, appauth.Planned{})
		if (err != nil) != (role == "ghost") {
			t.Fatalf("appauth.AppRoleFor(%s) = %q, %v; want an error for ghost alone", role, app, err)
		}
		if got := owners(app, role); !slices.Equal(got, want) {
			t.Errorf("appOwners(%s) = %q, want %q", role, got, want)
		}
	}
}

// A claim's issue and role choose the default directory and App, not a list of repositories.
// An architect, implementer and reviewer each receive every installed owner's directory even
// when no project records or pull requests have been read.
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

// countedOwners answers every App's installations with owners and counts each App's reads.
type countedOwners struct {
	owners []string
	reads  map[appauth.AppRole]int
}

func (c countedOwners) InstalledOwners(_ context.Context, role appauth.AppRole) ([]string, error) {
	c.reads[role]++
	return c.owners, nil
}

// Under github_apps.one_app_for_both_roles the boot's key proof reads the one App's installations
// once, as the implement App's, and records that read for both roles, so a launch of a role of
// either App names the owners that App is installed on from the first launch. With two Apps it
// reads each.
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
			owners := p.appOwners("tmux")
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
				if err != nil {
					t.Fatal(err)
				}
				if got := owners(app, role); !slices.Equal(got, source.owners) {
					t.Errorf("appOwners(%s) = %q, want %q, the owners the boot's proof read", role, got, source.owners)
				}
			}
		})
	}
}
