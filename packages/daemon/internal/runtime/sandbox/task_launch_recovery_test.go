package sandbox

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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

func TestSandboxFindsNoTaskProcessInAPodBuiltWithoutTheTasksRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	const slot = claim.Agent("task-7f569b224f5a3668621f69bf")
	task, err := claim.AgentToken(testProject, testTree, slot)
	if err != nil {
		t.Fatal(err)
	}
	built := builtRoles(g.pod(loc.Sandbox.Name).Spec)
	if !slices.Contains(built, claim.RoleArchitect) || slices.Contains(built, launcherOf(slot)) {
		t.Fatalf("pod %s was built with roles %v, want the architect's and not %s", loc.Sandbox.PodUID, built, slot)
	}
	if found, ok, err := g.r.FindTaskProcess(g.ctx, task, 1); err != nil || ok {
		t.Fatalf("the process of %s in pod %s, which was built without its role = %+v, %t, %v; want no process and no error",
			task, loc.Sandbox.PodUID, found, ok, err)
	}
	if found, ok, err := g.r.FindTaskProcess(g.ctx, rootToken, 1); err == nil || ok {
		t.Fatalf("the process of %s, whose role pod %s holds and whose launcher never reported = %+v, %t, %v; want the error that its launcher has not reported",
			rootToken, loc.Sandbox.PodUID, found, ok, err)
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

func TestSandboxTaskScopeEndTakesThePodEndALaunchRecordedForItsExactPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	g.editPod(loc.Sandbox.Name, "the kubelet to evict the original pod", func(pod *corev1.Pod) {
		pod.Status.Phase, pod.Status.Reason, pod.Status.Message = corev1.PodFailed, evictedReason, evictedMessage
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  loc.Sandbox.Container,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}},
		}}
	})
	replacement := g.recreatePod(loc.Sandbox.Name, loc.Sandbox.PodUID)
	if proven, err := g.r.TaskScopeEnd(g.ctx, loc, spec.Generation); proven || err == nil {
		t.Fatalf("pod %s replaced the evicted pod %s with no record of its end, and the scope end reads %t, %v; want the refusal",
			replacement, loc.Sandbox.PodUID, proven, err)
	}
	stored, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, loc.Sandbox.Name)
	if err != nil {
		t.Fatal(err)
	}
	recording := stored.(*unstructured.Unstructured).DeepCopy()
	annotations := recording.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[endedPodAnnotation], annotations[endedPodEndAnnotation] = loc.Sandbox.PodUID, runtime.PodEnd(evictedReason, evictedMessage)
	recording.SetAnnotations(annotations)
	if err := g.dyn.Tracker().Update(sandboxGVR, recording, testNamespace); err != nil {
		t.Fatal(err)
	}
	wrong := loc
	otherPod := *loc.Sandbox
	otherPod.PodUID = "a-different-pod-uid"
	wrong.Sandbox = &otherPod
	wrong.Incarnation = runtime.SandboxIncarnation(otherPod.PodUID, spec.Generation)
	if proven, err := g.r.TaskScopeEnd(g.ctx, wrong, spec.Generation); proven || err == nil {
		t.Fatalf("the record of pod %s's end certified the scope in pod %s: %t, %v", loc.Sandbox.PodUID, otherPod.PodUID, proven, err)
	}
	if proven, err := g.r.TaskScopeEnd(g.ctx, loc, spec.Generation); err != nil || !proven {
		t.Fatalf("the Sandbox records that pod %s was evicted before a launch replaced it with pod %s, and the scope end of task %s there reads %t, %v; want the scope ended",
			loc.Sandbox.PodUID, replacement, loc.Claim, proven, err)
	}
	if err := g.r.StopTaskScope(g.ctx, loc, spec.Generation); err != nil {
		t.Fatalf("release task %s on the recorded end of its pod: %v", loc.Claim, err)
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
