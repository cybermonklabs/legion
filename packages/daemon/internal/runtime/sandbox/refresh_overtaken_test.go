package sandbox

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A same-role launch finishes after the refresh read the slot but before it writes. Both
// operations use the same App, so the refresh's memo cannot tell the two leases apart.
func TestARefreshALaunchOvertakesLeavesTheSlotOnTheLaunchesToken(t *testing.T) {
	t.Parallel()
	root := rootSpec(t)
	next := root
	next.Generation++
	var g *rig
	interleave, launched := false, false
	lease := "initial"
	g = newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := namedAppBundle(lease)(ctx, role, repo)
			if interleave && role == root.Role {
				interleave = false
				lease = "launch"
				g.spawn(next)
				launched = true
			}
			return bundle, err
		})
	}))
	name := g.spawn(root).Sandbox.Name
	lease = "refresh"
	interleave = true
	g.r.refreshGitHubCredentials(g.ctx)
	if !launched {
		t.Fatal("the launch did not overtake the refresh's read")
	}
	const want = "ghs_review_launch"
	if start := lastStart(t, g, next.Claim); start.Generation != next.Generation || start.GitHubCredential == nil ||
		start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(want) {
		t.Fatalf("generation %d names %+v, want generation %d and the launch lease's digest", start.Generation, start.GitHubCredential, next.Generation)
	}
	if got := slotHostsToken(t, g, name, root.Role); got != want {
		t.Fatalf("the refresh replaced the launch token with %q, want %q", got, want)
	}
}

// The launch changes the implementer slot to the review App as it starts a tester step. A tick
// that read the old claim may have also read the slot's old Secret. Neither read lets the tick
// write the implement App's credential after the launch.
func TestARefreshALaunchOvertakesLeavesTheSlotOnTheLaunchesApp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		during   claim.Role
		noHolder bool
	}{
		{name: "the launch comes before the tick reads the stored claims"},
		{name: "the launch follows the tick's claim read but precedes its slot read", during: claim.RoleArchitect},
		{name: "the launch follows the tick's slot read but precedes its write", during: claim.RoleImplementer},
		{name: "the claim is stored and launched after the tick's claim read", during: claim.RoleArchitect, noHolder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := reroledSpec(t)
			var g *rig
			launch := func() {
				g.store.mu.Lock()
				for i := range g.store.claims {
					if g.store.claims[i].Token == spec.Claim {
						g.store.claims[i].Role = spec.Role
					}
				}
				if tc.noHolder {
					g.store.claims = append(g.store.claims, supervise.Claim{
						Token: spec.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: spec.Role, Generation: spec.Generation,
					})
				}
				g.store.mu.Unlock()
				g.spawn(spec)
			}
			during := claim.Role("")
			landed := false
			g = newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
					bundle, err := namedAppBundle("current")(ctx, role, repo)
					if role == during {
						during = ""
						launch()
						landed = true
					}
					return bundle, err
				})
			}))
			root := g.spawn(rootSpec(t))
			name := root.Sandbox.Name
			slot := roleSecretName(name, claim.RoleImplementer)
			editSecret(g, slot, func(s *corev1.Secret) {
				s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale_lease"))
			})
			if !tc.noHolder {
				g.store.mu.Lock()
				g.store.claims = append(g.store.claims, supervise.Claim{Token: spec.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleImplementer})
				g.store.mu.Unlock()
			}
			if tc.during == "" {
				launch()
			}
			during = tc.during
			g.r.refreshGitHubCredentials(g.ctx)
			if tc.during != "" && !landed {
				t.Fatal("the launch never overtook the refresh")
			}
			const want = "ghs_review_current"
			if start := lastStart(t, g, spec.Claim); start.Generation != spec.Generation || start.GitHubCredential == nil ||
				start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(want) {
				t.Fatalf("generation %d names %+v, want generation %d and the review lease's digest", start.Generation, start.GitHubCredential, spec.Generation)
			}
			if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != want {
				t.Fatalf("the refresh left the implementer slot on %q, want the launch's %q", got, want)
			}
		})
	}
}

