package sandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestWorkerImageReferenceIsTheRunningPodImage(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	var reader runtime.WorkerImageReader = g.r
	name := loc.Sandbox.Name
	g.update(g.pod(name), func(p *corev1.Pod) {
		for i := range p.Spec.Containers {
			if p.Spec.Containers[i].Name == runtime.IssuePodContainer {
				p.Spec.Containers[i].Image = nextImage
			}
		}
	})
	g.eventually("the worker image to change", func() bool {
		p := g.r.storedPod(name)
		for _, c := range p.Spec.Containers {
			if c.Name == runtime.IssuePodContainer {
				return c.Image == nextImage
			}
		}
		return false
	})
	if image, ok := reader.WorkerImageReference(loc); !ok || image != nextImage {
		t.Fatalf("worker image = %q, %v; want running image %q", image, ok, nextImage)
	}
	missing := loc
	sandbox := *loc.Sandbox
	sandbox.PodUID = "missing-pod"
	missing.Sandbox = &sandbox
	missing.Incarnation = runtime.SandboxIncarnation(sandbox.PodUID, sandbox.Generation)
	if image, ok := reader.WorkerImageReference(missing); ok || image != "" {
		t.Fatalf("missing pod image = %q, %v; want no image", image, ok)
	}
}

func TestWorkerImageReferenceReadsTheLocatorsTaskPod(t *testing.T) {
	t.Parallel()
	g, keyed := keyedPodFixture(t)
	shared := g.spawn(rootSpec(t))
	var reader runtime.WorkerImageReader = g.r
	if image, ok := reader.WorkerImageReference(keyed); !ok || image != nextImage {
		t.Errorf("task pod's worker image = %q, %v; want %q", image, ok, nextImage)
	}
	if image, ok := reader.WorkerImageReference(shared); !ok || image != testImage {
		t.Errorf("issue pod's worker image = %q, %v; want %q", image, ok, testImage)
	}
}
