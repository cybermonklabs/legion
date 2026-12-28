package sandbox

import (
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func TestALaunchRefusesAPodBuiltFromATemplateWhoseMetadataItsOwnDoesNotCarry(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOver(t, microVMChanged(func(m *MicroVM) { m.DefaultMemory = 512 }), withOptions(sandboxBlock(SandboxMicroVM)))
	name := loc.Sandbox.Name
	was := g.sandbox(name).Spec.PodTemplate.Metadata.Annotations[kataDefaultMemoryAnnotation]
	if was != "256" {
		t.Fatalf("the template the launch reads records guest memory %q, want the 256 the pod was built with", was)
	}
	fired := successorAtTheTemplateWrite(g, r2, name, types.UID("uid-pod-successor"))
	g.clearActions()
	_, err := r2.Resume(g.ctx, &loc, testerResume(t))
	if !fired.Load() {
		t.Fatal("no pod stood in place of the recorded one at the template write, so this case proves nothing")
	}
	if err == nil {
		t.Fatal("Resume took the pod that stands in place of the recorded one, which was built with the guest memory this round replaces; want it refused, with the template that pod was built from restored")
	}
	if memory := g.sandbox(name).Spec.PodTemplate.Metadata.Annotations[kataDefaultMemoryAnnotation]; memory != was {
		t.Fatalf("the Sandbox records guest memory %q over a pod built with %s, want the template the launch read restored as the record of that pod", memory, was)
	}
	if started := startedGeneration(g, 2); started {
		t.Fatal("the launch started its role in the pod it did not write the template for")
	}
}
