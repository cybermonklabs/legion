package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestALaunchsRecordOfTheSamePodLeavesARoundsRecordWhole(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	lift := rig.refuseWorkspaceTaken()
	rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
	rig.awaitReplacement(1, "of a round over a drift that breaks the pod")
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records once the round's notice was refused, want the round's one", records)
	}

	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "launch-reset-1", podUpdatePod)); err != nil {
		t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
	}
	if records := rig.replacementRecords(); records != 2 {
		t.Fatalf("the store holds %d records once the launch recorded its own act, want the round's and the launch's", records)
	}

	lift()
	for range roundSweeps {
		rig.tick()
	}
	var round int
	for _, notice := range rig.architectNotices(record.WorkspaceTakenNotice) {
		if strings.Contains(notice.Reason, passedOverCommit) {
			round++
		}
	}
	if round != 1 {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice naming the commit %s the round's read found",
			rig.architectNotices(record.WorkspaceTakenNotice), passedOverCommit)
	}
}
