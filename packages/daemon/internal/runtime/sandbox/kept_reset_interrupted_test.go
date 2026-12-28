package sandbox

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestAKeptVolumeIsResetAfterALaunchThatStoppedBeforeTheReset(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withTestBootTimeout())
	old := g.spawn(workerSpec(t))
	if err := g.r.Stop(g.ctx, old); err != nil {
		t.Fatal(err)
	}
	edit := func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{
			Name: initContainer, RestartCount: initRestartGrace + 1,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}}
	}
	g.editPod(name, "the pod store to see the failed workspace-init", edit)
	before := g.sandbox(name)
	if before.mode() != modeRunning {
		t.Fatalf("the issue's Sandbox is %s before the launch, want Running", before.mode())
	}

	var deletes atomic.Int32
	g.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.DeleteAction).GetName() != name || deletes.Add(1) > 1 {
			return false, nil, nil
		}
		return true, nil, errors.New("the launch stops at its delete of the Sandbox")
	})
	spec := workerSpec(t)
	spec.Generation = 2
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "the launch stops at its delete") {
		t.Fatalf("the first launch = %v, want it stopped after its suspension over the failed pod and before the reset", err)
	}
	if s := g.sandbox(name); s == nil || s.UID != before.UID || s.mode() != modeSuspended || s.Annotations[volumeResetAnnotation] == "" {
		t.Fatalf("after the first launch the issue's Sandbox is %+v, want %s Suspended, not yet replaced, and carrying the reset mark", s, before.UID)
	}
	reset := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
	if evicted, suspended := evictionsOf(g), suspensionsOf(g, name); len(evicted) != 0 || len(suspended) != 1 || suspended[0][volumeResetAnnotation] != reset {
		t.Fatalf("the first launch asked to evict %v and sent suspensions %v, want no eviction and one suspension whose reset mark is %q, over only the failed pod %s", evicted, suspended, reset, old.Sandbox.PodUID)
	}
	g.eventually("the pod store to lose the failed pod once the suspension ended it", func() bool { return g.r.storedPod(name) == nil })

	g.clearActions()
	spec.Generation = 3
	g.spawn(spec)
	if s := g.sandbox(name); s == nil || s.UID == before.UID {
		t.Fatalf("the next launch kept the Sandbox %s, whose kept volume failed workspace-init in pod %s: the fault reaches a second pod (writes %v)",
			before.UID, old.Sandbox.PodUID, sandboxRemakes(g, name))
	}

	t.Run("the launch stopped at its first write after the reset mark", func(t *testing.T) {
		g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		old := g.spawn(workerSpec(t))
		if err := g.r.Stop(g.ctx, old); err != nil {
			t.Fatal(err)
		}
		g.editPod(name, "the pod store to see the failed workspace-init", edit)
		before := g.sandbox(name)
		if before.mode() != modeRunning {
			t.Fatalf("the issue's Sandbox is %s before the launch, want Running", before.mode())
		}
		var marked, stopped, restarted atomic.Bool
		stop := func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if !slices.Contains([]string{"create", "update", "patch", "delete"}, a.GetVerb()) || restarted.Load() {
				return false, nil, nil
			}
			if !marked.Load() {
				if patch, ok := a.(k8stesting.PatchAction); ok && a.GetResource().Resource == "sandboxes" && patch.GetName() == name &&
					strings.Contains(string(patch.GetPatch()), volumeResetAnnotation) {
					marked.Store(true)
				}
				return false, nil, nil
			}
			stopped.Store(true)
			return true, nil, errors.New("the launch stops at its first write after the reset mark")
		}
		g.dyn.PrependReactor("*", "*", stop)
		g.kube.PrependReactor("*", "*", stop)
		spec := workerSpec(t)
		spec.Generation = 2
		g.launcher(spec.Claim)
		_, err := g.r.Spawn(g.ctx, spec)
		restarted.Store(true)
		if err == nil || !stopped.Load() {
			t.Fatalf("the first launch = %v (stopped %t), want it stopped at its first write after the reset mark", err, stopped.Load())
		}
		if s := g.sandbox(name); s == nil || s.UID != before.UID || s.mode() != modeRunning || s.Annotations[volumeResetAnnotation] == "" {
			t.Fatalf("after the first launch the issue's Sandbox is %+v, want %s Running, not yet replaced, and carrying the reset mark", s, before.UID)
		}
		if pod := g.pod(name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
			t.Fatalf("after the first launch the pod is %v, want the failed pod %s untouched: its suspension was the write that stopped", pod, old.Sandbox.PodUID)
		}

		g.clearActions()
		spec.Generation = 3
		g.spawn(spec)
		if s := g.sandbox(name); s == nil || s.UID == before.UID {
			t.Fatalf("the next launch kept the Sandbox %s, whose kept volume failed workspace-init in pod %s: the fault reaches a second pod (writes %v)",
				before.UID, old.Sandbox.PodUID, sandboxRemakes(g, name))
		}
	})

	t.Run("the launch into a Sandbox already Suspended stopped at its delete", func(t *testing.T) {
		first := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		old := first.spawn(workerSpec(t))
		if err := first.r.Stop(first.ctx, old); err != nil {
			t.Fatal(err)
		}
		first.editPod(name, "the pod store to see the failed workspace-init", edit)
		g, copied := first.suspendedCopy(name, withOptions(keptVolumes(SandboxMicroVM)), withTestBootTimeout())
		g.eventually("the pod store to hold the failed pod", func() bool { return g.r.storedPod(name) != nil })
		var deletes atomic.Int32
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.PatchAction).GetName() == name {
				_ = g.kube.Tracker().Delete(podsGVR, testNamespace, name)
			}
			return false, nil, nil
		})
		g.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.DeleteAction).GetName() != name || deletes.Add(1) > 1 {
				return false, nil, nil
			}
			return true, nil, errors.New("the launch stops at its delete of the Sandbox")
		})
		spec := workerSpec(t)
		spec.Generation = 2
		if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "the launch stops at its delete") {
			t.Fatalf("the first launch = %v, want it stopped at its delete of the Sandbox", err)
		}
		if s := g.sandbox(name); s == nil || s.UID != copied.GetUID() {
			t.Fatalf("after the first launch the issue's Sandbox is %+v, want %s not yet replaced", s, copied.GetUID())
		}
		g.eventually("the pod store to lose the failed pod", func() bool { return g.r.storedPod(name) == nil })

		g.clearActions()
		spec.Generation = 3
		start := time.Now()
		_, _ = g.r.Spawn(g.ctx, spec)
		if elapsed := time.Since(start); elapsed > time.Minute {
			t.Fatalf("the next launch took %s, want it bounded by the two-second boot timeout", elapsed)
		}
		if s := g.sandbox(name); s == nil || s.UID == copied.GetUID() {
			t.Fatalf("the next launch kept the Sandbox %s, whose kept volume failed workspace-init in pod %s: the fault reaches a second pod (writes %v)",
				copied.GetUID(), old.Sandbox.PodUID, sandboxRemakes(g, name))
		}
	})
}
