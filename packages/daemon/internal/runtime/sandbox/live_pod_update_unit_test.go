// Ordinary, always-visible unit tests for the Stage 4a update-round check's pure logic that
// live_pod_update_pure_test.go defines with no e2e build tag.
package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The live checks write belowTheFloor as the maker of a running pod and then hold the runtime's own
// answer to one reason: a pod so recorded gives exactly one reason, of the floor's kind, which
// breaks, under the floor every daemon of this release holds at the least, the first floor.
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
