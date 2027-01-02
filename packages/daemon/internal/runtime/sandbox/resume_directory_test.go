package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var resumeInCWDContracts = Contracts{
	Daemon: api.DaemonAPIVersion, Floor: api.DaemonAPIFloor,
}

func keptPodRecordedAt(t *testing.T, recorded, image string) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	return keptPodOf(t, workerSpec(t), recorded, image)
}

func keptPodOf(t *testing.T, spec runtime.SpawnSpec, recorded, image string) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil)
	loc := g.spawn(spec)
	r2 := restartedOver(t, g, loc, func(o *Options) {
		o.Contracts = resumeInCWDContracts
		if image != "" {
			o.Image = image
		}
	})
	holdContract(t, g, r2, loc.Sandbox.Name, recorded)
	if _, drifted := imageDrift(r2.storedPod(loc.Sandbox.Name), r2.image); drifted != (image != "") {
		t.Fatalf("the pod's image drifted %t, want %t, or the case proves nothing of the image", drifted, image != "")
	}
	return g, r2, loc
}

func startsTo(g *rig, token claim.Token) int {
	n := 0
	for _, frame := range g.sent(token) {
		if _, ok := frame.(shimwire.LauncherStart); ok {
			n++
		}
	}
	return n
}

func resumedFromFile(spec runtime.SpawnSpec) runtime.SpawnSpec {
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-"+string(spec.Claim)+"-g2", resumeSession
	return spec
}
