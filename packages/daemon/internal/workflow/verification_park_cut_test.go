package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAControllersParkOfAVerifyingIssueCutsTheTurnOfEachOfItsWorkers(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: status, Title: waitChild,
				Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})
			rig.stands(waitChild, phase.Verifying, status)
			stops := superviseRowsOf(t, rig.pool, waitChild, "end_session")
			if len(stops) == 0 {
				t.Fatalf("the controller's %s of %s in verifying ended no session, want each of its workers' sessions ended", status, waitChild)
			}
			for _, stop := range stops {
				if !stop.CutsTurn {
					t.Fatalf("the controller's %s of %s ended %s's session without cutting its turn: %+v", status, waitChild, stop.Role, stop)
				}
			}
		})
	}
}
