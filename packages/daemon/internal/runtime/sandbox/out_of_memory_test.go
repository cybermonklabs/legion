package sandbox

import (
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	outOfMemoryEnd = corev1.ContainerStateTerminated{ExitCode: 128, Reason: "OOMKilled"}
	erroredEnd     = corev1.ContainerStateTerminated{ExitCode: 128, Reason: "Error"}
)

func endedContainer(name string, end corev1.ContainerStateTerminated) corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Terminated: &end}}
}

func restartedContainer(name string, end corev1.ContainerStateTerminated) corev1.ContainerStatus {
	return corev1.ContainerStatus{
		Name: name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		RestartCount: 1, LastTerminationState: corev1.ContainerState{Terminated: &end},
	}
}

func oneContainerStatus(phase corev1.PodPhase, container corev1.ContainerStatus) corev1.PodStatus {
	return corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{container}}
}

func TestTheRolesContainerOutOfMemoryEndIsMarkedOnTheRolesItCut(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	ended := func(end corev1.ContainerStateTerminated) corev1.ContainerStatus {
		return endedContainer(runtime.IssuePodContainer, end)
	}
	restarted := func(end corev1.ContainerStateTerminated) corev1.ContainerStatus {
		return restartedContainer(runtime.IssuePodContainer, end)
	}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels),
		podObject(name, recorded, sandboxUID, labels, oneContainerStatus(corev1.PodRunning, ended(outOfMemoryEnd)))}, withoutController())
	for _, tc := range []struct {
		name      string
		phase     corev1.PodPhase
		container corev1.ContainerStatus
		launcher  *shimwire.LauncherState
		want      bool
	}{
		{"the container was ended OOMKilled", corev1.PodRunning, ended(outOfMemoryEnd), nil, true},
		{"the kubelet restarted it and the role's launcher reports no child", corev1.PodRunning, restarted(outOfMemoryEnd), &shimwire.LauncherState{}, true},
		{"the pod itself ended with its container OOMKilled", corev1.PodFailed, ended(outOfMemoryEnd), nil, true},
		{"the role's launcher reports the recorded generation's own exit", corev1.PodRunning, restarted(outOfMemoryEnd),
			&shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 1}}, false},
		{"the container was ended with reason Error at the same exit code", corev1.PodRunning, ended(erroredEnd), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.update(g.pod(name), func(p *corev1.Pod) { p.Status = oneContainerStatus(tc.phase, tc.container) })
			g.eventually("the pod store to see "+tc.name, func() bool {
				pod := g.r.storedPod(name)
				if pod == nil || pod.Status.Phase != tc.phase {
					return false
				}
				status := containerStatus(pod, runtime.IssuePodContainer)
				return status != nil && reflect.DeepEqual(*status, tc.container)
			})
			if tc.launcher != nil {
				g.reportLauncher(workerToken, *tc.launcher)
			}
			obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if obs.Kind != runtime.Gone || obs.OutOfMemory != tc.want {
				t.Fatalf("%s OutOfMemory=%t %q, want Gone OutOfMemory=%t", obs.Kind, obs.OutOfMemory, obs.Detail, tc.want)
			}
		})
	}
}

func TestNativeScopeEndAfterRolesContainerRestartNeedsLauncherProof(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	container := restartedContainer(runtime.IssuePodContainer, outOfMemoryEnd)
	container.State.Running.StartedAt = metav1.NewTime(rigNow)
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels),
		podObject(name, recorded, sandboxUID, labels, oneContainerStatus(corev1.PodRunning, container))}, withoutController())
	loc := rolesLocator(workerToken, recorded)
	generation := loc.Sandbox.Generation
	beforeRestart := rigNow.Add(-time.Minute)
	check := func(label string, launchRecordedAt *time.Time, want bool) {
		t.Helper()
		ended, err := g.r.NativeTaskScopeEnd(g.ctx, loc, generation, launchRecordedAt)
		if err != nil || ended != want {
			t.Fatalf("%s: native scope ended %t, error %v, want ended %t", label, ended, err, want)
		}
	}
	g.r.launchers.Accept(workerToken, launcherIssue(workerToken), time.Time{},
		shimwire.LauncherHello{PodUID: recorded, LauncherID: "launcher-after-restart"})
	check("launcher has yet to send its state", &beforeRestart, false)

	g.reportLauncher(workerToken, shimwire.LauncherState{})
	obs, err := g.r.Probe(g.ctx, loc)
	if err != nil || obs.Kind != runtime.Gone || !obs.OutOfMemory {
		t.Fatalf("the observer did not identify the restarted container's exit: %+v, %v", obs, err)
	}
	check("no receipt for this launch", nil, false)
	check("launch and container restart share the same timestamp", &rigNow, false)
	check("empty launcher in a container started after the launch receipt", &beforeRestart, false)

	g.reportLauncher(workerToken, shimwire.LauncherState{
		Child:    &shimwire.LauncherChild{Generation: generation, PID: 42},
		LastExit: &shimwire.LauncherExit{Generation: generation},
	})
	check("a later node timestamp does not override a child still draining", &beforeRestart, false)

	g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation}})
	check("an exit without a scope receipt", &beforeRestart, false)

	g.reportLauncher(workerToken, shimwire.LauncherState{})
	g.update(g.pod(name), func(p *corev1.Pod) { p.Spec.ShareProcessNamespace = new(true) })
	check("restart cannot prove drain when the Pod shares the process namespace", &beforeRestart, false)
	g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation, ScopeEnded: true}})
	check("the launcher confirms the exact generation ended", &beforeRestart, true)
}

func TestAnOutOfMemoryEndOutsideTheRolesContainerIsNotMarked(t *testing.T) {
	t.Parallel()
	t.Run("an init container", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		ended := endedContainer(initContainer, outOfMemoryEnd)
		ended.RestartCount = initRestartGrace + 1
		g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodPending
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{ended}
		})
		g.eventually("the pod store to see the failed init", func() bool {
			p := g.r.storedPod(loc.Sandbox.Name)
			if p == nil {
				return false
			}
			_, failed := failedInit(p)
			return failed != nil
		})
		obs, err := g.r.Probe(g.ctx, loc)
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if obs.Kind != runtime.Gone || obs.OutOfMemory {
			t.Fatalf("%s OutOfMemory=%t %q, want Gone unmarked: the init container ran before any role's process", obs.Kind, obs.OutOfMemory, obs.Detail)
		}
	})
	for _, tc := range []struct {
		name      string
		container corev1.ContainerStatus
	}{
		{"the controller's own container, ended", endedContainer(runtime.ControllerPodContainer, outOfMemoryEnd)},
		{"the controller's own container, restarted by the kubelet", restartedContainer(runtime.ControllerPodContainer, outOfMemoryEnd)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(controllerSpec(t))
			g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) {
				p.Status = oneContainerStatus(corev1.PodRunning, tc.container)
			})
			g.eventually("the pod store to see "+tc.name, func() bool {
				p := g.r.storedPod(loc.Sandbox.Name)
				if p == nil {
					return false
				}
				status := containerStatus(p, runtime.ControllerPodContainer)
				return status != nil && reflect.DeepEqual(*status, tc.container)
			})
			g.reportLauncher(controllerToken, shimwire.LauncherState{})
			obs, err := g.r.Probe(g.ctx, loc)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if obs.Kind != runtime.Gone || obs.OutOfMemory {
				t.Fatalf("%s OutOfMemory=%t %q, want Gone unmarked: the controller's pod runs no role of an issue", obs.Kind, obs.OutOfMemory, obs.Detail)
			}
		})
	}
}
