package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

// A controller's park holds a Verifying root until a person moves it. The close read that held the
// root in S6's form of this test is gone (the custody deletion of the close wait), so the root waits
// on its open production check here, and its resume is a new look of that check.
func TestAReconciledReadLeavesAParkedVerifyingRootParked(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Merging, "retro")
			takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: status, Title: waitRoot,
				Rank: "U", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})
			rig.stands(waitRoot, phase.Verifying, status)
			looks := len(rig.lookStarts(waitRoot))

			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitRoot, Rank: "U", StatusChanged: true})

			rig.stands(waitRoot, phase.Verifying, status)
			if got := rig.issue(waitRoot); got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 {
				t.Fatalf("%s after the todo that carries no actor reads Dispatch at %s, sequence %d, want todo at sequence 3: the event is taken, the park is kept",
					waitRoot, got.DispatchStatus, got.LastDispatchSeq)
			}
			if got := len(rig.lookStarts(waitRoot)); got != looks {
				t.Fatalf("%s's check look starts after a todo that carries no person = %d, want %d: a parked root resumes only on a person's own move", waitRoot, got, looks)
			}
		})
	}
}
