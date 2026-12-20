package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// slotOwnerInstallations is each App's installations, which a test can move: what GitHub answers
// when a bundle asks which owners an App is installed on (appauth.OwnerInstallations).
type slotOwnerInstallations struct {
	mu     sync.Mutex
	owners map[appauth.AppRole][]string
}

func (i *slotOwnerInstallations) InstalledOwners(_ context.Context, app appauth.AppRole) ([]string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.owners[app]), nil
}

func (i *slotOwnerInstallations) install(app appauth.AppRole, owners ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.owners[app] = owners
}

// slotOwnerRig builds every slot's bundle, the controller's and the drift check's directory set
// over installs and the daemon's own two records, as the daemon builds them, for a project that
// serves sjawhar/legion-smoke alone. Every lease is minted.
func slotOwnerRig(installs *slotOwnerInstallations) rigOption {
	return withOptions(func(o *Options) {
		served := servesOneOf(func() []ghrepo.Repository {
			return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke")}
		})
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		apps := sourceOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, installs)
		o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, installed, left, o.RoleApps, o.Log)
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
		}
	})
}

// ghVolumeReasons is the reasons of reasons that name slot's gh volume.
func ghVolumeReasons(reasons runtime.DriftReasons, slot claim.Role) runtime.DriftReasons {
	name := roleVolume(claim.SlotVolumeGH, slot)
	return slices.DeleteFunc(slices.Clone(reasons), func(reason runtime.DriftReason) bool {
		return !strings.Contains(reason.Text, name+" ")
	})
}

// A slot's gh volume projects the bundle of the App the slot ran as when its pod was made, fixed
// for the pod's life. An implementer's agent re-roled onto a tester step in a kept pod runs as the
// review App, which reaches acme, while its slot was built with the implement App, which does not:
// its gh holds no acme token, and the owner is one the slot was never handed, so the drift breaks
// and an update round replaces the pod. The tester's own slot, built with the review App, lacks
// nothing.
func TestAReroledSlotLackingItsNewAppsOwnerOpensAnUpdateRound(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
	}}
	g := newRig(t, nil, slotOwnerRig(installs))
	root := g.spawn(rootSpec(t))
	name := root.Sandbox.Name
	if held := ghItems(t, g.pod(name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("the implementer slot projects %+v, want its implement App's sjawhar alone", held)
	}
	reroled := g.spawn(reroledSpec(t))
	if reroled.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("the re-roled launch started in pod %s, want the kept pod %s", reroled.Sandbox.PodUID, root.Sandbox.PodUID)
	}
	named := ghVolumeReasons(driftReasonsOf(t, g, g.r, reroled), claim.RoleImplementer)
	if len(named) != 1 || !strings.Contains(named[0].Text, "acme") {
		t.Fatalf("the re-roled implementer slot's gh drift = %+v, want one reason naming acme, which its review App reaches", named)
	}
	if !named.OpensRound() {
		t.Errorf("the re-roled implementer slot's gh drift = %+v, want a kind that opens an update round: its slot was never handed acme", named)
	}
	tester, err := g.r.IssuePodDrift(g.ctx, testTree, root.Sandbox.PodUID, []claim.Role{claim.RoleTester})
	if err != nil {
		t.Fatalf("IssuePodDrift of the tester slot: %v", err)
	}
	if named := ghVolumeReasons(tester, claim.RoleTester); len(named) != 0 {
		t.Errorf("the tester slot, built with the review App, has gh drift %+v, want none", named)
	}
}

// An owner the slot's own App is installed on after the pod was made is a new installation: the
// slot holds every repository it already works, so the drift drains and opens no round, as it
// always has, but it is reported for the slot whose App reaches the owner, though the pod's other
// App is not installed there. The implementer's slot, whose App gained nothing, lacks nothing.
func TestASlotLackingANewInstallationOfItsOwnAppDrains(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"sjawhar"},
	}}
	g := newRig(t, nil, slotOwnerRig(installs))
	loc := g.spawn(workerSpec(t))
	if held := ghItems(t, g.pod(loc.Sandbox.Name), claim.RoleTester); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("the tester slot projects %+v, want sjawhar alone", held)
	}
	if named := ghVolumeReasons(driftReasonsOf(t, g, g.r, loc), claim.RoleTester); len(named) != 0 {
		t.Fatalf("the new pod's tester slot has gh drift %+v, want none", named)
	}
	installs.install(appauth.Review, "acme", "sjawhar")
	g.r.refreshGitHubCredentials(g.ctx)
	named := ghVolumeReasons(driftReasonsOf(t, g, g.r, loc), claim.RoleTester)
	if len(named) != 1 || !strings.Contains(named[0].Text, "acme") {
		t.Fatalf("the tester slot's gh drift = %+v, want one reason naming acme, newly installed for its review App", named)
	}
	if kinds := named.Kinds(); !slices.Equal(kinds, []runtime.DriftKind{runtime.DriftGhOwner}) || named.OpensRound() {
		t.Errorf("the tester slot's gh drift kinds = %v (opens a round %t), want the draining owner kind alone", kinds, named.OpensRound())
	}
	implementer, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleImplementer})
	if err != nil {
		t.Fatalf("IssuePodDrift of the implementer slot: %v", err)
	}
	if named := ghVolumeReasons(implementer, claim.RoleImplementer); len(named) != 0 {
		t.Errorf("the implementer slot, whose App gained no owner, has gh drift %+v, want none", named)
	}
}

