package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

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

func isSlotGitHubDrift(reason string, slot claim.Role) bool {
	return strings.HasPrefix(reason, "gh-"+string(slot)+" ") ||
		strings.HasPrefix(reason, "role-secrets/"+string(slot)+"/gh ")
}

func ghVolumeReasons(reasons runtime.DriftReasons, slot claim.Role) runtime.DriftReasons {
	return slices.DeleteFunc(slices.Clone(reasons), func(reason runtime.DriftReason) bool {
		return !isSlotGitHubDrift(reason.Text, slot)
	})
}

func TestAReroledSlotLackingItsNewAppsOwnerOpensAnUpdateRound(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
	}}
	g := newRig(t, nil, slotOwnerRig(installs))
	root := g.spawn(rootSpec(t))
	if held := ghItems(t, g.pod(root.Sandbox.Name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("sjawhar")) {
		t.Fatalf("implementer slot projects %v, want sjawhar alone", held)
	}
	loc := g.spawn(reroledSpec(t))
	if loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("re-roled launch replaced pod %s with %s", root.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
	named := ghVolumeReasons(driftReasonsOf(t, g, g.r, loc), claim.RoleImplementer)
	if len(named) != 1 || !strings.Contains(named[0].Text, "acme") || !named.OpensRound() {
		t.Errorf("re-roled implementer slot drift = %v, want one update-round reason naming acme", named)
	}
	tester, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleTester})
	if err != nil {
		t.Fatal(err)
	}
	if named := ghVolumeReasons(tester, claim.RoleTester); len(named) != 0 {
		t.Errorf("tester slot already projects acme but has owner drift %v", named)
	}
}

func TestASlotLackingANewInstallationOfItsOwnAppDrains(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"sjawhar"},
	}}
	g := newRig(t, nil, slotOwnerRig(installs))
	loc := g.spawn(workerSpec(t))
	if named := ghVolumeReasons(driftReasonsOf(t, g, g.r, loc), claim.RoleTester); len(named) != 0 {
		t.Fatalf("tester slot drift before its App gains acme = %v", named)
	}
	installs.install(appauth.Review, "acme", "sjawhar")
	g.r.refreshGitHubCredentials(g.ctx)
	named := ghVolumeReasons(driftReasonsOf(t, g, g.r, loc), claim.RoleTester)
	if len(named) != 1 || !strings.Contains(named[0].Text, "acme") || named[0].Kind != runtime.DriftGhOwner || named.OpensRound() {
		t.Errorf("tester slot drift after its App gains acme = %v, want one draining reason naming acme", named)
	}
	implementer, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleImplementer})
	if err != nil {
		t.Fatal(err)
	}
	if named := ghVolumeReasons(implementer, claim.RoleImplementer); len(named) != 0 {
		t.Errorf("implementer App gained no owners but its slot has owner drift %v", named)
	}
}

func TestIssueStartNamesTheOwnersOfThePodItStartsIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		replace bool
		owners  []string
	}{
		{"kept", false, []string{"sjawhar"}},
		{"replaced", true, []string{"acme", "sjawhar"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
				appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
			}}
			var asked []roundAsk
			g := newRig(t, nil, slotOwnerRig(installs), withRoundPodEnds(tc.replace, nil, &asked))
			root := g.spawn(rootSpec(t))
			if held := ghItems(t, g.pod(root.Sandbox.Name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor("sjawhar")) {
				t.Fatalf("original implementer slot projects %v, want sjawhar alone", held)
			}
			loc := g.spawn(reroledSpec(t))
			if replaced := loc.Sandbox.PodUID != root.Sandbox.PodUID; replaced != tc.replace {
				t.Fatalf("pod replaced = %t, want %t", replaced, tc.replace)
			}
			if held := ghItems(t, g.pod(loc.Sandbox.Name), claim.RoleImplementer); !slices.Equal(held, ghItemsFor(tc.owners...)) {
				t.Fatalf("starting slot projects %v, want owners %v", held, tc.owners)
			}
			if got := startedGitHubOwners(t, g, implementerToken, claim.RoleTester, "acme", "sjawhar"); !slices.Equal(got, tc.owners) {
				t.Errorf("start prompt owners = %q, want %q", got, tc.owners)
			}
		})
	}
}

func TestIssueStartDoesNotNameItsRenameAliasAsAnInstallationOwner(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(servingRenamed(servingSmoke)))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	if items := ghItems(t, g.pod(loc.Sandbox.Name), claim.RoleTester); !slices.ContainsFunc(items, func(item corev1.KeyToPath) bool {
		return item.Key == GitHubHostsKey(recordedSmoke.Owner())
	}) {
		t.Fatalf("the fixture did not mount a rename alias for %s: %v", recordedSmoke.Owner(), items)
	}
	for _, generation := range []uint64{1, 2} {
		if generation == 2 {
			loc = g.spawn(nextGeneration(spec, generation))
		}
		if got, want := startedGitHubOwners(t, g, loc.Claim, claim.RoleTester, servingSmoke.Owner(), recordedSmoke.Owner()), []string{servingSmoke.Owner()}; !slices.Equal(got, want) {
			t.Errorf("generation %d prompt owners = %q, want %q", generation, got, want)
		}
	}
}

func startedGitHubOwners(t *testing.T, g *rig, token claim.Token, role claim.Role, fixtureOwners ...string) []string {
	t.Helper()
	_, prompt := systemPromptOf(t, role, lastStart(t, g, token))
	paragraphs := strings.Split(prompt, "\n\n")
	if len(paragraphs) != 4 {
		t.Fatalf("the fixture launch prompt has %d paragraphs, want the role, addressing, slot credentials and deployment instructions", len(paragraphs))
	}
	var owners []string
	for _, word := range strings.FieldsFunc(paragraphs[2], func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
	}) {
		if slices.Contains(fixtureOwners, word) {
			owners = append(owners, word)
		}
	}
	return owners
}
