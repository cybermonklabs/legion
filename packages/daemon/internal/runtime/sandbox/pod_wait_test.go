package sandbox

import (
	"context"
	"errors"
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

// coderToken is the claim of the agent coder on the rig's issue, whose step runs coder, a role of
// that issue's plan (planOfTheRigsIssue).
var coderToken = claim.Token("legion-legion-legion-208-coder")

// planRig is the sandbox rig whose gh answers read the plan of the rig's issue
// (planOfTheRigsIssue), then options.
func planRig(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	return newRig(t, nil, append([]rigOption{withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue)}, options...)...)
}

// coderSpec is the launch of coder's claim as the plan's role coder.
func coderSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := testSpec(t, coderToken, "coder", testTree)
	spec.PlanRole = true
	return spec
}

// brokered is a deployment whose roles enroll with the secrets broker (enrolledWith): a pod built
// under it holds an enrollment volume for each role it was built with, and none for a role it
// lacks.
var brokered = enrolledWith("https://secrets.internal.example")

// refusalBound is how long a launch or a resume that a test here expects the runtime to refuse
// may run. The refusal reads the informers' stores and writes nothing. A launch that is not
// refused goes on to wait for a launcher of the role, which the pod has none of.
const refusalBound = 15 * time.Second

// refusalContext is g's context, ended after refusalBound or after what is left of the test
// binary's deadline less a second, whichever is sooner (testwait.Bounded). A launch that waits for
// the role's launcher instead of refusing ends there, and the test fails at its own check of the
// refusal rather than at the rig's deadline.
func refusalContext(t *testing.T, g *rig) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(g.ctx, testwait.Bounded(t, refusalBound, time.Second))
	t.Cleanup(cancel)
	return ctx
}

// podBuiltBeforeCoder is the rig's issue pod built while the plan of the rig's issue named no
// agent of its own, with the implementer launched in it and then suspended, so no claim records a
// process in the pod; then the plan names the agent coder. It answers the implementer's locator.
func podBuiltBeforeCoder(t *testing.T, g *rig) runtime.Locator {
	t.Helper()
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if err := g.r.Suspend(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	g.store.plan(testTree, map[claim.Agent]claim.Role{"coder": "coder"})
	return loc
}

// A launch of an agent into a live pod built before the issue's plan named it writes nothing and
// waits: it neither replaces the pod nor suspends its Sandbox, since that would delete the issue's
// disk with everything a role did not push, and only the pod's update round or its release
// replaces it. The runtime answers which issue's pod lacks which role. The refusal is a wait that
// names its pod (runtime.AwaitingPodRound), by the locator the launch's process in it would have
// had, so the supervisor charges nothing and keeps that pod on the claim; that pod read for the
// launch's own role drifts on its roles alone (runtime.DriftRoles), which opens the daemon's
// round. The deployment enrolls its roles with the secrets broker, so the pod holds no enrollment
// of the role it lacks; that missing enrollment is no drift of its own, whose kind would break the
// pod. The launch runs under refusalBound.
func TestALaunchOfARoleItsPodWasBuiltWithoutWritesNothingAndWaits(t *testing.T) {
	t.Parallel()
	g := planRig(t, withOptions(brokered))
	loc := podBuiltBeforeCoder(t, g)
	g.clearActions()

	_, err := g.r.Spawn(refusalContext(t, g), coderSpec(t))
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("coder's launch = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	refusal := wantRefusalNamesPod(t, "launch", err, loc)
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("coder's launch wrote %v, want nothing written", writes)
	}
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() == modeSuspended {
		t.Errorf("the issue's Sandbox is %v, want it kept running", s)
	}
	if uid, lack := g.r.PodLacks(testTree, "coder", "coder"); !lack.Role || uid != loc.Sandbox.PodUID {
		t.Errorf("PodLacks(coder).Role = %q, %v; want %q, true", uid, lack.Role, loc.Sandbox.PodUID)
	}
	if uid, lack := g.r.PodLacks(testTree, claim.Agent(claim.RoleTester), claim.RoleTester); lack.Role {
		t.Errorf("PodLacks(tester).Role = %q, true; want false: the pod was built with the tester", uid)
	}
	if refusal != nil {
		drifted := driftReasonsOf(t, g, g.r, refusal.Pod)
		if !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
			t.Errorf("PodDrift of the pod the refusal names, read for coder = %+v, want one reason of the kind %q", drifted, runtime.DriftRoles)
		}
	}
}

