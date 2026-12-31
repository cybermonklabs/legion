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

// TestEachProofOfOneGenerationsEndHasAnIDOfItsOwn matters when two tasks ask at one time: the
// launcher's connection keeps one waiter for each ID, so the first of two with one ID hears nothing.
func TestEachProofOfOneGenerationsEndHasAnIDOfItsOwn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	loc := g.spawn(spec)
	scripted := g.scriptedStartLauncher(spec.Claim, spec.Generation, func(shimwire.LauncherStart) *shimwire.LauncherStartResult { return nil })
	g.eventually("the runtime to hold the scripted launcher's first state", func() bool {
		_, ready := g.r.launchers.state(spec.Claim, loc.Sandbox.PodUID)
		return ready
	})
	var ids [2]string
	for i := range ids {
		if err := g.r.StopTaskScope(g.ctx, loc, spec.Generation); err == nil {
			t.Fatal("a launcher that gave no proof counted as one that did")
		}
		stop := scripted.stop(t, spec.Generation)
		if ids[i] = stop.ID; !stop.ProveScope {
			t.Fatalf("the stop asked for no proof: %+v", stop)
		}
	}
	if ids[0] == ids[1] {
		t.Fatalf("both stops have the ID %q", ids[0])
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
		{"other setup failure", spec.Generation, shimwire.LauncherExitSetupFailed, ""},
		{"earlier launch", spec.Generation - 1, shimwire.LauncherExitMissingCheckout, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.reportLauncher(spec.Claim, shimwire.LauncherState{
				LastExit: &shimwire.LauncherExit{Generation: tc.generation, Code: tc.code},
			})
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
