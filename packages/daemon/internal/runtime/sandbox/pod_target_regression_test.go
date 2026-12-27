package sandbox

import (
	"context"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"
)

func TestIssuePodReplacementAppliesOnlyToTheAuthorizedIdentity(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "same Pod"
		if replace {
			name = "Pod identity changed"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
			loc := g.spawn(workerSpec(t))
			name, oldUID := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
			const replacementUID types.UID = "replacement-pod"
			var called bool
			_, err := g.r.ReplaceIssuePod(g.ctx, testTree, string(oldUID), func(context.Context) error {
				called = true
				if !replace {
					return nil
				}
				stored, err := g.kube.Tracker().Get(podsGVR, testNamespace, name)
				if err != nil {
					return err
				}
				pod := stored.(*corev1.Pod).DeepCopy()
				if pod.UID != oldUID {
					t.Fatalf("fixture current pod = %s, want %s", pod.UID, oldUID)
				}
				pod.UID = replacementUID
				return g.kube.Tracker().Update(podsGVR, pod, testNamespace)
			})
			if err != nil || !called {
				t.Fatalf("replace returned %v, callback called=%t", err, called)
			}
			pod := g.pod(name)
			if replace {
				if pod == nil || pod.UID != replacementUID || g.sandbox(name).mode() != modeRunning {
					t.Fatalf("current Pod was not preserved after its identity changed: pod=%v sandbox mode=%s", pod, g.sandbox(name).mode())
				}
				return
			}
			if s := g.sandbox(name); s.mode() != modeRunning || s.Annotations[roundDisplacedAnnotation] != string(oldUID) {
				t.Fatalf("the round's decision over the authorized Pod left the Sandbox %s naming %q, want it running and naming %s for the next launch",
					s.mode(), s.Annotations[roundDisplacedAnnotation], oldUID)
			}
			resumed := resumeTester(t, g, g.r, loc)
			if pod := g.pod(name); resumed.Sandbox.PodUID == string(oldUID) || pod == nil || pod.UID == oldUID {
				t.Fatalf("the authorized Pod %s survived the launch after its replacement: the tester runs in %s, the Sandbox holds %v",
					oldUID, resumed.Sandbox.PodUID, pod)
			}
		})
	}
}

// TestFakeTrackerEnforcesDeleteUIDPrecondition is an instrument control: a
// fixture that ignored preconditions would let every replacement test pass
// against behaviour the real API server does not have.
func TestFakeTrackerEnforcesDeleteUIDPrecondition(t *testing.T) {
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	enforcePodDeletePreconditions(g)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
	wrong := types.UID("not-the-pod")
	err := g.kube.CoreV1().Pods(testNamespace).Delete(g.ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &wrong}})
	if err == nil {
		t.Fatalf("delete with the wrong UID precondition succeeded; the fake does not enforce preconditions")
	}
	if pod := g.pod(name); pod == nil || pod.UID != uid {
		t.Fatalf("after a refused delete the pod is %v, want it untouched with UID %s", pod, uid)
	}
	t.Logf("wrong-UID delete refused: %v", err)
	if err := g.kube.CoreV1().Pods(testNamespace).Delete(g.ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil {
		t.Fatalf("delete with the right UID precondition failed: %v", err)
	}
	if pod := g.pod(name); pod != nil {
		t.Fatalf("after the right-UID delete the pod is still %v", pod)
	}
}

// enforcePodDeletePreconditions makes the fake API server refuse a pod delete
// whose UID precondition does not match the stored pod, as the real API server
// does with 409 Conflict. The fake clientset does not enforce preconditions on
// its own: TestFakeTrackerEnforcesDeleteUIDPrecondition failed without this.
func enforcePodDeletePreconditions(g *rig) {
	g.kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		del := action.(k8stesting.DeleteAction)
		pre := del.GetDeleteOptions().Preconditions
		if pre == nil || pre.UID == nil {
			return false, nil, nil
		}
		stored, err := g.kube.Tracker().Get(podsGVR, del.GetNamespace(), del.GetName())
		if err != nil {
			return true, nil, err
		}
		if pod := stored.(*corev1.Pod); pod.UID != *pre.UID {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, del.GetName(),
				fmt.Errorf("precondition failed: UID in precondition: %s, UID in object meta: %s", *pre.UID, pod.UID))
		}
		return false, nil, nil
	})
}