// A launch of a second agent of one role, `…-implementer-2`, into a live pod built without that
// agent's slot — though the pod holds the role implementer the agent's step runs — writes nothing
// and waits, as a launch of a role the pod lacks does: a launch that replaced the pod would delete
// the issue's disk, and only the pod's update round or its release replaces it. The refusal names
// what the pod was built without, the slot of the claim's agent (runtime.PodLacks), by the locator
// the launch's process in it would have had (runtime.AwaitingPodRound), so the supervisor charges
// nothing and keeps the pod on the claim; the plan's slot drift opens the daemon's round.
func TestALaunchOfASecondImplementerIntoAPodWithoutItsSlotWaits(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(brokered))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.clearActions()

	_, err := g.r.Spawn(refusalContext(t, g), testSpec(t, secondImplementer, claim.RoleImplementer, testTree))
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the launch of implementer-2 = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	if err == nil || !strings.Contains(err.Error(), "implementer-2, the slot of the claim's agent") {
		t.Errorf("the refusal = %v, want it to name the slot implementer-2 the pod lacks", err)
	}
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || !errors.Is(err, runtime.ErrAwaitingPodRound) || refusal.Pod.Claim != secondImplementer ||
		refusal.Pod.Sandbox == nil || refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID || refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
		t.Errorf("the launch of implementer-2 names the pod %+v, want implementer-2's locator in the live pod %s of %s", err, loc.Sandbox.PodUID, loc.Sandbox.Name)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the launch of implementer-2 wrote %v, want nothing written", writes)
	}
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() == modeSuspended {
		t.Errorf("the issue's Sandbox is %v, want it kept running", s)
	}
	if uid, lack := g.r.PodLacks(testTree, "implementer-2", claim.RoleImplementer); !lack.Slot || uid != loc.Sandbox.PodUID {
		t.Errorf("PodLacks(implementer-2).Slot = %q, %v; want %q, true", uid, lack.Slot, loc.Sandbox.PodUID)
	}
	if uid, lack := g.r.PodLacks(testTree, claim.Agent(claim.RoleImplementer), claim.RoleImplementer); lack.Role {
		t.Errorf("PodLacks(implementer).Role = %q, true; want false: the pod holds the role implementer", uid)
	}
}

// wantRefusalNamesPod holds err, coder's what, to a wait for the pod's round that names the live
// pod of loc (runtime.AwaitingPodRound) by coder's own locator in it, and answers that refusal,
// nil where err is none.
func wantRefusalNamesPod(t *testing.T, what string, err error, loc runtime.Locator) *runtime.AwaitingPodRound {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Errorf("coder's %s = %v, want a wait that names its pod (runtime.AwaitingPodRound)", what, err)
		return nil
	}
	if refusal.Pod.Claim != coderToken || refusal.Pod.Sandbox == nil || refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
		refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
		t.Errorf("coder's %s names the pod %+v, want coder's locator in the live pod %s of %s",
			what, refusal.Pod, loc.Sandbox.PodUID, loc.Sandbox.Name)
	}
	return refusal
}

