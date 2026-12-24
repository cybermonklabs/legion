package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func refusedProjectRepos() []ghrepo.Repository {
	return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke"), ghrepo.MustParse("acme/widgets")}
}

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

type eachAppsTokens map[appauth.AppRole]refusingOwnerTokens

func (e eachAppsTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return e[role].Token(ctx, role, owner)
}

func (e eachAppsTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return e[role].ReadToken(ctx, role, owner)
}

func withRefusedOwner(owner string, refuse *atomic.Bool) rigOption {
	return withProjectTokens(refusingOwnerTokens{refuse: refuse, owner: owner})
}

func withProjectTokens(tokens appauth.Tokens) rigOption {
	return withProjectTokensOf(tokens, nil)
}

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

func TestAnOwnerEveryLeaseIsRefusedForIsNoDriftForThePodWithoutIt(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	refuse.Store(true)
	g := newRig(t, nil, withRefusedOwner("acme", &refuse))
	loc := g.spawn(workerSpec(t))

	if held := ghItems(t, g.pod(loc.Sandbox.Name), claim.RoleTester); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("the tester's gh volume projects %+v, want sjawhar's two files alone: acme refused its permission set", held)
	}
	for _, evaluation := range []string{"first", "second"} {
		if named := ghDriftReasons(t, g, loc, claim.RoleTester); len(named) != 0 {
			t.Fatalf("the %s evaluation reads %q as drift, want none: no bundle built now holds acme either", evaluation, named)
		}
	}

	refuse.Store(false)
	g.r.refreshGitHubCredentials(g.ctx)
	if named := ghDriftReasons(t, g, loc, claim.RoleTester); len(named) != 1 || !strings.Contains(named[0], "acme") {
		t.Errorf("PodDrift names %q once acme answers again, want one reason naming the newly available owner", named)
	}
	if _, held := g.secret(roleSecretName(loc.Sandbox.Name, claim.RoleTester)).Data[GitHubHostsKey("acme")]; !held {
		t.Error("the refreshed tester Secret has no acme credential")
	}
}

// A launch whose issue's own owner GitHub refuses every lease of fails as that refusal, which the
// supervisor holds rather than charges (appauth.LaunchFailure, runtime.CredentialRefused): its
// roles would start with no token for the repository they work. A provisioning token under
// GitHub's trouble fails the launch as a wait (runtime.CredentialWaits), whichever of the launch's
// mints meets it, and one that failed for a reason appauth does not read is neither, and is charged.
func TestALaunchWhoseMintGitHubRefusesOrTroublesFailsAsAHoldOrAWait(t *testing.T) {
	t.Parallel()
	refuse := &atomic.Bool{}
	refuse.Store(true)
	for name, tc := range map[string]struct {
		option         rigOption
		refused, waits bool
	}{
		"every lease of the issue's owner refused": {option: withRefusedOwner("sjawhar", refuse), refused: true},
		"a provisioning token under GitHub's trouble": {option: withOptions(func(o *Options) {
			o.Tokens = failingTokens{err: &appauth.TransientError{Err: errors.New("GitHub App token exchange failed (502)")}}
		}), waits: true},
		"a provisioning token that failed otherwise": {option: withOptions(func(o *Options) {
			o.Tokens = failingTokens{err: errors.New("no installation token")}
		})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, tc.option)
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			err := failedLaunch(t, g, spec)
			if err == nil {
				t.Fatal("the launch started, want its mint to fail it")
			}
			if got := errors.As(err, new(*runtime.CredentialRefused)); got != tc.refused {
				t.Errorf("Spawn = %v, refused %v, want refused %v", err, got, tc.refused)
			}
			if got := errors.As(err, new(*runtime.CredentialWaits)); got != tc.waits {
				t.Errorf("Spawn = %v, waits %v, want waits %v", err, got, tc.waits)
			}
		})
	}
}

type failingTokens struct{ err error }

func (f failingTokens) Token(context.Context, ghrepo.Repository) (string, error) { return "", f.err }

