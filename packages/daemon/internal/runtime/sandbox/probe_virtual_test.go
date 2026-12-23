package sandbox

import (
	"slices"
	"testing"
	"time"
)

// A deployment that runs virtual-mode pods has its boot probe hold the image's jj to the vws
// working copy (`legion probe-image --virtual-workspace`), so an image whose jj cannot register a
// virtual workspace refuses the daemon's boot rather than every virtual pod's workspace-init. The
// control is the same deployment with no virtual block, whose probe passes the flag to nothing,
// since its images carry the fork release's jj.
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
