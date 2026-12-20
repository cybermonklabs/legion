package sandbox

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// IssuePodContract answers the contract the live pod of an issue's Sandbox records its maker at,
// and whether a pod a launch would keep is there to read, by the one reading relaunch keeps a pod
// by (podLiveness): a launch then keeps that pod, so the daemon reads the features that pod
// supports from its record, and a pod the launch would replace is none. Each row is a fresh rig
// with the issue's pod launched, changed in one way: a Sandbox whose template records the contract
// and one whose template records none, both live; a suspended Sandbox, an ended pod and a pod whose init
// container failed, none live; and a pod its node has not started past the boot timeout, which a
// launch replaces on an ephemeral volume and keeps on a kept volume within the kept volume's
// longer bound (startBound), and replaces on a kept volume past that bound too.
func TestTheIssuePodsContractIsReadAsALaunchKeepsThePod(t *testing.T) {
	t.Parallel()
	const boot = 120 * time.Second
	for _, tc := range []struct {
		name string
		// unstarted is how long after its creation the read finds a pod its node never started,
		// 0 for a pod that started; kept is whether the issue keeps its volume.
		unstarted time.Duration
		kept      bool
		// change is what the row does to the launched Sandbox or pod, named name.
		change          func(t *testing.T, g *rig, name string)
		live, annotated bool
	}{
		{name: "a live pod whose Sandbox records the contract", live: true, annotated: true},
		{
			name: "a live pod whose Sandbox records no contract",
			change: func(t *testing.T, g *rig, name string) {
				editStoredSandbox(t, g, name, "its template's contract taken out", func(u *unstructured.Unstructured) {
					unstructured.RemoveNestedField(u.Object, "spec", "podTemplate", "metadata", "annotations", contractAnnotation)
				}, func(u *unstructured.Unstructured) bool {
					_, present, _ := unstructured.NestedString(u.Object, "spec", "podTemplate", "metadata", "annotations", contractAnnotation)
					return !present
				})
			},
			live: true,
		},
		{
			name: "a suspended Sandbox",
			change: func(t *testing.T, g *rig, name string) {
				editStoredSandbox(t, g, name, "suspended", func(u *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(u.Object, modeSuspended, "spec", "operatingMode")
				}, func(u *unstructured.Unstructured) bool {
					mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
					return mode == modeSuspended
				})
			},
		},
		{
			name: "an ended pod",
			change: func(t *testing.T, g *rig, name string) {
				g.editPod(name, "the pod store to hold the pod failed", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
			},
		},
		{
			name: "a pod whose init container failed",
			change: func(t *testing.T, g *rig, name string) {
				g.editPod(name, "the pod store to hold the failed init container", func(p *corev1.Pod) {
					p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: initContainer, RestartCount: initRestartGrace + 1,
						State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}}}
				})
			},
		},
		{name: "a pod on an ephemeral volume its node has not started 3 minutes after its creation", unstarted: 3 * time.Minute},
		{name: "a pod on a kept volume its node has not started 5 minutes after its creation", unstarted: 5 * time.Minute, kept: true, live: true, annotated: true},
		{name: "a pod on a kept volume its node has not started 8 minutes after its creation", unstarted: 8 * time.Minute, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) {
				keptVolumes(SandboxMicroVM, childIssue)(o)
				o.BootTimeout = boot
			}))
			spec, issue := childSpec(t), childIssue
			if tc.kept {
				spec, issue = workerSpec(t), testTree
			}
			name := SandboxName(spec.Claim)
			var pod string
			if tc.unstarted > 0 {
				g.autoStart.Store(false)
				awaitingItsRoleLauncher(t, g, spec)
				unstarted := g.pod(name)
				g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
				g.eventually("the store to see the pod on its node", func() bool {
					stored := g.r.storedPod(name)
					return stored != nil && stored.Spec.NodeName == unstartedNode
				})
				if kept := ownsKeptVolume(g.sandbox(name)); kept != tc.kept {
					t.Fatalf("the issue's Sandbox owns a kept volume: %t, want %t", kept, tc.kept)
				}
				g.advance(tc.unstarted)
				pod = string(unstarted.UID)
			} else {
				pod = g.spawn(spec).Sandbox.PodUID
			}
			if tc.change != nil {
				tc.change(t, g, name)
			}
			contract, live := g.r.IssuePodContract(issue)
			if live != tc.live {
				t.Fatalf("IssuePodContract(%s) = %+v, live %t; want live %t", issue, contract, live, tc.live)
			}
			if !live {
				return
			}
			if contract.Pod != pod || contract.Present != tc.annotated || (contract.Recorded != "") != tc.annotated {
				t.Fatalf("IssuePodContract(%s) = %+v; want pod %s, the contract present %t", issue, contract, pod, tc.annotated)
			}
		})
	}
}

// editStoredSandbox rewrites the Sandbox name in the API's tracker with edit and waits until the
// runtime's store holds what stored checks, which what says.
func editStoredSandbox(t *testing.T, g *rig, name, what string, edit func(*unstructured.Unstructured), stored func(*unstructured.Unstructured) bool) {
	t.Helper()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	next := object.(*unstructured.Unstructured).DeepCopy()
	edit(next)
	if err := g.dyn.Tracker().Update(sandboxGVR, next, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to hold the Sandbox "+what, func() bool {
		u, err := g.r.storedObject(name)
		return err == nil && u != nil && stored(u)
	})
}
