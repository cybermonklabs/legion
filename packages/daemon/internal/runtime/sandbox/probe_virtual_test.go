package sandbox

import (
	"slices"
	"strings"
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

func TestProbeImageRequiresRunnableVwsdEvidenceForVirtualWorkspaces(t *testing.T) {
	t.Parallel()
	const before = "probe-image: OK (/opt/omp/bin/omp) session-storage=skipped extensions=discovered agent-models=resolved capabilities=checked model-fallback=off omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken"
	const contract = " daemon-api-version=3"
	const oldLine = before + contract
	const marked = before + " vwsd=runnable" + contract
	for _, tc := range []struct {
		name, log string
		wantError bool
	}{
		{name: "older worker", log: oldLine, wantError: true},
		{name: "the check passed", log: marked},
		{name: "marker on another line", log: oldLine + "\nvwsd=runnable", wantError: true},
		{name: "marker is only a prefix", log: before + " vwsd=runnable-no" + contract, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newProbeRig(t, nil, withOptions(func(o *Options) { o.Sandbox = virtualSandbox(testVirtual()) })).succeeds(tc.log)
			err := g.probe(probeOptions(t))
			if tc.wantError {
				wantContains(t, err, "without the vwsd=runnable mark", "/opt/lattice/bin/vwsd")
			} else if err != nil {
				t.Fatalf("ProbeImage = %v, want a pass", err)
			}
		})
	}
	t.Run("ordinary worker", func(t *testing.T) {
		t.Parallel()
		g := newProbeRig(t, nil).succeeds(oldLine)
		if err := g.probe(probeOptions(t)); err != nil {
			t.Fatalf("ProbeImage = %v, want a pass without vwsd evidence", err)
		}
	})
	t.Run("separate Block work worker", func(t *testing.T) {
		t.Parallel()
		g := newProbeRig(t, nil, withOptions(func(o *Options) {
			o.Sandbox = virtualSandbox(testVirtual())
			o.Sandbox.MicroVM.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testWorkDiskWorkerImage}
		})).succeeds(marked)
		_, digest, _ := strings.Cut(testWorkDiskWorkerImage, "@sha256:")
		blockName := probeName(testProject, digest, "")
		g.with(func() {
			g.held = func(name string) bool {
				if name == blockName {
					g.log = oldLine
				}
				return false
			}
		})
		if err := g.probe(probeOptions(t)); err != nil {
			t.Fatalf("ProbeImage = %v, want the separate worker image to pass without vwsd evidence", err)
		}
		if got := g.creates.Load(); got != 2 {
			t.Fatalf("created %d probe Sandboxes, want two distinct worker image probes", got)
		}
	})
}
