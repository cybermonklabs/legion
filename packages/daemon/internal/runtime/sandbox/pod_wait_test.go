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
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	return loc
}

func TestNoTaskProcessIsFoundInAPodBuiltWithoutItsSlot(t *testing.T) {
	t.Parallel()
	g := planRig(t, withOptions(brokered), withMeasuredBootTimeout(frozenTestBoot))
	g.suspendDelay.Store(int64(time.Hour))
	loc := podBuiltBeforeCoder(t, g)
	if found, ok, err := g.r.FindTaskProcess(g.ctx, coderSpec(t).Claim, 1); err != nil || ok {
		t.Errorf("the search for coder's process in a pod without coder = %+v, %t, %v; want none and no error", found, ok, err)
	}
	unreported, err := claim.NewToken("legion", testTree, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if found, ok, err := g.r.FindTaskProcess(g.ctx, unreported, 1); err == nil || ok {
		t.Errorf("the search for the reviewer's process before its launcher in pod %s reported = %+v, %t, %v; want an error", loc.Sandbox.PodUID, found, ok, err)
	}
	if mode := g.sandbox(loc.Sandbox.Name).mode(); mode != modeRunning {
		t.Errorf("after both searches the Sandbox is %s, want the pod to stay", mode)
	}

	g.neverAnswered(loc.Sandbox.Name, frozenTestBoot)
	if found, ok, err := g.r.FindTaskProcess(g.ctx, coderSpec(t).Claim, 1); ok || err == nil || !strings.Contains(err.Error(), "the daemon is ending the pod") {
		t.Errorf("the search for coder's process in a pod without coder that never answered = %+v, %t, %v; want an error that says the daemon ends the pod", found, ok, err)
	}
	g.eventually("the pod without coder that never answered to be ended", func() bool {
		_, _, _ = g.r.FindTaskProcess(g.ctx, coderSpec(t).Claim, 1)
		return g.endedAsFrozen(loc.Sandbox.Name)
	})
}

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

func TestNativeTaskWaitsForItsMissingSlotAfterTheWorkerStreamMoves(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(brokered))
	original := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	r := secondRuntime(t, g, moveStream)()
	if got := readopt(t, g.ctx, r, original)[0]; got.Kind != runtime.StaleAddress || got.Locator != original {
		t.Fatalf("the original live Pod must be kept with a moved stream: %+v", got)
	}
	g.clearActions()
	displacement := errors.New("the native task tried to replace its original Pod before an update round ended")
	g.dyn.PrependReactor("patch", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, displacement
	})

	spec := testSpec(t, secondImplementer, claim.RoleImplementer, testTree)
	var prepared bool
	spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
		prepared = true
		return nil
	}
	got, err := r.Spawn(refusalContext(t, g), spec)
	if errors.Is(err, displacement) {
		t.Fatalf("the moved stream reached unauthorized Pod replacement before task preparation: %v", err)
	}
	var wait *runtime.AwaitingPodRound
	if !errors.As(err, &wait) || wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != original.Sandbox.PodUID ||
		wait.Pod.Claim != secondImplementer || got.Sandbox != nil || prepared {
		t.Fatalf("the native task must wait on its original Pod before preparation: locator=%+v wait=%+v err=%v prepared=%t", got, wait, err, prepared)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("the native task must wait for the update round without changing the Pod: %v", writes)
	}
}

func TestNativeTaskWaitsForItsMissingSlotWhenTheInformerMissesItsPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(brokered))
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	pod := g.r.storedPod(first.Sandbox.Name)
	if pod == nil || string(pod.UID) != first.Sandbox.PodUID {
		t.Fatalf("the initial native Pod is not in the informer: %+v", pod)
	}
	if err := g.r.pods.GetStore().Delete(pod); err != nil {
		t.Fatal(err)
	}
	if current, err := g.r.apiPod(g.ctx, pod.Name); err != nil || current == nil ||
		current.UID != pod.UID || current.Status.Phase != corev1.PodRunning || g.r.storedPod(pod.Name) != nil {
		t.Fatalf("the API must name one live Pod missing from the informer: %+v, %v", current, err)
	}

	g.clearActions()
	displacement := errors.New("the native start attempted to replace the live Pod missing from its informer")
	g.dyn.PrependReactor("patch", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, displacement
	})
	spec := testSpec(t, secondImplementer, claim.RoleImplementer, testTree)
	spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
		t.Error("the native start prepared a task for a missing slot")
		return nil
	}
	_, err := g.r.Spawn(refusalContext(t, g), spec)
	if errors.Is(err, displacement) {
		t.Fatal(err)
	}
	var wait *runtime.AwaitingPodRound
	if !errors.As(err, &wait) || wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != string(pod.UID) {
		t.Fatalf("the native wait must name the live API Pod %s: %v", pod.UID, err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a missing slot must wait for the authorized round without writing: %v", writes)
	}
}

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
