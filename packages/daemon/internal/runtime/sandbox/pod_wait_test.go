package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var coderToken = claim.Token("legion-legion-legion-208-coder")

func planRig(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	return newRig(t, nil, append([]rigOption{withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue)}, options...)...)
}

func coderSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := testSpec(t, coderToken, "coder", testTree)
	spec.PlanRole = true
	return spec
}

var brokered = enrolledWith("https://secrets.internal.example")

const refusalBound = 15 * time.Second

func refusalContext(t *testing.T, g *rig) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(g.ctx, testwait.Bounded(t, refusalBound, time.Second))
	t.Cleanup(cancel)
	return ctx
}

func podBuiltBeforeCoder(t *testing.T, g *rig) runtime.Locator {
	t.Helper()
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	g.store.plan(testTree, map[claim.Agent]claim.Role{"coder": "coder"})
	g.readyCache(g.r, coderSpec(t).Repository)
	return loc
}

func TestALaunchOfARoleItsPodWasBuiltWithoutReplacesThePodOnceNoEarlierTurnHoldsIt(t *testing.T) {
	t.Parallel()
	for name, resumes := range map[string]bool{"a first start": false, "a resume": true} {
		t.Run(name, func(t *testing.T) {
			holder := &podHolder{}
			g := planRig(t, withOptions(brokered), withOptions(holder.hold))
			loc := podBuiltBeforeCoder(t, g)
			spec := coderSpec(t)
			if resumes {
				spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-coder-g2", resumeSession
			}
			holder.wantReplacedOnceFree(t, g, g.r, loc, spec, "it was built without coder")
			if uid, lack := g.r.PodLacks(testTree, "coder", "coder"); lack.Any() {
				t.Errorf("PodLacks(coder) of the new pod = %q, %+v; want it to lack nothing", uid, lack)
			}
			if uid, lack := g.r.PodLacks(testTree, claim.Agent(claim.RoleTester), claim.RoleTester); lack.Role {
				t.Errorf("PodLacks(tester).Role of the new pod = %q, true; want the pod to hold every role of the old one", uid)
			}
		})
	}
}

func TestALaunchOfASecondImplementerIntoAPodWithoutItsSlotReplacesThePod(t *testing.T) {
	t.Parallel()
	holder := &podHolder{}
	g := newRig(t, nil, withOptions(brokered), withOptions(holder.hold))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	holder.wantReplacedOnceFree(t, g, g.r, loc, testSpec(t, secondImplementer, claim.RoleImplementer, testTree),
		"implementer-2, the slot of the claim's agent")
	if uid, lack := g.r.PodLacks(testTree, "implementer-2", claim.RoleImplementer); lack.Any() {
		t.Errorf("PodLacks(implementer-2) of the new pod = %q, %+v; want it to lack nothing", uid, lack)
	}
}

func TestABuiltinRoleLaunchesIntoAPodBuiltBeforeAnAgentOfThePlan(t *testing.T) {
	t.Parallel()
	g := planRig(t)
	loc := podBuiltBeforeCoder(t, g)

	tester := g.spawn(workerSpec(t))
	if tester.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Errorf("the tester was launched into the pod %s, want the kept pod %s", tester.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
}

func TestAPodBuiltBeforeARoleDriftsOnItsRoles(t *testing.T) {
	t.Parallel()
	want := []string{"roles architect, planner, implementer, tester, reviewer, merger, without coder"}
	readFor := []claim.Role{claim.RoleImplementer, "coder"}
	g := planRig(t, withOptions(brokered))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"coder": "coder"})
	for _, pod := range []string{"a pod", "a pod written before the shape record"} {
		if pod != "a pod" {
			forgetPodShape(t, g, g.r, loc.Sandbox.Name)
		}
		if drifted := driftOf(t, g, g.r, loc); len(drifted) > 0 {
			t.Errorf("PodDrift of %s read for the implementer = %q, want no reason: every role it is read for keeps working in it", pod, drifted)
		}
		drifted, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, readFor)
		if err != nil {
			t.Fatalf("IssuePodDrift of %s: %v", pod, err)
		}
		if !slices.Equal(drifted.Texts(), want) || !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
			t.Errorf("IssuePodDrift of %s read for %v = %+v, want %q of the kind %q", pod, readFor, drifted, want, runtime.DriftRoles)
		}
	}

	built := planRig(t, withOptions(brokered), withPlanAgents(map[claim.Agent]claim.Role{"coder": "coder"}))
	withRole := built.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	drifted := driftOf(t, built, built.r, withRole)
	byIssue, err := built.r.IssuePodDrift(built.ctx, testTree, withRole.Sandbox.PodUID, readFor)
	if err != nil {
		t.Fatalf("IssuePodDrift of a pod built with every role: %v", err)
	}
	for _, reason := range append(drifted, byIssue.Texts()...) {
		if strings.HasPrefix(reason, "roles ") {
			t.Errorf("the drift of a pod built with every role names %q, want no roles reason", reason)
		}
	}
}

