package sandbox

import (
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const managedUser = "mona-cat_octo"

var managedIssue = ghrepo.MustParse("Mona-Cat_Octo/widgets")

func servingManagedUser(o *Options) {
	smoke := func() []ghrepo.Repository { return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke")} }
	served := servesOneOf(smoke)
	installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
	apps := sourceOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, installedOnOwners{managedUser, "sjawhar"})
	o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, installed, left, o.RoleApps, o.Log)
	o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
		return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
	}
}

func managedIssueSpec(t *testing.T) runtime.SpawnSpec {
	spec := workerSpec(t)
	spec.Repository = managedIssue
	return spec
}

func TestAManagedUsersIssueLaunchesWithItsOwnersDirectory(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(servingManagedUser))
	loc := g.spawn(managedIssueSpec(t))

	if held := ghItems(t, g.pod(loc.Sandbox.Name), claim.RoleTester); !slices.Equal(held, ghItemsFor(managedUser, "sjawhar")) {
		t.Fatalf("the tester's gh volume projects %+v, want the two files of %s and of sjawhar", held, managedUser)
	}
	if dir := startEnv(lastStart(t, g, workerToken))["GH_CONFIG_DIR"]; dir != ghconfig.Dir(GHConfigDir, managedUser) {
		t.Errorf("the tester is started with GH_CONFIG_DIR=%q, want %q, the directory its issue's repository routes to", dir, ghconfig.Dir(GHConfigDir, managedUser))
	}
	secret := g.secret(roleSecretName(loc.Sandbox.Name, claim.RoleTester))
	if got := string(secret.Data[GitHubDefaultKey]); got != managedUser {
		t.Errorf("the tester's Secret records the default %q, want %s", got, managedUser)
	}
	want := "ghs_" + string(appOf(t, claim.RoleTester)) + "_" + managedUser + "_write"
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(managedUser)]); err != nil || token != want {
		t.Errorf("the tester's Secret holds %q (%v) for %s, want %q, that owner's own lease", token, err, managedUser, want)
	}
}

func TestAManagedUsersGhKeysReadBackAsItsDirectoryAndItsPodHasNotDrifted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(servingManagedUser))
	loc := g.spawn(managedIssueSpec(t))
	pod := g.pod(loc.Sandbox.Name)

	secret := g.secret(roleSecretName(loc.Sandbox.Name, claim.RoleTester))
	for _, key := range []string{GitHubHostsKey(managedUser), GitHubConfigKey(managedUser)} {
		if _, held := secret.Data[key]; !held {
			t.Errorf("the tester's Secret holds no %s", key)
		}
		if errs := validation.IsConfigMapKey(key); len(errs) > 0 {
			t.Errorf("%s is no key a Secret may hold: %v", key, errs)
		}
	}
	for _, item := range ghItems(t, pod, claim.RoleTester) {
		if !filepath.IsLocal(item.Path) {
			t.Errorf("the gh volume projects %s at %q, which is no path inside it", item.Key, item.Path)
		}
	}
	if dir, ok := GitHubHostsDir(GitHubHostsKey(managedUser)); !ok || dir != managedUser {
		t.Errorf("GitHubHostsDir(%q) = %q, %t; want %s", GitHubHostsKey(managedUser), dir, ok, managedUser)
	}
	if projected, _ := ghProjectionOf(pod, claim.RoleTester); !slices.Contains(projected.dirs, managedUser) {
		t.Errorf("the tester's projection reads as the directories %q, want %s among them", projected.dirs, managedUser)
	}
	apps, err := podAppRoles(podKindFor(claim.RoleTester).roles(g.r.issueRoles))
	if err != nil {
		t.Fatal(err)
	}
	if served := g.r.gitHubDirs(managedIssue, apps); !slices.Contains(served, managedUser) {
		t.Fatalf("the daemon serves %q, want %s among them: the drift check would compare nothing of that owner's", served, managedUser)
	}
	if named := ghDriftReasons(t, g, loc, claim.RoleTester); len(named) != 0 {
		t.Errorf("PodDrift names %q, want nothing: the pod holds every directory a pod created now would", named)
	}
}