func TestEachRoleProjectsTheGhDirectoriesOfItsOwnBundle(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	refuse.Store(true)
	tokens := refusingOwnerTokens{refuse: &refuse, owner: "acme", app: appauth.Review}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.GitHubBundles(sourceOf(tokens, installedOnServed{repos: refusedProjectRepos}),
			servesOneOf(refusedProjectRepos), ghrepo.Renames{}, nil, nil, appauth.RoleApps{},
			o.Log)
	}))

	loc := g.spawn(workerSpec(t))
	pod := g.pod(loc.Sandbox.Name)
	for _, role := range claim.Roles {
		want := ghItemsFor("sjawhar")
		if appOf(t, role) == appauth.Implement {
			want = ghItemsFor("acme", "sjawhar")
		}
		if held := ghItems(t, pod, role); !slices.Equal(held, want) {
			t.Errorf("%s's gh volume projects %+v, want %+v: each role projects its own bundle's directories", role, held, want)
		}
		secret := g.secret(roleSecretName(loc.Sandbox.Name, role))
		_, holdsAcme := secret.Data[GitHubHostsKey("acme")]
		if want := appOf(t, role) == appauth.Implement; holdsAcme != want {
			t.Errorf("%s's Secret holds acme's gh files %v, want %v: each role's Secret holds its own bundle", role, holdsAcme, want)
		}
	}
}

func TestEveryRoleProjectsEveryInstalledOwnersCredential(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		served := servesOneOf(func() []ghrepo.Repository {
			return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke")}
		})
		apps := sourceOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, installedOnOwners{"acme", "sjawhar"})
		o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, nil, nil, o.RoleApps, o.Log)
	}))
	loc := g.spawn(rootSpec(t))
	pod := g.pod(loc.Sandbox.Name)
	for _, role := range claim.Roles {
		if held := ghItems(t, pod, role); !slices.Equal(held, ghItemsFor("acme", "sjawhar")) {
			t.Errorf("%s's gh volume projects %+v, want both installed owners", role, held)
		}
		secret := g.secret(roleSecretName(loc.Sandbox.Name, role))
		if got := string(secret.Data[GitHubDefaultKey]); got != "sjawhar" {
			t.Errorf("%s's default is %q, want sjawhar", role, got)
		}
		for _, owner := range []string{"acme", "sjawhar"} {
			want := "ghs_" + string(appOf(t, role)) + "_" + owner + "_write"
			if got, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || got != want {
				t.Errorf("%s's credential for %s = %q, %v; want %q", role, owner, got, err, want)
			}
		}
	}
}

func TestALaunchWhoseRolesNameDifferentDefaultsFails(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := staticCredential(ctx, issue, role, repo)
			if err != nil {
				return bundle, err
			}
			if legionApp(role) == appauth.Review {
				return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{"acme": bundle.Dirs["acme"]}}, nil
			}
			delete(bundle.Dirs, "acme")
			return bundle, nil
		})
	}))

	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	if err == nil || !strings.Contains(err.Error(), "is not the pod's") {
		t.Fatalf("the launch = %v, want a failure naming the role whose default is not the pod's", err)
	}
}

func TestAnOwnerOnlyOneAppCanMintDriftsItsSlots(t *testing.T) {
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

	review.Store(false)
	g.r.refreshGitHubCredentials(g.ctx)

	named := ghVolumeDrift(g, controller, claim.RoleController)
	if len(named) != 1 || !strings.Contains(named[0], "acme") {
		t.Errorf("the controller's pod holds %q, want one reason naming acme: the review App, which is the controller's own, reaches it", named)
	}
	tester := slotGhReasons(t, g, issue, claim.RoleTester)
	if len(tester) != 1 || tester[0].Kind != runtime.DriftGhOwner || !strings.Contains(tester[0].Text, "acme") {
		t.Errorf("the tester slot's drift = %v, want one draining reason for the review App's acme owner", tester)
	}
	implementer, err := g.r.IssuePodDrift(g.ctx, testTree, issue.Sandbox.PodUID, []claim.Role{claim.RoleImplementer})
	if err != nil {
		t.Fatal(err)
	}
	if named := ghVolumeReasons(implementer, claim.RoleImplementer); len(named) != 0 {
		t.Errorf("the implementer slot has drift %v for an owner its App cannot mint", named)
	}
}

