package sandbox

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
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
