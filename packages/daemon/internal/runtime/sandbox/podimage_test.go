package sandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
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
	if image, ok := reader.WorkerImageReference(testTree); !ok || image != nextImage {
		t.Fatalf("worker image = %q, %v; want running image %q", image, ok, nextImage)
	}
	if image, ok := reader.WorkerImageReference("NO-SUCH-1"); ok || image != "" {
		t.Fatalf("missing pod image = %q, %v; want no image", image, ok)
	}
}
