package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// refusedProjectRepos is the repositories the project serves in the tests below: the repository
// every test spec works, under the owner its roles write to, and one repository of a second
// owner, which a bundle holds that owner's own directory for.
func refusedProjectRepos() []ghrepo.Repository {
	return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke"), ghrepo.MustParse("acme/widgets")}
}

// refusingOwnerTokens answers every lease of owner with the refusal GitHub gives a request its
// installation cannot answer (422, appauth.ErrNarrowingRefused) while refuse holds, and an
// ordinary lease for every other owner and once refuse is cleared. app, when set, is the one App
// role that refuses, the other minting as readily as ever: two Apps' installations answer for
// themselves.
type refusingOwnerTokens struct {
	refuse *atomic.Bool
	owner  string
	app    appauth.AppRole
}

func (t refusingOwnerTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return t.lease(role, owner, "write")
}

func (t refusingOwnerTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return t.lease(role, owner, "read")
}

func (t refusingOwnerTokens) lease(role appauth.AppRole, owner, kind string) (appauth.Lease, error) {
	if t.refuse.Load() && strings.EqualFold(owner, t.owner) && (t.app == "" || t.app == role) {
		return appauth.Lease{}, fmt.Errorf("the %s App on %s: %w", role, owner, appauth.ErrNarrowingRefused)
	}
	return appauth.Lease{Token: "ghs_" + string(role) + "_" + strings.ToLower(owner) + "_" + kind, ExpiresAt: staticCredentialExpiry}, nil
}

// eachAppsTokens answers each App role's lease from that App's own tokens: the two Apps'
// installations answer for themselves, so one may refuse an owner the other reaches. It holds
// one entry per App role of appauth.Roles, a role it held none for minting nothing.
type eachAppsTokens map[appauth.AppRole]refusingOwnerTokens

func (e eachAppsTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return e[role].Token(ctx, role, owner)
}

func (e eachAppsTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return e[role].ReadToken(ctx, role, owner)
}

// withRefusedOwner gives the rig the daemon's three gh answers over tokens that refuse every
// lease of owner while refuse holds, whichever App asks (withProjectTokens).
func withRefusedOwner(owner string, refuse *atomic.Bool) rigOption {
	return withProjectTokens(refusingOwnerTokens{refuse: refuse, owner: owner})
}

// withProjectTokens gives the rig the daemon's own three gh answers (appauth.GitHubBundles,
// appauth.ControllerCredential and appauth.GitHubDirs) over refusedProjectRepos and tokens, the
// three sharing the two records their bundles write — the owners each App was read installed on
// and what the mints found GitHub refuses — as internal/daemon's sandboxRuntime builds them for
// a project, the bundles over the runtime's reader of a role's App (Options.RoleApps, whose
// Deployed is nil in a rig that sets none; an option that sets it goes first). Each App is
// installed on every owner the project serves a repository of, so what a bundle holds here is
// what the mints answer for.
func withProjectTokens(tokens appauth.Tokens) rigOption {
	return withProjectTokensOf(tokens, nil)
}

// withProjectTokensOf is withProjectTokens whose bundles read planned, what the plan in force of
// an issue says of a role (appauth.RoleApps.Plan, internal/daemon's planRoleOf; nil reads no
// plan), as the daemon's own bundles do.
func withProjectTokensOf(tokens appauth.Tokens, planned func(context.Context, string, claim.Role) (appauth.Planned, error)) rigOption {
	return withOptions(func(o *Options) {
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		apps := sourceOf(tokens, installedOnServed{repos: refusedProjectRepos})
		served := servesOneOf(refusedProjectRepos)
		o.RoleApps.Plan = planned
		o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, installed, left, o.RoleApps, o.Log)
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
		}
	})
}

// ghDriftReasons is why loc's pod has drifted that name role's gh volume: what an update round
// over that pod would be opened for (PodDrift, driftedInPod, movedGhDirs).
func ghDriftReasons(t *testing.T, g *rig, loc runtime.Locator, role claim.Role) []string {
	t.Helper()
	name := roleVolume(claim.SlotVolumeGH, role)
	var named []string
	for _, reason := range driftOf(t, g, g.r, loc) {
		if strings.Contains(reason, name) {
			named = append(named, reason)
		}
	}
	return named
}