func asymmetricOwnerRig(narrowedContract int, planned func(context.Context, string, claim.Role) (appauth.Planned, error)) rigOption {
	var refuse atomic.Bool
	refuse.Store(true)
	return withOptions(func(o *Options) {
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		tokens := refusingOwnerTokens{refuse: &refuse, owner: "acme", app: appauth.Implement}
		apps := sourceOf(tokens, installedOnOwners{"acme", "sjawhar"})
		served := servesOneOf(func() []ghrepo.Repository {
			return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke")}
		})
		o.Contracts.Floor = narrowedContract
		o.RoleApps.Plan = planned
		o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, installed, left, o.RoleApps, o.Log)
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
		}
	})
}

func gitHubContract(t *testing.T, slug string) int {
	t.Helper()
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == slug {
			return entry.Number
		}
	}
	t.Fatalf("the %s contract is not registered", slug)
	return 0
}

func narrowedGitHubContract(t *testing.T) int {
	t.Helper()
	return gitHubContract(t, "narrowed-github-credentials")
}

func slotGhReasons(t *testing.T, g *rig, loc runtime.Locator, slot claim.Role) runtime.DriftReasons {
	t.Helper()
	return ghReasonsOf(driftReasonsOf(t, g, g.r, loc), slot)
}

func TestANarrowedPodMissingItsReviewAppsOwnerOpensAnUpdateRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		made   string
		narrow bool
		round  bool
	}{
		{name: "narrowed projection lacks acme", made: "narrowed-github-credentials", narrow: true, round: true},
		{name: "already projects acme", made: "narrowed-github-credentials"},
		{name: "installation-wide pod lacks acme", made: "installation-wide-github-credentials", narrow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			narrow := tc.narrow
			g := newRig(t, nil, asymmetricOwnerRig(narrowedGitHubContract(t), planOfTheRigsIssue))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			podName := loc.Sandbox.Name
			holdContract(t, g, g.r, podName, strconv.Itoa(gitHubContract(t, tc.made)))
			if narrow {
				projectGhItems(t, g, g.r, podName, ghItemsFor("sjawhar"))
				editSecret(g, roleSecretName(podName, claim.RoleTester), func(secret *corev1.Secret) {
					delete(secret.Data, GitHubHostsKey("acme"))
					delete(secret.Data, GitHubConfigKey("acme"))
				})
			}
			want := ghItemsFor("acme", "sjawhar")
			if narrow {
				want = ghItemsFor("sjawhar")
			}
			if held := ghItems(t, g.pod(podName), claim.RoleTester); !slices.Equal(held, want) {
				t.Fatalf("the tester's projection = %+v, want %+v", held, want)
			}
			if held := ghItems(t, g.pod(podName), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("sjawhar")) {
				t.Fatalf("the implementer's projection = %+v, want sjawhar alone", held)
			}

			driftReasonsOf(t, g, g.r, loc)
			g.r.refreshGitHubCredentials(g.ctx)
			tester := g.secret(roleSecretName(podName, claim.RoleTester))
			if token, err := ghconfig.TokenFromHosts(tester.Data[GitHubHostsKey("acme")]); err != nil || token != "ghs_review_acme_write" {
				t.Fatalf("the tester's acme token = %q, %v; want the review App's installation token", token, err)
			}
			if _, held := g.secret(roleSecretName(podName, claim.RoleImplementer)).Data[GitHubHostsKey("acme")]; held {
				t.Fatal("the implementer's Secret holds acme even though its App cannot mint it")
			}
			implementer, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleImplementer})
			if err != nil {
				t.Fatalf("IssuePodDrift of the implementer: %v", err)
			}
			if named := ghReasonsOf(implementer, claim.RoleImplementer); len(named) != 0 {
				t.Errorf("the implementer's gh drift = %+v, want none for an owner its App cannot mint", named)
			}

			named := slotGhReasons(t, g, loc, claim.RoleTester)
			if tc.round {
				if len(named) != 1 || !strings.Contains(named[0].Text, "acme") {
					t.Errorf("the tester's gh drift = %+v, want one reason naming its missing acme directory", named)
				}
				if !named.OpensRound() {
					t.Errorf("the tester's gh drift = %+v, want a kind that opens an update round instead of draining", named)
				}
				return
			}
			if narrow {
				if named.OpensRound() {
					t.Errorf("the installation-wide pod's gh drift = %+v, want no update round: its missing owner is a new installation", named)
				}
				return
			}
			if len(named) != 0 {
				t.Errorf("the tester's gh drift = %+v, want none for the complete projection", named)
			}
			again, err := g.r.Spawn(g.ctx, nextGeneration(spec, 2))
			if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Errorf("the complete pod's next launch = %+v, %v; want the same pod %s", again.Sandbox, err, loc.Sandbox.PodUID)
			}
		})
	}
}