// A tick uses the record only if it is at least as recent as the generation the tick read
// from the store. Test records written directly and records written by an actual launch.
func TestARefreshReadsTheLaunchRecordOnlyOfTheClaimsLatestGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		want       string
		spawn      bool
	}{
		{name: "tick read an older claim", generation: 1, want: "ghs_review_current"},
		{name: "record is of the current generation", generation: 2, want: "ghs_review_current"},
		{name: "claim is newer than the record", generation: 3, want: "ghs_implement_current"},
		{name: "a launch wrote the current generation's record", generation: 2, want: "ghs_review_current", spawn: true},
		{name: "a launch wrote an older generation's record", generation: 3, want: "ghs_implement_current", spawn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
			}))
			name := g.spawn(rootSpec(t)).Sandbox.Name
			if tc.spawn {
				spec := reroledSpec(t)
				spec.Generation = 2
				g.spawn(spec)
			}
			g.store.mu.Lock()
			g.store.claims = append(g.store.claims, supervise.Claim{
				Token: implementerToken, Issue: testTree, Role: claim.RoleImplementer, Generation: tc.generation,
			})
			g.store.mu.Unlock()
			editSecret(g, roleSecretName(name, claim.RoleImplementer), func(s *corev1.Secret) {
				if !tc.spawn {
					s.Annotations[launchedRoleAnnotation] = launchedRecord(2, claim.RoleTester)
				}
				s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
			})
			g.r.refreshGitHubCredentials(g.ctx)
			if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != tc.want {
				t.Errorf("with stored generation %d and launch record at 2 the slot holds %q, want %q", tc.generation, got, tc.want)
			}
		})
	}
}

func TestForgettingASandboxDuringASlotLaunchDropsTheFenceAtRelease(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(rootSpec(t))
	key := slotKey{sandbox: loc.Sandbox.Name, slot: claim.Agent(claim.RoleTester)}
	release, err := g.r.markSlotLaunch(g.ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	g.r.forgetLauncherCredentials(g.sandbox(key.sandbox))
	g.r.launchedMu.Lock()
	fence := g.r.slotFences[key]
	g.r.launchedMu.Unlock()
	if fence == nil {
		t.Fatal("forget dropped the fence before the launch released it")
	}
	release()
	g.r.launchedMu.Lock()
	_, kept := g.r.slotFences[key]
	g.r.launchedMu.Unlock()
	if kept {
		t.Fatal("the deleted Sandbox still has a slot fence after the launch released it")
	}
}

// deleteRoleSecrets forgets everything the runtime holds of a slot it deletes (forgetSlotHeld), the
// slot's launch fence among it. A launch into a kept pod leaves a fence behind once it ends, its
// version no longer zero (dropIdleSlotFence). A replacement deletes the Secret of each slot the old
// template named that the new pod's roles lack (relaunch), so a plan slot the plan no longer names
// loses its fence with the pod that drops it. Here a pod is built with a plan-agent slot, that slot
// is launched, the plan drops the agent, and the next launch replaces the pod and drops the slot.
// The control is dropping the forget from forgetSlotHeld, which leaves the fence behind.
func TestAReplacementThatDropsASlotForgetsItsLaunchFence(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	key := slotKey{sandbox: name, slot: claim.Agent("implementer-2")}
	release, err := g.r.markSlotLaunch(g.ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	release()
	g.r.launchedMu.Lock()
	_, launched := g.r.slotFences[key]
	g.r.launchedMu.Unlock()
	if !launched {
		t.Fatal("the launched slot kept no fence for the replacement to drop")
	}
	g.store.plan(testTree, map[claim.Agent]claim.Role{})
	if err := g.kube.CoreV1().Secrets(testNamespace).Delete(g.ctx, roleSecretName(name, claim.RoleImplementer), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	next := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the launch kept pod %s, want it replaced so the dropped slot's Secret is deleted", loc.Sandbox.PodUID)
	}
	g.r.launchedMu.Lock()
	_, kept := g.r.slotFences[key]
	g.r.launchedMu.Unlock()
	if kept {
		t.Fatal("the dropped slot still has a launch fence after the replacement deleted its Secret")
	}
}
