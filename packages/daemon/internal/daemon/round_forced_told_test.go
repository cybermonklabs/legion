package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const roundBreakingDrift = "[breaks the pod] image legion-worker:v22.16.2, now legion-worker:v22.17.0"

func TestACompletedBreakingRoundReplacesItsPodOnce(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
	rig.awaitReplacement(1, "of a round over a drift that breaks the pod")
	rig.wantRoundEnded()
	rig.sweepsSettled(roundSweeps)
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("replacement calls = %+v, want one", calls)
	}
}