// The pod-update walk's drift read of a narrowed pod (runtime.WithStoredReads) waits on no read of
// a slot's Secret. The walk's first read answers runtime.ErrReadPending at once, and a second
// walk's read, made while the tester's Secret read hangs, answers it too. The Secret read's answer
// calls the walk back (landed), and the walk's read after that answers the tester's missing owner
// as the synchronous read does. A Secret read that fails is an answer too: the walk's read then
// answers that failure, not pending again.
//
// The negative controls: slotOwnerDrift reading the Secret whatever the reading (the flag ignored)
// fails the hanging row on the walk's first read, which does not return; and a failed read whose
// answer is not held fails the failing row, whose walk reads stay pending.
func TestTheWalksDriftReadOfANarrowedPodWaitsOnNoSecretRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hang bool
	}{
		{name: "a read that hangs", hang: true},
		{name: "a read that fails"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, asymmetricOwnerRig(narrowedGitHubContract(t), planOfTheRigsIssue))
			loc := g.spawn(workerSpec(t))
			podName := loc.Sandbox.Name
			tester := roleSecretName(podName, claim.RoleTester)
			holdContract(t, g, g.r, podName, strconv.Itoa(narrowedGitHubContract(t)))
			projectGhItems(t, g, g.r, podName, ghItemsFor("sjawhar"))
			want := slotGhReasons(t, g, loc, claim.RoleTester)
			if len(want) != 1 || !strings.Contains(want[0].Text, "acme") {
				t.Fatalf("setup: the synchronous read of the tester's gh drift = %+v, want one reason naming its missing acme directory", want)
			}

			var reads atomic.Int32
			release := make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			t.Cleanup(free)
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() != tester {
					return false, nil, nil
				}
				reads.Add(1)
				if !tc.hang {
					return true, nil, apierrors.NewInternalError(errors.New("etcdserver: request timed out"))
				}
				<-release
				return false, nil, nil
			})
			landed := make(chan struct{}, 8)
			reading := runtime.WithStoredReads(g.ctx, func() { landed <- struct{}{} })
			walkRead := func() (runtime.DriftReasons, error) {
				return awaitDrift(t, func() (runtime.DriftReasons, error) {
					return g.r.PodDrift(reading, runtime.Known{Claim: loc.Claim, Locator: &loc})
				})
			}

			if _, err := walkRead(); !errors.Is(err, runtime.ErrReadPending) {
				t.Fatalf("the walk's first drift read answered %v, want runtime.ErrReadPending while the tester's Secret has not been read", err)
			}
			if tc.hang {
				testwait.Eventually(t, "the tester's Secret read to start off the walk's path", func() bool { return reads.Load() == 1 })
				if _, err := walkRead(); !errors.Is(err, runtime.ErrReadPending) {
					t.Fatalf("the walk's second drift read answered %v while the tester's Secret read hangs, want runtime.ErrReadPending", err)
				}
				free()
			}
			testwait.Receive(t, "the tester's Secret read to call the walk back once it lands", landed)
			got, err := walkRead()
			if !tc.hang {
				if err == nil || errors.Is(err, runtime.ErrReadPending) || !strings.Contains(err.Error(), "read the tester slot's Secret") {
					t.Fatalf("the walk's drift read after the tester's Secret read failed answered %v, want that failure", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the walk's drift read after the tester's Secret read landed: %v", err)
			}
			named := ghReasonsOf(got, claim.RoleTester)
			if !slices.Equal(named, want) {
				t.Fatalf("the walk's drift read of the tester's slot = %+v, want the synchronous read's %+v", named, want)
			}
		})
	}
}