// One of Legion's roles still launches into a pod built before the issue's plan named an agent:
// the pod is judged by the roles it was built with, so the missing Secret of the agent's slot is
// no reason to replace it.
func TestABuiltinRoleLaunchesIntoAPodBuiltBeforeAnAgentOfThePlan(t *testing.T) {
	t.Parallel()
	g := planRig(t)
	loc := podBuiltBeforeCoder(t, g)

	tester := g.spawn(workerSpec(t))
	if tester.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Errorf("the tester was launched into the pod %s, want the kept pod %s", tester.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
}

// A pod built before the issue's plan named the agent coder drifts on its roles only where it is
// read for that agent, whether or not its template records the configuration it was built from.
// Read for the implementer's claim alone, a role it was built with, it drifts on no kind at all.
// Read for the implementer and coder by the issue (IssuePodDrift, as the daemon reads it for the
// roles of the issue's claims), it drifts on its roles alone, of the kind a start waits on, which
// drains and opens a round at once, and the phrase names the roles it was built with and the role
// it lacks. The deployment enrolls its roles with the secrets broker, and coder's missing
// enrollment is no reason of its own. A pod built with coder's slot names no such reason.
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

// A launch the supervisor makes itself — an operator's resume of a claim of a role of the plan,
// which reaches the runtime with no outbox row to wait on — meets the same refusal through
// Resume, and its text names the pod and the role, so the operator who reads the claim's last
// start failure can tell which pod holds the role back. The resume runs under refusalBound.
func TestALaunchTheSupervisorMakesIntoAPodBuiltWithoutItsRoleIsRefusedNamingThePodAndTheRole(t *testing.T) {
	t.Parallel()
	g := planRig(t)
	loc := podBuiltBeforeCoder(t, g)
	g.clearActions()

	spec := coderSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-coder-g2", resumeSession
	_, err := g.r.Resume(refusalContext(t, g), nil, spec)
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("coder's resume = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	wantRefusalNamesPod(t, "resume", err, loc)
	if err == nil || !strings.Contains(err.Error(), loc.Sandbox.PodUID) || !strings.Contains(err.Error(), "coder") {
		t.Errorf("coder's resume = %v, want its text to name the pod %s and coder", err, loc.Sandbox.PodUID)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("coder's resume wrote %v, want nothing written", writes)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
}

// A pod built from a template no launcher of this layout wrote, whose stored template and live
// spec both name no role, is judged by no role (lackedRoles): read by the issue for Legion's roles
// and an agent the issue's plan named since, it drifts on no kind, and it lacks none of those
// roles. Before its role flags are dropped, the same pod lacks coder. The control is lackedRoles
// without its rule for a pod that names no role, which reads every role as one such a pod lacks,
// so that rolesDrift names `roles , without …`.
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

// A pod its node never started, past its start bound (neverStarted, startBound), is not live
// (Runtime.livePod): a launch of a role would replace it rather than keep it, so PodLacks
// answers no lack for it and no start of a role it was built without waits on it. Within its start
// bound the same pod is live, and it lacks coder. The control is livePod as it stood, which read no
// start bound and answered that such a pod lacks coder.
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

// storesHold waits for the stores of the rig's runtime to hold the Sandbox and the pod of loc.
func storesHold(t *testing.T, g *rig, loc runtime.Locator) {
	t.Helper()
	g.eventually("the stores to hold the Sandbox and the pod of "+loc.Sandbox.Name, func() bool {
		s, err := g.r.storedSandbox(loc.Sandbox.Name)
		pod := g.r.storedPod(loc.Sandbox.Name)
		return err == nil && s != nil && pod != nil && string(pod.UID) == loc.Sandbox.PodUID
	})
}

// forgetRoleFlags drops each role flag from the commands of the stored Sandbox's pod template and
// of its live pod, leaving both as a template no launcher of this layout wrote would build them
// (builtRoles names no role in either), and waits for the stores r reads to hold both.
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

// withoutRoleFlags are containers, each with every role flag and its value dropped from its
// command.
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

// A plan role takes no deployment overlays keyed by its name, so a kept-pod launch judges its
// actual slot alone. This legacy/injected alias deliberately launches coder on implementer's
// claim in a pod holding that slot. New `implementer:a coder:a` transitions use coder's own
// claim, and the production inventory gives coder a slot.
// The control clears PlanRole, so the same alias must also have coder's deployment resources.
// The pod lacks those resources, and the control waits for its update round.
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
			kept, err := g.r.Resume(g.ctx, &loc, spec)
			if !tc.planRole {
				if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.Contains(err.Error(), "coder, the role of its step") {
					t.Errorf("the launch = %v, want a wait that is runtime.ErrAwaitsPodUpdate naming coder as the role of its step", err)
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

// This injected coder alias names a missing implementer-2 slot, not deployment resources.
func TestALaunchOfARoleOfThePlanIntoAKeptPodWithoutItsSlotNamesTheSlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.clearActions()
	spec := testSpec(t, secondImplementer, "coder", testTree)
	spec.PlanRole = true
	_, err := g.r.Spawn(refusalContext(t, g), spec)
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the launch of the plan's coder in implementer-2 = %v, want ErrAwaitsPodUpdate", err)
	}
	if text := err.Error(); !strings.Contains(text, "implementer-2, the slot of the claim's agent") || strings.Contains(text, "the role of its step") {
		t.Errorf("the refusal = %v, want the agent's slot implementer-2 and no role of its step", err)
	}
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || refusal.Pod.Claim != secondImplementer || refusal.Pod.Sandbox == nil ||
		refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID || refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
		t.Errorf("the launch names %+v, want implementer-2's locator in the kept pod %s", err, loc.Sandbox.PodUID)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the launch wrote %v, want no write", writes)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the kept pod %s", pod, loc.Sandbox.PodUID)
	}
}

// The gh refresh of a pod built before the issue's plan named an agent reads the Secrets of the
// roles the pod was built with, its own --role values, and never the Secret of the agent's slot,
// which the pod has no role of, though a claim of that agent is stored: that read would fail at
// every tick and log a failed refresh for a role no process of the pod runs.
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

// A pod the Agent Sandbox controller recreated from a template built before the issue's plan named
// an agent is bound at its launchers' hello as any recreated pod is: the binding writes the Secret
// of each role the pod was built with (templateRoles) and asks for none of the agent's slot, which
// the pod was built without and whose Secret no launch wrote, so the hello is accepted and the
// next launch keeps the pod. The control is the binding that asked for every slot of the issue
// now, coder's among them, which failed on that Secret at every hello.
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
