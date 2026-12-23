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
		pod     roleOwners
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
			pod:  roleOwners{[]string{"acme"}, []string{"acme"}, []string{"acme", "globex"}},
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
					app, err := appauth.AppRoleFor(role, appauth.Planned{})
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

func TestAppOwnersOfAPlanRoleAreItsAppsOwners(t *testing.T) {
	t.Parallel()
	source := appOwnersSource{installed: map[appauth.AppRole][]string{appauth.Implement: {"acme", "globex"}, appauth.Review: {"acme"}}}
	p := plan{repositories: newRepositories("LEGION", ghrepo.Renames{}), installed: appauth.NewInstalled(), left: appauth.NewLeftOut()}
	p.repositories.fill(ghrepo.MustParse("acme/widgets"))
	p.repositories.setLive(liveOf(t, "acme/widgets", "globex/gadgets"))
	for _, app := range appauth.Roles {
		p.installed.RecordProof(app, source.installed[app])
	}
	owners := p.appOwners("tmux")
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
		if got := owners(app, role); !slices.Equal(got, tc.want) {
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
			owners := p.appOwners("tmux")
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				app, err := appauth.AppRoleFor(role, appauth.Planned{})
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
