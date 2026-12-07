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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// checkerToken is the claim of a role the deployment defines, checker, on the rig's issue.
var checkerToken = claim.Token("legion-legion-legion-208-checker")

// checkerTwoToken is the claim of a second agent of that role, checker-2, whose base role is
// checker (claim.NumberedAgentRole over the runtime's issue roles).
var checkerTwoToken = claim.Token("legion-legion-legion-208-checker-2")

// withChecker is a deployment that defines the role checker, acting as the review App.
func withChecker(o *Options) {
	o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Review}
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

// podBuiltBeforeChecker is the rig's issue pod built by a runtime whose deployment defines no
// role, with the implementer launched in it and then suspended, so no claim records a process
// in the pod; then the daemon restarts with the role checker defined and with the rig's secrets
// broker, where the rig has one (secondRuntime, which makes the restarted runtime the rig's). It
// answers the implementer's locator.
func podBuiltBeforeChecker(t *testing.T, g *rig) runtime.Locator {
	t.Helper()
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if err := g.r.Suspend(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	broker := g.opts.AgentSecrets
	secondRuntime(t, g, func(o *Options) {
		o.AgentSecrets = broker
		withChecker(o)
	})()
	return loc
}

// A launch of a role into a live pod built before the deployment defined it writes nothing and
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
	g := newRig(t, nil, withOptions(brokered))
	loc := podBuiltBeforeChecker(t, g)
	g.clearActions()

	_, err := g.r.Spawn(refusalContext(t, g), testSpec(t, checkerToken, "checker", testTree))
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the checker's launch = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	refusal := wantRefusalNamesPod(t, "launch", err, loc)
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the checker's launch wrote %v, want nothing written", writes)
	}
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() == modeSuspended {
		t.Errorf("the issue's Sandbox is %v, want it kept running", s)
	}
	if uid, lack := g.r.PodLacks(testTree, "checker", "checker"); !lack.Role || uid != loc.Sandbox.PodUID {
		t.Errorf("PodLacks(checker).Role = %q, %v; want %q, true", uid, lack.Role, loc.Sandbox.PodUID)
	}
	if uid, lack := g.r.PodLacks(testTree, claim.Agent(claim.RoleTester), claim.RoleTester); lack.Role {
		t.Errorf("PodLacks(tester).Role = %q, true; want false: the pod was built with the tester", uid)
	}
	if refusal != nil {
		drifted := driftReasonsOf(t, g, g.r, refusal.Pod)
		if !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
			t.Errorf("PodDrift of the pod the refusal names, read for the checker = %+v, want one reason of the kind %q", drifted, runtime.DriftRoles)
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

// wantRefusalNamesPod holds err, the refusal of the checker's what, to a wait for the pod's round
// that names the live pod of loc (runtime.AwaitingPodRound) by the checker's own locator in it, and
// answers that refusal, nil where err is none.
func wantRefusalNamesPod(t *testing.T, what string, err error, loc runtime.Locator) *runtime.AwaitingPodRound {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Errorf("the checker's %s = %v, want a wait that names its pod (runtime.AwaitingPodRound)", what, err)
		return nil
	}
	if refusal.Pod.Claim != checkerToken || refusal.Pod.Sandbox == nil || refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
		refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
		t.Errorf("the checker's %s names the pod %+v, want the checker's locator in the live pod %s of %s",
			what, refusal.Pod, loc.Sandbox.PodUID, loc.Sandbox.Name)
	}
	return refusal
}

// One of Legion's roles still launches into a pod built before a role of the deployment: the
// pod is judged by the roles it was built with, so the missing Secret of the deployment's role is
// no reason to replace it.
func TestABuiltinRoleLaunchesIntoAPodBuiltBeforeADeploymentRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)

	tester := g.spawn(workerSpec(t))
	if tester.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Errorf("the tester was launched into the pod %s, want the kept pod %s", tester.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
}

// A pod built before a role of the deployment drifts on its roles only where it is read for that
// role, whether or not its template records the configuration it was built from. Read for the
// implementer's claim alone, a role it was built with, it drifts on no kind at all, so nothing
// opens a round over it for the role the deployment added. Read for the implementer and a checker
// by the issue (IssuePodDrift, as the daemon reads it for the roles of the issue's claims), it
// drifts on its roles alone, of the kind a start waits on, which drains and opens a round at once,
// and the phrase names the roles it was built with and the role it lacks. The deployment enrolls
// its roles with the secrets broker, and the checker's missing enrollment is no reason of its own.
// A pod built with that role names no such reason.
func TestAPodBuiltBeforeARoleDriftsOnItsRoles(t *testing.T) {
	t.Parallel()
	want := []string{"roles architect, planner, implementer, tester, reviewer, merger, without checker"}
	readFor := []claim.Role{claim.RoleImplementer, "checker"}
	g := newRig(t, nil, withOptions(brokered))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	restarted := secondRuntime(t, g, func(o *Options) {
		brokered(o)
		withChecker(o)
	})()
	for _, pod := range []string{"a pod", "a pod written before the shape record"} {
		if pod != "a pod" {
			forgetPodShape(t, g, restarted, loc.Sandbox.Name)
		}
		if drifted := driftOf(t, g, restarted, loc); len(drifted) > 0 {
			t.Errorf("PodDrift of %s read for the implementer = %q, want no reason: every role it is read for keeps working in it", pod, drifted)
		}
		drifted, err := restarted.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, readFor)
		if err != nil {
			t.Fatalf("IssuePodDrift of %s: %v", pod, err)
		}
		if !slices.Equal(drifted.Texts(), want) || !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
			t.Errorf("IssuePodDrift of %s read for %v = %+v, want %q of the kind %q", pod, readFor, drifted, want, runtime.DriftRoles)
		}
	}

	built := deploymentRig(t)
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

