package sandbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestThePodUpdateChecksRecordReadsBelowTheFloorAlone(t *testing.T) {
	t.Parallel()
	if belowTheFloor >= api.DaemonAPIFirstFloor {
		t.Fatalf("the checks write contract %d, want one below the first floor %d", belowTheFloor, api.DaemonAPIFirstFloor)
	}
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	holdContract(t, g, g.r, loc.Sandbox.Name, belowTheFloorRecord)
	drifted := driftReasonsOf(t, g, g.r, loc)
	if len(drifted) != 1 || drifted[0].Kind != runtime.DriftFloor || drifted[0].Kind.Drains() {
		t.Fatalf("PodDrift of a pod recorded at contract %d = %+v, want one reason of the floor's kind", belowTheFloor, drifted)
	}
}