func TestANarrowedNumberedSlotUsesItsCurrentRolesAppForOwnerDrift(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		storedRole claim.Role
		launched   claim.Role
		launchGen  uint64
		wantReview bool
	}{
		{"stored tester beats older implementer launch", claim.RoleTester, claim.RoleImplementer, 2, true},
		{"stored planned tester beats older implementer launch", "prober", claim.RoleImplementer, 2, true},
		{"newer tester launch beats stored implementer", claim.RoleImplementer, claim.RoleTester, 4, true},
		{"stored implementer beats older tester launch", claim.RoleImplementer, claim.RoleTester, 2, false},
		{"newer implementer launch beats stored tester", claim.RoleTester, claim.RoleImplementer, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract := narrowedGitHubContract(t)
			g := newRig(t, nil,
				withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}),
				asymmetricOwnerRig(contract, planOfTheRigsIssue))
			loc := g.spawn(workerSpec(t))
			podName := loc.Sandbox.Name
			holdContract(t, g, g.r, podName, strconv.Itoa(contract))
			projectGhItems(t, g, g.r, podName, ghItemsFor("sjawhar"))
			const slot claim.Role = "implementer-2"
			if held := ghItems(t, g.pod(podName), slot); !slices.Equal(held, ghItemsFor("sjawhar")) {
				t.Fatalf("the numbered slot's projection = %+v, want the old projection with sjawhar alone", held)
			}
			g.store.mu.Lock()
			g.store.claims = append(g.store.claims, supervise.Claim{
				Token: secondImplementer, Project: testProject, Tree: testTree, Issue: testTree,
				Role: tc.storedRole, State: supervise.StateWorking, Generation: 3,
			})
			g.store.mu.Unlock()
			editSecret(g, roleSecretName(podName, slot), func(secret *corev1.Secret) {
				secret.Annotations[launchedRoleAnnotation] = launchedRecord(tc.launchGen, tc.launched)
			})
			driftReasonsOf(t, g, g.r, loc)
			g.r.refreshGitHubCredentials(g.ctx)
			secret := g.secret(roleSecretName(podName, slot))
			acme, held := secret.Data[GitHubHostsKey("acme")]
			if held != tc.wantReview {
				t.Fatalf("the numbered slot's Secret holds acme = %t, want %t for its current role", held, tc.wantReview)
			}
			if held {
				if token, err := ghconfig.TokenFromHosts(acme); err != nil || token != "ghs_review_acme_write" {
					t.Fatalf("the numbered slot's acme token = %q, %v; want the review App's token", token, err)
				}
			}

			slotLoc := sandboxLocator(secondImplementer, loc.Sandbox.PodUID)
			slotLoc.Sandbox.Generation = max(uint64(3), tc.launchGen)
			slotLoc.Incarnation = runtime.SandboxIncarnation(slotLoc.Sandbox.PodUID, slotLoc.Sandbox.Generation)
			named := slotGhReasons(t, g, slotLoc, slot)
			if !tc.wantReview {
				if len(named) != 0 {
					t.Errorf("the implement App's slot has gh drift %+v, want none for acme", named)
				}
				return
			}
			if len(named) != 1 || !strings.Contains(named[0].Text, "acme") {
				t.Errorf("the review App's numbered slot has gh drift %+v, want one reason naming acme", named)
			}
			if !named.OpensRound() {
				t.Errorf("the numbered slot's gh drift = %+v, want an update round rather than draining", named)
			}
		})
	}
}

