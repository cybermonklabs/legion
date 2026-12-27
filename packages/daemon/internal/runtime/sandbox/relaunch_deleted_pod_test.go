package sandbox

import (
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARelaunchAdoptsThePodTheControllerMadeAgainFromTheTemplateItHolds(t *testing.T) {
	t.Parallel()
	name := SandboxName(childToken)
	var armed, picked, suspended, running, confirmed atomic.Bool
	first, rest := make(chan struct{}), make(chan struct{})
	var firstOnce, restOnce sync.Once
	openFirst := func() { firstOnce.Do(func() { close(first) }) }
	openRest := func() { restOnce.Do(func() { close(rest) }) }
	t.Cleanup(func() { openFirst(); openRest() })
	gate := func(event watch.Event) bool {
		pod, ok := event.Object.(*corev1.Pod)
		switch {
		case !armed.Load() || !ok || pod.Name != name:
		case !picked.Load():
			if event.Type == watch.Added {
				picked.Store(true)
				<-first
			}
		default:
			<-rest
		}
		return false
	}
	g := newRig(t, nil, withOptions(keptVolumes(SandboxGVisor, childIssue)), func(g *rig, _ *Options) {
		g.kube.PrependWatchReactor("pods", func(a k8stesting.Action) (bool, watch.Interface, error) {
			var opts metav1.ListOptions
			if w, ok := a.(k8stesting.WatchActionImpl); ok {
				opts = w.ListOptions
			}
			inner, err := g.kube.Tracker().Watch(podsGVR, a.GetNamespace(), opts)
			if err != nil {
				return true, nil, err
			}
			return true, holdEvents(inner, nil, gate), nil
		})
	})
	spec := childSpec(t)
	loc := g.spawn(spec)

	apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
	bound := testwait.Remaining(t)
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		patch := a.(k8stesting.PatchAction)
		if !armed.Load() || patch.GetName() != name {
			return false, nil, nil
		}
		switch body := string(patch.GetPatch()); {
		case modePatched(t, body, modeSuspended) && suspended.CompareAndSwap(false, true):
			handled, object, err := apply(a)
			if !testwait.Holds(bound, testwait.Poll, func() bool { return g.pod(name) == nil }) {
				t.Errorf("the controller stand-in did not delete the pod %s of the suspended Sandbox", name)
			}
			return handled, object, err
		case modePatched(t, body, modeRunning) && running.CompareAndSwap(false, true):
			handled, object, err := apply(a)
			openFirst()
			return handled, object, err
		}
		return false, nil, nil
	})
	g.kube.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if running.Load() && a.GetSubresource() == "" && a.(k8stesting.GetAction).GetName() == name && confirmed.CompareAndSwap(false, true) {
			openRest()
			g.hold.Store(false)
		}
		return false, nil, nil
	})

	armed.Store(true)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	var recreated types.UID
	g.eventually("the controller to make the evicted pod again while the pod store holds no pod", func() bool {
		pod := g.pod(name)
		if pod == nil || string(pod.UID) == loc.Sandbox.PodUID {
			return false
		}
		recreated = pod.UID
		return g.r.storedPod(name) == nil
	})
	g.setHold(true)
	next := g.resumeNext(loc, &spec)
	openRest()
	g.hold.Store(false)
	if next.Sandbox.PodUID != string(recreated) {
		t.Fatalf("the relaunch started in %s, want the pod the controller made again from the template the Sandbox holds, %s, adopted: no write ended it",
			next.Sandbox.PodUID, recreated)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the relaunch asked to evict %v, want nothing: the pod it found is built from the current template", evicted)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != next.Sandbox.PodUID {
		t.Fatalf("after the relaunch the issue's pod is %+v, want the relaunch's %s", pod, next.Sandbox.PodUID)
	}
}
