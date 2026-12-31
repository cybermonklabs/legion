package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestALaunchsRecordOfTheSamePodLeavesARoundsRecordWhole(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	lift := rig.refuseReplacementFinish()
	rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
	rig.awaitReplacement(1, "of a round over a drift that breaks the pod")
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("pending replacements after the rejected finish = %d, want the round's record", records)
	}

	taken := volumeResetTaken(rig, "launch-reset-1", podUpdatePod)
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
	}
	if records := rig.replacementRecords(); records != 2 {
		t.Fatalf("the store holds %d records once the launch recorded its own act, want the round's and the launch's", records)
	}

	lift()
	rig.wantRoundEnded()
	rows, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(rows) != 1 || rows[0].Operation != taken.Operation {
		t.Fatalf("records after the pod replacement settled = %+v, %v, want only the separate Sandbox deletion", rows, err)
	}
}