func TestOwnerDriftReportsFailureToReadTheCurrentSlotsPlanRole(t *testing.T) {
	t.Parallel()
	var fail atomic.Bool
	planned := func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if issue == testTree && role == "prober" && fail.Load() {
			return appauth.Planned{}, errors.New("the issue's plan is unavailable")
		}
		return planOfTheRigsIssue(ctx, issue, role)
	}
	contract := narrowedGitHubContract(t)
	g := newRig(t, nil,
		withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}),
		asymmetricOwnerRig(contract, planned))
	loc := g.spawn(workerSpec(t))
	podName := loc.Sandbox.Name
	holdContract(t, g, g.r, podName, strconv.Itoa(contract))
	projectGhItems(t, g, g.r, podName, ghItemsFor("sjawhar"))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{
		Token: secondImplementer, Project: testProject, Tree: testTree, Issue: testTree,
		Role: "prober", State: supervise.StateWorking, Generation: 3,
	})
	g.store.mu.Unlock()
	editSecret(g, roleSecretName(podName, "implementer-2"), func(secret *corev1.Secret) {
		secret.Annotations[launchedRoleAnnotation] = launchedRecord(2, claim.RoleImplementer)
	})
	driftReasonsOf(t, g, g.r, loc)
	g.r.refreshGitHubCredentials(g.ctx)
	if _, held := g.secret(roleSecretName(podName, "implementer-2")).Data[GitHubHostsKey("acme")]; !held {
		t.Fatal("the plan-defined tester's App did not mint acme before the failed read")
	}
	slotLoc := sandboxLocator(secondImplementer, loc.Sandbox.PodUID)
	slotLoc.Sandbox.Generation = 3
	slotLoc.Incarnation = runtime.SandboxIncarnation(slotLoc.Sandbox.PodUID, slotLoc.Sandbox.Generation)
	fail.Store(true)
	reasons, err := g.r.PodDrift(g.ctx, runtime.Known{Claim: secondImplementer, Locator: &slotLoc})
	if err == nil || !strings.Contains(err.Error(), "the issue's plan is unavailable") {
		t.Errorf("PodDrift = %+v, %v; want the plan read's error, not a claim that the projection is complete", reasons, err)
	}
}

func walkDrift(t *testing.T, g *rig, reading context.Context, podUID string, roles ...claim.Role) (runtime.DriftReasons, error) {
	t.Helper()
	return awaitDrift(t, func() (runtime.DriftReasons, error) { return g.r.IssuePodDrift(reading, testTree, podUID, roles) })
}

func awaitDrift(t *testing.T, read func() (runtime.DriftReasons, error)) (runtime.DriftReasons, error) {
	t.Helper()
	type answer struct {
		reasons runtime.DriftReasons
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		reasons, err := read()
		done <- answer{reasons, err}
	}()
	got := testwait.Receive(t, "the walk's drift read to answer", done)
	return got.reasons, got.err
}

func ghReasonsOf(reasons runtime.DriftReasons, role claim.Role) runtime.DriftReasons {
	name := roleVolume(claim.SlotVolumeGH, role)
	return slices.DeleteFunc(slices.Clone(reasons), func(reason runtime.DriftReason) bool {
		return !strings.Contains(reason.Text, name)
	})
}

