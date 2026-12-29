package sandbox

import (
	"slices"
	"testing"
	"time"
)

func TestTheImageProbeOfAVirtualDeploymentChecksItsJJ(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sandbox SandboxConfig
		want    bool
	}{
		{"a deployment that names virtual issues", virtualSandbox(testVirtual()), true},
		{"control: the same deployment with no virtual block", SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := sandboxRuntime(t, tc.sandbox)
			command := containerNamed(t, r.probeManifest(probeSandboxName, ImageProbe{Contract: 5, RoleReferences: testRoleReferences}, time.Time{}).Spec.PodTemplate.Spec, probeContainer).Command
			if got := slices.Contains(command, "--virtual-workspace"); got != tc.want {
				t.Fatalf("the probe pod runs %q; --virtual-workspace there is %t, want %t", command, got, tc.want)
			}
		})
	}
}

func TestTheBlockWorkProbeOfASeparateWorkerImageIsNotVirtual(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		separate bool
		want     bool
	}{
		{"a separate Block work worker image", true, false},
		{"control: Block work runs the project image, so its one probe checks the virtual pods too", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := sandboxRuntime(t, virtualSandbox(testVirtual()))
			p := ImageProbe{Contract: 5, RoleReferences: testRoleReferences, blockWork: true, image: r.image}
			if tc.separate {
				p.image = testWorkDiskWorkerImage
			}
			command := containerNamed(t, r.probeManifest(probeSandboxName, p, time.Time{}).Spec.PodTemplate.Spec, probeContainer).Command
			if got := slices.Contains(command, "--virtual-workspace"); got != tc.want {
				t.Fatalf("the Block work probe runs %q; --virtual-workspace there is %t, want %t", command, got, tc.want)
			}
		})
	}
}