// reroledReachSpec is reroledSpec stating the GitHub reach the daemon names for it: the review
// App's owners, acme and sjawhar, since a tester's step runs as the review App.
func reroledReachSpec(t *testing.T) runtime.SpawnSpec {
	spec := reroledSpec(t)
	spec.Prompt.GitHubReach = &runtime.GitHubReach{Owners: []string{"acme", "sjawhar"}}
	return spec
}

// startedReach is the GitHub reach paragraph the last start of token's launcher carries in its
// system prompt, or "" where it carries none.
func startedReach(t *testing.T, g *rig, token claim.Token, role claim.Role) string {
	t.Helper()
	_, prompt := systemPromptOf(t, role, lastStart(t, g, token))
	for _, paragraph := range strings.Split(prompt, "\n\n") {
		if strings.HasPrefix(paragraph, "Your role's GitHub App is installed on") {
			return paragraph
		}
	}
	return ""
}

// A launch that keeps its issue's pod starts its role with the directories the slot's gh volume
// has projected since the pod was made, so its prompt names the owners of the role's App that the
// slot projects and no other: an implementer's agent re-roled onto a tester step, in a pod whose
// implementer slot was built with the implement App, which reaches sjawhar alone, is told sjawhar,
// not the review App's acme, for which it holds no token.
func TestAKeptPodsStartNamesOnlyTheOwnersItsSlotProjects(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
	}}
	g := newRig(t, nil, slotOwnerRig(installs))
	root := g.spawn(rootSpec(t))
	if held := ghItems(t, g.pod(root.Sandbox.Name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("the implementer slot projects %+v, want its implement App's sjawhar alone", held)
	}
	reroled := g.spawn(reroledReachSpec(t))
	if reroled.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("the re-roled launch started in pod %s, want the kept pod %s", reroled.Sandbox.PodUID, root.Sandbox.PodUID)
	}
	if got, want := startedReach(t, g, implementerToken, claim.RoleTester), runtime.RepositoriesSentence([]string{"sjawhar"}); got != want {
		t.Errorf("the re-roled tester in the kept pod is told %q, want %q: its slot projects sjawhar alone", got, want)
	}
}

// A launch that replaces its issue's pod, here as the replacement of an update round that is over
// (Options.RoundPodEnds), starts its role in a new pod whose slot projects the bundle this launch
// wrote for it, so its prompt names every owner the role's App reaches: the re-roled tester, whose
// old implementer slot projected sjawhar alone, is told acme and sjawhar in the new pod, whose slot
// holds both. Read against the pod it replaced, it would be told sjawhar alone, one owner short of
// what it holds.
func TestAReplacedPodsStartNamesEveryOwnerItsNewSlotHolds(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
	}}
	var asked []roundAsk
	g := newRig(t, nil, slotOwnerRig(installs), withRoundPodEnds(true, nil, &asked))
	root := g.spawn(rootSpec(t))
	if held := ghItems(t, g.pod(root.Sandbox.Name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("the implementer slot projects %+v, want its implement App's sjawhar alone", held)
	}
	reroled := g.spawn(reroledReachSpec(t))
	if reroled.Sandbox.PodUID == root.Sandbox.PodUID {
		t.Fatalf("the re-roled launch kept pod %s, whose round the daemon says is over", root.Sandbox.PodUID)
	}
	if held := ghItems(t, g.pod(reroled.Sandbox.Name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("acme", "sjawhar")) {
		t.Fatalf("the new pod's implementer slot projects %+v, want the review App's acme and sjawhar", held)
	}
	if got, want := startedReach(t, g, implementerToken, claim.RoleTester), runtime.RepositoriesSentence([]string{"acme", "sjawhar"}); got != want {
		t.Errorf("the re-roled tester in the new pod is told %q, want %q: its new slot holds both", got, want)
	}
}