// After an outage of the Secret reads, one stored read of the walk starts the next read of every
// narrowed slot, not only of the first slot whose held answer failed: a walk that stopped at that
// slot would refresh one slot a walk, so a pod of n slots would stay unread for n walks after the
// API server recovered. Every slot's first answer, each a failure, has called the walk back before
// the API server recovers, so no first answer's callback stands in for a refresh. The read once it
// recovered answers the first slot's held failure with no partial drift and starts a read of each
// slot; a refresh of a held answer calls the walk back none, and the read after the refreshes end
// answers every slot's missing owner as the synchronous read does.
//
// The negative control: drift returning at the first slot's failure fails the refresh check, only
// the architect slot's Secret having been read again, and the read after it, which still answers
// the tester slot's held failure.
func TestTheWalkRefreshesEveryNarrowedSlotAfterASecretOutage(t *testing.T) {
	t.Parallel()
	contract := narrowedGitHubContract(t)
	g := newRig(t, nil, asymmetricOwnerRig(contract, planOfTheRigsIssue))
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	holdContract(t, g, g.r, name, strconv.Itoa(contract))
	projectGhItems(t, g, g.r, name, ghItemsFor("sjawhar"))
	roles := []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleReviewer}
	want, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, roles)
	if err != nil {
		t.Fatalf("setup: the synchronous drift read: %v", err)
	}
	for _, role := range roles {
		if named := ghReasonsOf(want, role); len(named) != 1 || named[0].Kind != runtime.DriftGhNarrowedOwner || !strings.Contains(named[0].Text, "acme") {
			t.Fatalf("setup: the synchronous read of the %s slot = %+v, want one narrowed-owner reason naming its missing acme directory", role, named)
		}
	}

	slots := map[string]claim.Role{}
	for _, role := range roles {
		slots[roleSecretName(name, role)] = role
	}
	var outage atomic.Bool
	outage.Store(true)
	var mu sync.Mutex
	recovered := map[claim.Role]int{}
	g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		role, slot := slots[a.(k8stesting.GetAction).GetName()]
		switch {
		case !slot:
			return false, nil, nil
		case outage.Load():
			return true, nil, apierrors.NewInternalError(errors.New("etcdserver: request timed out"))
		}
		mu.Lock()
		recovered[role]++
		mu.Unlock()
		return false, nil, nil
	})
	landed := make(chan struct{}, 8)
	reading := runtime.WithStoredReads(g.ctx, func() { landed <- struct{}{} })

	if reasons, err := walkDrift(t, g, reading, loc.Sandbox.PodUID, roles...); !errors.Is(err, runtime.ErrReadPending) || reasons != nil {
		t.Fatalf("the walk's first read during the outage = %+v, %v; want runtime.ErrReadPending and no partial drift", reasons, err)
	}
	for range roles {
		testwait.Receive(t, "each slot's failed first Secret read to call the walk back", landed)
	}

	outage.Store(false)
	reasons, err := walkDrift(t, g, reading, loc.Sandbox.PodUID, roles...)
	if err == nil || errors.Is(err, runtime.ErrReadPending) || reasons != nil ||
		!strings.Contains(err.Error(), "read the architect slot's Secret") || !strings.Contains(err.Error(), "etcdserver: request timed out") {
		t.Fatalf("the walk's read once the API server recovered = %+v, %v; want the architect slot's held failure, the first slot's, and no partial drift", reasons, err)
	}
	testwait.Eventually(t, "the Secret reads the read once the API server recovered started to end", func() bool {
		g.r.narrowed.mu.Lock()
		defer g.r.narrowed.mu.Unlock()
		return len(g.r.narrowed.reading) == 0
	})
	mu.Lock()
	for _, role := range roles {
		if recovered[role] != 1 {
			t.Errorf("the read once the API server recovered started %d reads of the %s slot's Secret, want 1 for each slot (%v)", recovered[role], role, recovered)
		}
	}
	mu.Unlock()

	got, err := walkDrift(t, g, reading, loc.Sandbox.PodUID, roles...)
	if err != nil {
		t.Fatalf("the walk's read after every slot's refresh ended = %+v, %v; want the drift those refreshes read", got, err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the walk's read after every slot's refresh ended = %+v, want the synchronous read's %+v", got, want)
	}
	select {
	case <-landed:
		t.Fatal("a refresh of a held answer called the walk back: only a slot's first answer asks for another walk")
	default:
	}
}