// A launch the supervisor makes itself — an operator's resume of a deployment role's claim, which
// reaches the runtime with no outbox row to wait on — meets the same refusal through
// Resume, and its text names the pod and the role, so the operator who reads the claim's last
// start failure can tell which pod holds the role back. The resume runs under refusalBound.
func TestALaunchTheSupervisorMakesIntoAPodBuiltWithoutItsRoleIsRefusedNamingThePodAndTheRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)
	g.clearActions()

	spec := testSpec(t, checkerToken, "checker", testTree)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-checker-g2", resumeSession
	_, err := g.r.Resume(refusalContext(t, g), nil, spec)
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the checker's resume = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	wantRefusalNamesPod(t, "resume", err, loc)
	if err == nil || !strings.Contains(err.Error(), loc.Sandbox.PodUID) || !strings.Contains(err.Error(), "checker") {
		t.Errorf("the checker's resume = %v, want its text to name the pod %s and the checker", err, loc.Sandbox.PodUID)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the checker's resume wrote %v, want nothing written", writes)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
}

// A pod built from a template no launcher of this layout wrote, whose stored template and live
// spec both name no role, is judged by no role (lackedRoles): read by the issue for Legion's roles
// and a role the deployment defined since, it drifts on no kind, and it lacks none of those roles.
// Before its role flags are dropped, the same pod lacks the checker. The control is lackedRoles
// without its rule for a pod that names no role, which reads every role as one such a pod lacks,
// so that rolesDrift names `roles , without …`.
func TestAPodWhoseTemplateNoLauncherWroteNamesNoRoleAndLacksNone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)
	storesHold(t, g, loc)
	if uid, lack := g.r.PodLacks(testTree, "checker", "checker"); !lack.Role || uid != loc.Sandbox.PodUID {
		t.Fatalf("PodLacks(checker).Role of the pod as it was built = %q, %v; want %q, true", uid, lack.Role, loc.Sandbox.PodUID)
	}
	forgetRoleFlags(t, g, g.r, loc.Sandbox.Name)

	readFor := append(slices.Clone(claim.Roles), "checker")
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
// bound the same pod is live, and it lacks the checker. The control is livePod as it stood, which
// read no start bound and answered that such a pod lacks the checker.
func TestAPodItsNodeNeverStartedPastItsBoundLacksNoRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)
	name := loc.Sandbox.Name
	unstarted := g.pod(name)
	g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
	g.eventually("the pod store to see the pod on its node", func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && pod.Spec.NodeName == unstartedNode
	})
	storesHold(t, g, loc)
	if uid, lack := g.r.PodLacks(testTree, "checker", "checker"); !lack.Role || uid != loc.Sandbox.PodUID {
		t.Fatalf("PodLacks(checker).Role within the start bound = %q, %v; want %q, true", uid, lack.Role, loc.Sandbox.PodUID)
	}

	g.advance(g.r.startBound(g.sandbox(name)) + time.Minute)
	if uid, lack := g.r.PodLacks(testTree, "checker", "checker"); lack.Role {
		t.Errorf("PodLacks(checker).Role of a pod its node never started, past its start bound = %q, true; want false: a launch replaces that pod", uid)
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

// A role the issue's plan defines has no pod resources of its own: its launch names none of the
// overlays role_config_files names for its name (launch.overlays, runtime.SpawnSpec.PlanRole), and
// it acts as the App of its type in the slot it runs in. So a launch of it into a kept pod needs
// that slot alone: the plan's coder, of the type implementation, keyed with the implementer (plan
// `implementer:a coder:a`), runs in the implementer's slot, which the pod holds, and launches into
// that pod though the pod has no slot named coder, which no build or drift ever gives it. The
// control is the same launch of a coder no plan defines (PlanRole false), whose own resources the
// pod lacks: it waits for the pod's update round, naming coder as the role of its step.
//
// The fault it guards: the plan's coder waits as the control does, and no round ever comes.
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

// A launch of a role of the plan into a kept pod built without the slot it runs in waits for that
// pod's update round, as any launch whose slot the pod lacks does, and its wait names that slot:
// the plan's coder, keyed with a second implementer, runs in the slot implementer-2, which the pod
// was built without. The pod is judged by that slot alone (runtime.JudgedRole), so what it lacks
// is the slot of the claim's agent, and the wait names implementer-2 as such and never coder as
// the role of its step, since no pod has a slot named for a role of the plan and no round gives it
// one. The launch writes nothing and keeps the pod, naming it by the locator the launch's process
// in it would have had (runtime.AwaitingPodRound). The launch runs under refusalBound.
//
// The fault it guards: the wait names coder, the role of its step, which the pod is never built
// with, in place of implementer-2, the slot its round gives it.
func TestALaunchOfARoleOfThePlanIntoAKeptPodWithoutItsSlotNamesTheSlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.clearActions()
	spec := testSpec(t, secondImplementer, "coder", testTree)
	spec.PlanRole = true

	_, err := g.r.Spawn(refusalContext(t, g), spec)
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the launch of the plan's coder in the slot implementer-2 = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	if text := err.Error(); !strings.Contains(text, "implementer-2, the slot of the claim's agent") || strings.Contains(text, "the role of its step") {
		t.Errorf("the refusal = %v, want it to name implementer-2, the slot of the claim's agent, and no role of its step", err)
	}
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || refusal.Pod.Claim != secondImplementer || refusal.Pod.Sandbox == nil ||
		refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID || refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
		t.Errorf("the launch of the plan's coder names the pod %+v, want implementer-2's locator in the live pod %s of %s", err, loc.Sandbox.PodUID, loc.Sandbox.Name)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the launch of the plan's coder wrote %v, want nothing written", writes)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
}