func TestAPodWhoseTemplateNoLauncherWroteNamesNoRoleAndLacksNone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeCoder(t, g)
	storesHold(t, g, loc)
	if uid, lack := g.r.PodLacks(testTree, "coder", "coder"); !lack.Role || uid != loc.Sandbox.PodUID {
		t.Fatalf("PodLacks(coder).Role of the pod as it was built = %q, %v; want %q, true", uid, lack.Role, loc.Sandbox.PodUID)
	}
	forgetRoleFlags(t, g, g.r, loc.Sandbox.Name)

	readFor := append(slices.Clone(claim.Roles), "coder")
	drifted, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, readFor)
	if err != nil {
		t.Fatalf("IssuePodDrift: %v", err)
	}
	if len(drifted) > 0 {
		t.Errorf("IssuePodDrift of a pod that names no role, read for %v = %+v, want no reason", readFor, drifted)
	}
	for _, role := range readFor {
		if uid, lack := g.r.PodLacks(testTree, claim.Agent(role), role); lack.Role {
			t.Errorf("PodLacks(%s).Role of a pod that names no role = %q, true; want false: it lacks none", role, uid)
		}
	}
}

func TestAPodItsNodeNeverStartedPastItsBoundLacksNoRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeCoder(t, g)
	name := loc.Sandbox.Name
	unstarted := g.pod(name)
	g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
	g.eventually("the pod store to see the pod on its node", func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && pod.Spec.NodeName == unstartedNode
	})
	storesHold(t, g, loc)
	if uid, lack := g.r.PodLacks(testTree, "coder", "coder"); !lack.Role || uid != loc.Sandbox.PodUID {
		t.Fatalf("PodLacks(coder).Role within the start bound = %q, %v; want %q, true", uid, lack.Role, loc.Sandbox.PodUID)
	}

	g.advance(g.r.startBound(g.sandbox(name)) + time.Minute)
	if uid, lack := g.r.PodLacks(testTree, "coder", "coder"); lack.Role {
		t.Errorf("PodLacks(coder).Role of a pod its node never started, past its start bound = %q, true; want false: a launch replaces that pod", uid)
	}
}

func storesHold(t *testing.T, g *rig, loc runtime.Locator) {
	t.Helper()
	g.eventually("the stores to hold the Sandbox and the pod of "+loc.Sandbox.Name, func() bool {
		s, err := g.r.storedSandbox(loc.Sandbox.Name)
		pod := g.r.storedPod(loc.Sandbox.Name)
		return err == nil && s != nil && pod != nil && string(pod.UID) == loc.Sandbox.PodUID
	})
}