// A pod its Sandbox makes again, as Agent Sandbox does after an eviction or a node loss, is another
// pod under the same Sandbox uid, built from the template as it stands then: here a template whose
// tester projection holds sjawhar alone, where the pod before it held acme alone. Each lacks an
// owner, so each reads its slot's Secret. The walk's stored reads keep each pod's answers and reads
// apart. The new pod's first read is pending on its own Secret read, whether the old pod left an
// answer held or a read in flight, and once its answer lands it reads its own projection. An old
// read that ends after the new pod's answer leaves that answer as it was. The old pod's read is held
// on the client's rate limiter, outside the fake client's lock, so the new pod's read runs while it
// waits.
//
// The negative control: keying a slot's answers and reads by the Sandbox's uid fails the held row,
// whose new pod reads the old pod's answer at once, and the flight row, whose new pod starts no read
// of its own while the old pod's runs, so its own answer never calls the walk back.
func TestARecreatedNarrowedPodsStoredReadsBelongToItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		flight bool
	}{
		{name: "an old held answer"},
		{name: "an old flight", flight: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			limit := newBlockingLimiter(t)
			contract := narrowedGitHubContract(t)
			g := newRig(t, nil, withClientLimiter(limit), asymmetricOwnerRig(contract, planOfTheRigsIssue))
			loc := g.spawn(workerSpec(t))
			name := loc.Sandbox.Name
			holdContract(t, g, g.r, name, strconv.Itoa(contract))
			projectGhItems(t, g, g.r, name, ghItemsFor("acme"))
			old := g.pod(name)
			if held := ghItems(t, old, claim.RoleTester); !slices.Equal(held, ghItemsFor("acme")) {
				t.Fatalf("setup: the old pod's tester projection = %+v, want acme's directory alone", held)
			}
			oldLanded, newLanded := make(chan struct{}, 8), make(chan struct{}, 8)
			oldReading := runtime.WithStoredReads(g.ctx, func() { oldLanded <- struct{}{} })
			newReading := runtime.WithStoredReads(g.ctx, func() { newLanded <- struct{}{} })

			limit.blocked.Store(tc.flight)
			if reasons, err := walkDrift(t, g, oldReading, string(old.UID), claim.RoleTester); !errors.Is(err, runtime.ErrReadPending) || reasons != nil {
				t.Fatalf("the walk's first read of the old pod = %+v, %v; want runtime.ErrReadPending and no partial drift", reasons, err)
			}
			if tc.flight {
				testwait.Receive(t, "the old pod's Secret read to be held at the client's rate limiter", limit.waiting)
				limit.blocked.Store(false)
			} else {
				testwait.Receive(t, "the old pod's first answer to call the walk back", oldLanded)
			}

			projectGhItems(t, g, g.r, name, ghItemsFor("sjawhar"))
			recreated := g.recreatePod(name, string(old.UID))
			pod, sandbox := g.pod(name), g.sandbox(name)
			if pod == nil || sandbox == nil {
				t.Fatalf("setup: the tracker holds the pod %v and the Sandbox %v of %s after the recreation", pod, sandbox, name)
			}
			if string(pod.UID) != recreated || pod.UID == old.UID || !ownedBy(old, sandbox.UID) || !ownedBy(pod, sandbox.UID) {
				t.Fatalf("setup: the recreated pod %s, owned by %+v, want a pod of a uid other than %s, owned by the old pod's Sandbox %s", pod.UID, pod.OwnerReferences, old.UID, sandbox.UID)
			}
			if made := templateContract(sandbox.Spec.PodTemplate.Metadata.Annotations); !made.Present || made.Recorded != strconv.Itoa(contract) {
				t.Fatalf("setup: the Sandbox's template records the contract %+v, want the narrowed-github-credentials contract %d", made, contract)
			}
			if held := ghItems(t, pod, claim.RoleTester); !slices.Equal(held, ghItemsFor("sjawhar")) {
				t.Fatalf("setup: the recreated pod's tester projection = %+v, want sjawhar's directory alone", held)
			}

			if reasons, err := walkDrift(t, g, oldReading, string(old.UID), claim.RoleTester); !errors.Is(err, runtime.ErrPodGone) || reasons != nil {
				t.Fatalf("the walk's read of the old pod = %+v, %v; want runtime.ErrPodGone, whatever it left held or in flight", reasons, err)
			}
			if reasons, err := walkDrift(t, g, newReading, recreated, claim.RoleTester); !errors.Is(err, runtime.ErrReadPending) || reasons != nil {
				t.Fatalf("the walk's first read of the recreated pod = %+v, %v; want runtime.ErrReadPending until its own Secret read lands, not the old pod's answer", reasons, err)
			}
			testwait.Receive(t, "the recreated pod's own first answer to call the walk back", newLanded)
			readsItsOwn := func(when string) {
				t.Helper()
				reasons, err := walkDrift(t, g, newReading, recreated, claim.RoleTester)
				if err != nil {
					t.Fatalf("the walk's read of the recreated pod %s = %+v, %v; want its own answer", when, reasons, err)
				}
				if named := ghReasonsOf(reasons, claim.RoleTester); len(named) != 1 || named[0].Kind != runtime.DriftGhNarrowedOwner || !strings.Contains(named[0].Text, " sjawhar, now ") {
					t.Fatalf("the walk's read of the recreated pod's tester slot %s = %+v, want one narrowed-owner reason for the sjawhar projection it holds, not the old pod's answer", when, named)
				}
			}
			readsItsOwn("once its own answer landed")
			if !tc.flight {
				return
			}

			testwait.Eventually(t, "the recreated pod's refresh to end, the old pod's read alone in flight", func() bool {
				g.r.narrowed.mu.Lock()
				defer g.r.narrowed.mu.Unlock()
				return len(g.r.narrowed.reading) == 1
			})
			limit.release()
			testwait.Receive(t, "the old pod's read, released last, to call the walk back", oldLanded)
			readsItsOwn("after the old pod's read ended")
		})
	}
}