// ghVolumeDrift is why loc's pod, of a kind no update round covers, has drifted that name
// role's gh volume: what its next launch replaces the pod for (movedInPod over driftedInPod,
// movedGhDirs). PodDrift answers nothing for the project controller's pod, so this is the
// reading that reaches it.
func ghVolumeDrift(g *rig, loc runtime.Locator, role claim.Role) []string {
	name := roleVolume(claim.SlotVolumeGH, role)
	var named []string
	for _, moved := range g.r.driftedInPod(g.pod(loc.Sandbox.Name), role) {
		if strings.Contains(moved.String(), name) {
			named = append(named, moved.String())
		}
	}
	return named
}

// An owner whose every repository GitHub refuses a lease for is left out of every bundle, so no
// pod projects a directory of that name — and the drift check must not ask for one. Were it
// asked for, the daemon would read the pod as drifted at every sweep, open an update round, task
// every worker in the pod with the steps of its update message (supervise.UpdateTask), replace the
// pod, and mint the pod that replaces it a bundle lacking that directory again: a pod replaced for
// ever over an owner no mint can produce (INFRA-513). The record the mints write and the
// directory set reads is what keeps the two answers one (appauth.LeftOut). Once GitHub answers for
// that owner again, a mint clears the record and the pod is replaced once, which is right.
func TestAnOwnerEveryLeaseIsRefusedForIsNoDriftForThePodWithoutIt(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	refuse.Store(true)
	g := newRig(t, nil, withRefusedOwner("acme", &refuse))
	loc := g.spawn(workerSpec(t))

	if held := ghItems(t, g.pod(loc.Sandbox.Name), claim.RoleTester); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("the tester's gh volume projects %+v, want sjawhar's two files alone: acme answered for no repository", held)
	}
	for _, evaluation := range []string{"first", "second"} {
		if named := ghDriftReasons(t, g, loc, claim.RoleTester); len(named) != 0 {
			t.Fatalf("the %s evaluation reads %q as drift, want none: no bundle built now holds acme either", evaluation, named)
		}
	}

	refuse.Store(false)
	g.r.refreshGitHubCredentials(g.ctx)
	if named := ghDriftReasons(t, g, loc, claim.RoleTester); len(named) != 1 {
		t.Errorf("PodDrift names %q once acme answers again, want exactly one reason naming its gh volume", named)
	}
}

// The roles of an issue pod run as two GitHub Apps, and each App's installations answer for
// themselves: one may refuse every lease of an owner the other mints. The pod then projects the
// directories every role's bundle holds and starts, since a projection item naming a key a
// role's Secret lacks would stop the pod from starting; a role whose bundle holds more keeps
// those keys in its own Secret, unprojected, and the issue's next pod projects them once every
// role's bundle holds them.
func TestAPodProjectsTheGhDirectoriesEveryRolesBundleHolds(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	refuse.Store(true)
	tokens := refusingOwnerTokens{refuse: &refuse, owner: "acme", app: appauth.Review}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.GitHubBundles(sourceOf(tokens, installedOnServed{repos: refusedProjectRepos}),
			servesOneOf(refusedProjectRepos), ghrepo.Renames{}, nil, nil, appauth.RoleApps{}, o.Log)
	}))

	loc := g.spawn(workerSpec(t))
	pod := g.pod(loc.Sandbox.Name)
	for _, role := range claim.Roles {
		if held := ghItems(t, pod, role); !slices.Equal(held, ghItemsFor("sjawhar")) {
			t.Errorf("%s's gh volume projects %+v, want sjawhar's two files alone: the review App reaches no acme repository", role, held)
		}
		secret := g.secret(roleSecretName(loc.Sandbox.Name, role))
		_, holdsAcme := secret.Data[GitHubHostsKey("acme")]
		if want := appOf(t, role) == appauth.Implement; holdsAcme != want {
			t.Errorf("%s's Secret holds acme's gh files %v, want %v: each role's Secret holds its own bundle", role, holdsAcme, want)
		}
	}
}