// The gh refresh of a pod built before a role of the deployment reads the Secrets of the roles the
// pod was built with, its own --role values, and never the Secret the pod has no role of: that
// read would fail at every tick and log a failed refresh for a role no process of the pod runs.
func TestTheRefreshOfAPodBuiltBeforeARoleReadsNoSecretOfThatRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	restarted := secondRuntime(t, g, withChecker)()
	g.clearActions()
	restarted.refreshGitHubCredentials(g.ctx)
	read := map[string]bool{}
	for _, a := range g.requests() {
		if a.verb == "get" && a.resource == "secrets" {
			read[a.name] = true
		}
	}
	if !read[roleSecretName(loc.Sandbox.Name, claim.RoleImplementer)] {
		t.Fatalf("the refresh read the Secrets %v, want the implementer's among them: the pod was built with it", read)
	}
	if checker := roleSecretName(loc.Sandbox.Name, "checker"); read[checker] {
		t.Errorf("the refresh read %s, want no read of a Secret of a role the pod was built without", checker)
	}
}

// A pod the Agent Sandbox controller recreated from a template built before a role of the
// deployment is bound at its launchers' hello as any recreated pod is: the binding writes the
// Secret of each role the pod was built with (templateRoles) and asks for none of the role it was
// built without, whose Secret no launch wrote, so the hello is accepted and the next launch keeps
// the pod. The control is the binding that asked for every role of the runtime now, the checker's
// among them, which failed on that Secret at every hello.
func TestAPodRecreatedFromATemplateBuiltBeforeARoleIsBoundAtItsLaunchersHello(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	secondRuntime(t, g, withChecker)()
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)

	if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler == nil {
		t.Fatalf("the tester launcher of the recreated pod %s was refused: %s", recreated, reason)
	}
	wantBound(t, g, name, recreated, claim.Roles...)
	if checker := roleSecretName(name, "checker"); g.secret(checker) != nil {
		t.Errorf("the binding wrote %s, a Secret of a role the pod was built without", checker)
	}
}

// The sweep's by-claim drift reads a pod for the slot of the claim and the role of its step alike
// (PodDrift, which derives a numbered slot's step role from its base role, claim.NumberedAgentRole),
// as the launch's wait does (relaunch): a claim of a second agent `checker-2` whose base role
// checker the pod was built without drifts on both names, the slot and the step's role, not the
// slot alone, so the launch and the drift ask the same names. This builds the case directly, a pod
// built before the deployment role checker read by a claim of its second agent. The control is
// PodDrift reading the slot alone (dropping the claim.NumberedAgentRole append), which names
// `without checker-2` and drops the step's role checker.
func TestTheByClaimDriftReadsTheSlotAndTheStepsRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)
	byClaim := loc
	byClaim.Claim = checkerTwoToken
	want := "roles architect, planner, implementer, tester, reviewer, merger, without checker-2, checker"
	var roles []string
	for _, reason := range driftReasonsOf(t, g, g.r, byClaim) {
		if strings.HasPrefix(reason.Text, "roles ") {
			roles = append(roles, reason.Text)
		}
	}
	if !slices.Equal(roles, []string{want}) {
		t.Errorf("the by-claim drift of checker-2 of a pod built without checker = %q, want the one roles reason %q naming the slot and the step's role", roles, want)
	}
}
