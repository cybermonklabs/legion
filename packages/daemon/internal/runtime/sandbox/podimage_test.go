package sandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var podImageNames = map[runtime.PodImage]string{
	runtime.PodImageUnread:     "unread",
	runtime.PodImageConfigured: "configured",
	runtime.PodImageOther:      "other",
}

func TestTheImageReadAnswersThreeWays(t *testing.T) {
	t.Parallel()
	images := func(init, own string) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			for i := range p.Spec.InitContainers {
				p.Spec.InitContainers[i].Image = init
			}
			for i := range p.Spec.Containers {
				p.Spec.Containers[i].Image = own
			}
		}
	}
	runs := func(init, own string) func(*corev1.Pod) bool {
		return func(p *corev1.Pod) bool {
			if p == nil || len(p.Spec.InitContainers) == 0 || len(p.Spec.Containers) == 0 {
				return false
			}
			for _, c := range p.Spec.InitContainers {
				if c.Image != init {
					return false
				}
			}
			for _, c := range p.Spec.Containers {
				if c.Image != own {
					return false
				}
			}
			return true
		}
	}
	for _, tc := range []struct {
		name   string
		issue  string
		change func(t *testing.T, g *rig, name string)
		want   runtime.PodImage
	}{
		{
			name: "every container of the pod runs the configured image",
			change: func(t *testing.T, g *rig, name string) {
				g.eventually("the pod store to hold the launched pod on the configured image", func() bool {
					return runs(testImage, testImage)(g.r.storedPod(name))
				})
			},
			want: runtime.PodImageConfigured,
		},
		{
			name: "every container of the pod runs another image",
			change: func(t *testing.T, g *rig, name string) {
				g.update(g.pod(name), images(nextImage, nextImage))
				g.eventually("the pod store to hold the pod on another image", func() bool {
					return runs(nextImage, nextImage)(g.r.storedPod(name))
				})
			},
			want: runtime.PodImageOther,
		},
		{
			name: "an init container alone runs another image",
			change: func(t *testing.T, g *rig, name string) {
				g.update(g.pod(name), images(nextImage, testImage))
				g.eventually("the pod store to hold the pod with its init container on another image", func() bool {
					return runs(nextImage, testImage)(g.r.storedPod(name))
				})
			},
			want: runtime.PodImageOther,
		},
		{
			name: "unread: the issue holds no Sandbox",
			change: func(t *testing.T, g *rig, name string) {
				if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name); err != nil {
					t.Fatal(err)
				}
				g.eventually("the sandbox store to see the Sandbox gone, with its pod still there", func() bool {
					s, err := g.r.storedSandbox(name)
					return err == nil && s == nil && runs(testImage, testImage)(g.r.storedPod(name))
				})
			},
			want: runtime.PodImageUnread,
		},
		{
			name: "unread: the Sandbox holds no pod",
			change: func(t *testing.T, g *rig, name string) {
				g.setHold(true)
				if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
					t.Fatal(err)
				}
				g.eventually("the pod store to see the pod gone", func() bool { return g.r.storedPod(name) == nil })
			},
			want: runtime.PodImageUnread,
		},
		{
			name: "unread: the pod of the Sandbox's name is a pod the Sandbox does not own",
			change: func(t *testing.T, g *rig, name string) {
				const foreign = types.UID("uid-sandbox-of-another-launch")
				g.update(g.pod(name), func(p *corev1.Pod) { p.OwnerReferences[0].UID = foreign })
				g.eventually("the pod store to hold the pod under another owner", func() bool {
					p := g.r.storedPod(name)
					return p != nil && len(p.OwnerReferences) > 0 && p.OwnerReferences[0].UID == foreign
				})
			},
			want: runtime.PodImageUnread,
		},
		{
			name: "unread: the pod has ended",
			change: func(t *testing.T, g *rig, name string) {
				g.editPod(name, "the pod store to hold the pod failed", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
			},
			want: runtime.PodImageUnread,
		},
		{
			name: "unread: no Sandbox name can be built from the key", issue: "not-an-issue-key",
			want: runtime.PodImageUnread,
		},
		{
			name: "unread: the store read of the Sandbox fails, through storedSandbox, on a Sandbox the daemon cannot decode",
			change: func(t *testing.T, g *rig, name string) {
				object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
				if err != nil {
					t.Fatal(err)
				}
				undecodable := object.(*unstructured.Unstructured).DeepCopy()
				if err := unstructured.SetNestedField(undecodable.Object, int64(7), "spec", "operatingMode"); err != nil {
					t.Fatal(err)
				}
				if err := g.dyn.Tracker().Update(sandboxGVR, undecodable, testNamespace); err != nil {
					t.Fatal(err)
				}
				g.eventually("the sandbox store to hold a Sandbox it cannot decode, with its pod still there", func() bool {
					_, err := g.r.storedSandbox(name)
					return err != nil && runs(testImage, testImage)(g.r.storedPod(name))
				})
			},
			want: runtime.PodImageUnread,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			if tc.change != nil {
				tc.change(t, g, loc.Sandbox.Name)
			}
			issue := tc.issue
			if issue == "" {
				issue = testTree
			}
			if got := g.r.IssuePodImage(issue); got != tc.want {
				t.Fatalf("IssuePodImage(%q) = %s, want %s", issue, podImageNames[got], podImageNames[tc.want])
			}
		})
	}
}

func TestWorkerImageReferenceIsTheImageOfTheLocatorsPod(t *testing.T) {
	t.Parallel()
	planner, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	l, err := planner.prepareCheckout(rootSpec(t), workspace.Checkout{}, "review")
	if err != nil {
		t.Fatal(err)
	}
	s := planner.sandboxManifest(l)
	s.UID, s.CreationTimestamp = "uid-sandbox-keyed", metav1.NewTime(rigNow)
	s.Spec.PodTemplate, s.Spec.OperatingMode = planner.podTemplate(l), modeRunning
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	pod := podObject(l.name, "uid-pod-keyed", string(s.UID), s.Spec.PodTemplate.Metadata.Labels, runningStatus())
	pod.Spec.Containers = []corev1.Container{{Name: runtime.IssuePodContainer, Image: nextImage}}
	g := newRig(t, []k8sruntime.Object{u, pod})
	shared := g.spawn(workerSpec(t))
	g.eventually("the keyed session's pod", func() bool { return g.r.storedPod(l.name) != nil })
	keyed := g.r.locatorForPod(l, "uid-pod-keyed")
	if keyed.Sandbox.Name == shared.Sandbox.Name {
		t.Fatalf("the keyed session shares the issue's pod %s", shared.Sandbox.Name)
	}
	var reader runtime.WorkerImageReader = g.r
	if image, ok := reader.WorkerImageReference(keyed); !ok || image != nextImage {
		t.Fatalf("the keyed session's worker image = %q, %v; want its own pod's %q", image, ok, nextImage)
	}
	if image, ok := reader.WorkerImageReference(shared); !ok || image == nextImage {
		t.Fatalf("the shared session's worker image = %q, %v; want the issue pod's own image", image, ok)
	}
	replaced := keyed
	replaced.Sandbox.PodUID = "a-pod-that-is-gone"
	if image, ok := reader.WorkerImageReference(replaced); ok || image != "" {
		t.Fatalf("a replaced pod's worker image = %q, %v; want no image", image, ok)
	}
}