func forgetRoleFlags(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	s, pod := g.sandbox(name), g.pod(name)
	if s == nil || pod == nil {
		t.Fatalf("sandbox %s or its pod is absent", name)
	}
	s.Spec.PodTemplate.Spec.Containers = withoutRoleFlags(s.Spec.PodTemplate.Spec.Containers)
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.update(pod, func(pod *corev1.Pod) { pod.Spec.Containers = withoutRoleFlags(pod.Spec.Containers) })
	g.eventually("the stores to see "+name+" with a template and a pod that name no role", func() bool {
		stored, err := r.storedSandbox(name)
		live := r.storedPod(name)
		return err == nil && stored != nil && len(builtRoles(stored.Spec.PodTemplate.Spec)) == 0 &&
			live != nil && len(builtRoles(live.Spec)) == 0
	})
}

func withoutRoleFlags(containers []corev1.Container) []corev1.Container {
	kept := make([]corev1.Container, 0, len(containers))
	for _, c := range containers {
		var command []string
		for i := 0; i < len(c.Command); i++ {
			if c.Command[i] == roleFlag && i+1 < len(c.Command) {
				i++
				continue
			}
			command = append(command, c.Command[i])
		}
		c.Command = command
		kept = append(kept, c)
	}
	return kept
}

func TestALaunchOfARoleOfThePlanIntoAKeptPodNeedsItsSlotAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		planRole bool
	}{
		{"the plan's coder", true},
		{"the control: a coder no plan defines", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue))
			loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			spec := testSpec(t, deploymentImplementer, "coder", testTree)
			spec.PlanRole = tc.planRole
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-coder-g2", resumeSession
			g.readyCache(g.r, spec.Repository)
			kept, err := g.r.Resume(g.ctx, &loc, spec)
			if !tc.planRole {
				if err != nil || kept.Sandbox.PodUID == loc.Sandbox.PodUID {
					t.Errorf("the launch = %+v, %v; want it in a new pod, since the kept one was built without the role of its step", kept, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the launch of the plan's coder into the kept pod = %v, want it launched", err)
			}
			if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Errorf("the launch went into the pod %s, want the kept pod %s", kept.Sandbox.PodUID, loc.Sandbox.PodUID)
			}
		})
	}
}

func TestALaunchOfARoleOfThePlanIntoAKeptPodWithoutItsSlotReplacesThePod(t *testing.T) {
	t.Parallel()
	holder := &podHolder{}
	g := newRig(t, nil, withOptions(holder.hold), withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	spec := testSpec(t, secondImplementer, "coder", testTree)
	spec.PlanRole = true
	holder.wantReplacedOnceFree(t, g, g.r, loc, spec, "implementer-2, the slot of the claim's agent")
}
func TestTheRefreshOfAPodBuiltBeforeARoleReadsNoSecretOfThatRole(t *testing.T) {
	t.Parallel()
	g := planRig(t)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"coder": "coder"})
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: coderToken, Project: testProject, Issue: testTree, Role: "coder", Generation: 1})
	g.store.mu.Unlock()
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	read := map[string]bool{}
	for _, a := range g.requests() {
		if a.verb == "get" && a.resource == "secrets" {
			read[a.name] = true
		}
	}
	if !read[roleSecretName(loc.Sandbox.Name, claim.RoleImplementer)] {
		t.Fatalf("the refresh read the Secrets %v, want the implementer's among them: the pod was built with it", read)
	}
	if coder := roleSecretName(loc.Sandbox.Name, "coder"); read[coder] {
		t.Errorf("the refresh read %s, want no read of a Secret of a role the pod was built without", coder)
	}
}

func TestAPodRecreatedFromATemplateBuiltBeforeARoleIsBoundAtItsLaunchersHello(t *testing.T) {
	t.Parallel()
	g := planRig(t)
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"coder": "coder"})
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)

	if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler == nil {
		t.Fatalf("the tester launcher of the recreated pod %s was refused: %s", recreated, reason)
	}
	wantBound(t, g, name, recreated, claim.Roles...)
	if coder := roleSecretName(name, "coder"); g.secret(coder) != nil {
		t.Errorf("the binding wrote %s, a Secret of a role the pod was built without", coder)
	}
}
