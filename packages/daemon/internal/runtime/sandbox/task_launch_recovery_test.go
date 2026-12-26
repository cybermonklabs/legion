package sandbox

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestSandboxFindsTheRecordedTaskGenerationAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	restarted := restartedUnder(t, g, func(*Options) {}, loc)
	finder, ok := any(restarted).(interface {
		FindTaskProcess(context.Context, claim.Token, uint64) (runtime.Locator, bool, error)
	})
	if !ok {
		t.Fatal("the restarted sandbox runtime cannot find a task process without a locator")
	}
	recovered, found, err := finder.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
	if err != nil || !found || recovered.Incarnation != loc.Incarnation || recovered.Sandbox == nil || *recovered.Sandbox != *loc.Sandbox {
		t.Fatalf("recover generation %d = %+v, %t, %v, want %+v", spec.Generation, recovered, found, err, loc)
	}
	if other, found, err := finder.FindTaskProcess(g.ctx, spec.Claim, spec.Generation-1); err != nil || found {
		t.Fatalf("wrong generation recovered %+v, %t, %v", other, found, err)
	}
}

func TestSandboxTaskScopeEndUsesTheRecordedTerminatedPodAfterRestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	g.editPod(loc.Sandbox.Name, "the original pod and its roles container to end", func(pod *corev1.Pod) {
		pod.Status.Phase = corev1.PodFailed
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  loc.Sandbox.Container,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}},
		}}
	})
	restarted := secondRuntime(t, g, func(*Options) {})()
	if proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation); err != nil || !proven {
		t.Fatalf("recover process end without stopping from the original terminated pod: %t, %v", proven, err)
	}
	if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); err != nil {
		t.Fatalf("release using the same process proof: %v", err)
	}
	wrong := loc
	otherPod := *loc.Sandbox
	otherPod.PodUID = "a-different-pod-uid"
	wrong.Sandbox = &otherPod
	wrong.Incarnation = runtime.SandboxIncarnation(otherPod.PodUID, spec.Generation)
	if proven, err := restarted.TaskScopeEnd(g.ctx, wrong, spec.Generation); proven || err == nil {
		t.Fatalf("the same pod name with a different UID certified scope end: %t, %v", proven, err)
	}
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, loc.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	if proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation); proven || err == nil {
		t.Fatalf("a missing pod certified scope end: %t, %v", proven, err)
	}
	if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); err == nil {
		t.Fatal("a missing pod without launcher proof certified that the scope ended")
	}
}

// A task launched in a pod of its own is found there after a restart, not looked for in the issue's
// pod alone, so its live process is recovered and never launched a second time.
func TestSandboxFindsTheRecordedTaskGenerationInTheTasksOwnPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheirSpan())
	g.spawn(rootSpec(t))
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
	spec.Generation = 17
	loc := g.spawn(spec)
	if loc.Sandbox.Name == g.r.sandboxOf(spec.Claim) {
		t.Fatalf("the task's launch ran in the issue's Sandbox %s, so this case proves nothing about a pod of its own", loc.Sandbox.Name)
	}
	restarted := secondRuntime(t, g, func(*Options) {})()
	g.connectIn(loc.Sandbox.Name, spec.Claim, spec.Generation)
	g.eventually("the task pod's launcher to report its child to the restarted daemon", func() bool {
		state, connected := restarted.launchers.state(spec.Claim, loc.Sandbox.PodUID)
		return connected && state.Child != nil && state.Child.Generation == spec.Generation
	})
	recovered, found, err := restarted.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
	if err != nil || !found || recovered.Incarnation != loc.Incarnation || recovered.Sandbox == nil || *recovered.Sandbox != *loc.Sandbox {
		t.Fatalf("recover generation %d = %+v, %t, %v, want %+v", spec.Generation, recovered, found, err, loc)
	}
}

func TestSandboxRecoversAnUnlocatedDedicatedTaskProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "retained")
	spec.Generation = 17
	loc := g.spawn(spec)
	if loc.Sandbox == nil || loc.Sandbox.Name == g.r.sandboxOf(spec.Claim) {
		t.Fatalf("the fixture started outside a dedicated task pod: %+v", loc)
	}
	restarted := secondRuntime(t, g, func(*Options) {})()
	if other, found, err := restarted.FindTaskProcess(g.ctx, spec.Claim, spec.Generation); err == nil || found {
		t.Fatalf("disconnected dedicated launcher returned %+v, %t, %v, want uncertainty", other, found, err)
	}
	g.connectIn(loc.Sandbox.Name, spec.Claim, spec.Generation)
	g.eventually("the dedicated launcher to report its existing child", func() bool {
		state, ok := restarted.launchers.state(spec.Claim, loc.Sandbox.PodUID)
		return ok && state.Child != nil && state.Child.Generation == spec.Generation
	})
	recovered, found, err := restarted.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
	if err != nil || !found || recovered.Incarnation != loc.Incarnation || recovered.Sandbox == nil || *recovered.Sandbox != *loc.Sandbox {
		t.Fatalf("recover dedicated generation %d = %+v, %t, %v, want %+v", spec.Generation, recovered, found, err, loc)
	}
	if other, found, err := restarted.FindTaskProcess(g.ctx, spec.Claim, spec.Generation-1); err != nil || found {
		t.Fatalf("wrong generation recovered %+v, %t, %v", other, found, err)
	}
}

func TestSandboxReportsCheckoutMismatchOnlyForTheExactSetupExit(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	for _, tc := range []struct {
		name       string
		generation uint64
		code       int
		want       runtime.DeathCauseKind
	}{
		{"missing checkout", spec.Generation, shimwire.LauncherExitMissingCheckout, runtime.DeathMissingCheckout},
		{"unopenable workspace", spec.Generation, shimwire.LauncherExitWorkspaceUnopenable, runtime.DeathWorkspaceUnopenable},
		{"other setup failure", spec.Generation, shimwire.LauncherExitSetupFailed, ""},
		{"earlier launch", spec.Generation - 1, shimwire.LauncherExitMissingCheckout, ""},
		{"earlier open failure", spec.Generation - 1, shimwire.LauncherExitWorkspaceUnopenable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.reportLauncher(spec.Claim, shimwire.LauncherState{
				LastExit: &shimwire.LauncherExit{Generation: tc.generation, Code: tc.code, ScopeEnded: tc.generation == spec.Generation},
			})
			if tc.generation == spec.Generation {
				if err := g.r.StopTaskScope(g.ctx, loc, spec.Generation); err != nil {
					t.Fatalf("certify the launcher's exact ended scope: %v", err)
				}
			}
			observed, err := g.r.Probe(t.Context(), loc)
			if err != nil || observed.Cause.Kind != tc.want {
				t.Fatalf("probe generation %d with launcher exit %+v = %+v, %v, want death cause %q",
					spec.Generation, tc, observed, err, tc.want)
			}
			if tc.generation == spec.Generation && observed.Kind != runtime.Gone {
				t.Fatalf("the requested generation’s exit returned %s, want the process ended", observed.Kind)
			}
		})
	}
}