// A launch whose roles share no directory at all still fails: the pod's GH_CONFIG_DIR would name
// a directory no role's gh volume projects, and every role would start unable to reach GitHub.
func TestALaunchWhoseRolesShareNoGhDirectoryFails(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := staticCredential(ctx, issue, role, repo)
			if err != nil {
				return bundle, err
			}
			// Each App's installation reaches what the other's does not, so the two bundles
			// share nothing: the review App only acme's repositories, whose directory is then
			// that role's own default, and the implement App only the issue owner's.
			if legionApp(role) == appauth.Review {
				return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{"acme": bundle.Dirs["acme"]}}, nil
			}
			delete(bundle.Dirs, "acme")
			return bundle, nil
		})
	}))

	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	if err == nil || !strings.Contains(err.Error(), "do not hold the pod's default owner") {
		t.Fatalf("the launch = %v, want a failure naming the directories the roles share and the default they do not hold", err)
	}
}

// A launch whose pod build mints a gh bundle the App refuses for good stops there (gitHubBundles)
// and tells the project's controller once: the refusal is the stop's to tell, so the one launch
// is one telling. The bundles are the daemon's own over a real App token manager
// (refusedBundles), so what reaches the stop is the manager's own answer.
func TestAPodBuildStoppedByARefusedBundleMintTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	told := &toldRefusals{}
	g := newRig(t, nil, withOptions(func(o *Options) { o.GitHubBundles = refusedBundles(t, told) }))
	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	checkLaunchStoppedAndToldOnce(t, err, "write its launcher secrets: write the github credential for", told)
}

// The record of what a mint found GitHub refuses is read for the Apps a pod runs and no others
// (appauth.GitHubDirs over the pod's kind's roles, podAppRoles). The project controller's pod
// runs the review App alone: an owner that App reaches is one its pod must hold a directory
// for, however the implement App's installation answers, and a controller launched before that
// owner was served holds no token for it until its pod is replaced. An issue pod is the other
// case: it projects what both Apps' bundles hold, so an owner either App is refused is in no
// projection of it and its pod is no pod to replace. Were the record read for every App at
// once, the implement App's refusal would hide the controller's drift for as long as it stood —
// and in a project with no live issue pod nothing mints for that App to clear it (INFRA-513).
func TestAnOwnerOnlyTheOtherAppIsRefusedForIsDriftForTheControllersPod(t *testing.T) {
	t.Parallel()
	var implement, review atomic.Bool
	implement.Store(true)
	review.Store(true)
	g := newRig(t, nil, withProjectTokens(eachAppsTokens{
		appauth.Implement: {refuse: &implement, owner: "acme"},
		appauth.Review:    {refuse: &review, owner: "acme"},
	}))
	issue := g.spawn(workerSpec(t))
	controller := g.spawn(controllerSpec(t))
	for _, pod := range []struct {
		what string
		loc  runtime.Locator
		role claim.Role
	}{{"issue", issue, claim.RoleTester}, {"controller", controller, claim.RoleController}} {
		if held := ghItems(t, g.pod(pod.loc.Sandbox.Name), pod.role); !slices.Equal(held, ghItemsFor("sjawhar")) {
			t.Fatalf("the %s pod's gh volume projects %+v, want sjawhar's two files alone: neither App answered for acme", pod.what, held)
		}
	}

	// GitHub answers the review App for acme, the implement App's installation reaching none of
	// it still: a controller's bundle built now holds acme's directory, where no issue pod's
	// projection can.
	review.Store(false)
	g.r.refreshGitHubCredentials(g.ctx)

	named := ghVolumeDrift(g, controller, claim.RoleController)
	if len(named) != 1 || !strings.Contains(named[0], "acme") {
		t.Errorf("the controller's pod holds %q, want one reason naming acme: the review App, which is the controller's own, reaches it", named)
	}
	if named := ghDriftReasons(t, g, issue, claim.RoleTester); len(named) != 0 {
		t.Errorf("the issue pod reads %q as drift, want none: the implement App reaches no acme repository, so no pod of both Apps projects acme", named)
	}
}
