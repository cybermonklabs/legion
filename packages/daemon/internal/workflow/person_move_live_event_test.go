package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The Dispatch-event path stamps a move past a close on the checks for a status move of a person,
// and for nothing else of a person. A title edit is a fact of a person too, and it moves nothing:
// a child whose work is finished is not back in it because somebody renamed it, and its parent
// must keep the slot and the phase it runs. A person's round trip — away from the status the child
// ended in and back to it — is the move the mark exists for, and it is listed at that same status,
// so the event's own "the status changed", not the status it carries, is what says it happened.
func TestOnlyAStatusMoveOfAPersonMarksAChildClosedOnItsChecks(t *testing.T) {
	t.Parallel()
	const moved = 12
	for _, tc := range []struct {
		name          string
		status        string
		title         string
		statusChanged bool
		stamps        bool
	}{
		{name: "a person's title edit, the status unchanged", status: "testing", title: "a title a person rewrote"},
		{name: "a person's round trip, back at the status the child ended in", status: "testing", title: waitChild,
			statusChanged: true, stamps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.seedCheck(waitChild, waitGeneration, waitChildMerge, record.CheckRecorded)
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closed, closedWait := rig.issue(waitChild), rig.stored(waitChild)
			t.Logf("MEASURED the close on the checks of %s: phase %s, status %q, Dispatch shows %q, applied sequence %d, closed at sequence %d",
				waitChild, closed.Phase, closed.Status, closed.DispatchStatus, closed.LastDispatchSeq, closedWait.ClosedAtSeq)
			if closed.Phase != phase.Done || closed.ClosedOnChecksAt == nil || closed.Status != tc.status || record.OutOfWorkflow(closed.DispatchStatus) ||
				closedWait.ClosedAtSeq == 0 || closedWait.ClosedAtSeq >= moved {
				t.Fatalf("%s stands at %s closed on its checks at %v, status %q, Dispatch showing %q, closed at sequence %d; want it done on its checks at the status %q it ended in, inside the workflow, at a sequence below %d: the event must reach a check-closed child past its close, or this case proves nothing",
					waitChild, closed.Phase, closed.ClosedOnChecksAt, closed.Status, closed.DispatchStatus, closedWait.ClosedAtSeq, tc.status, moved)
			}

			rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: moved, Type: "issue.updated", Status: tc.status,
				Title: tc.title, Parent: waitRoot, Rank: "V", PersonActor: "a-person", StatusChanged: tc.statusChanged})

			after, stored := rig.issue(waitChild), rig.stored(waitChild)
			row := record.DispatchIssueRow{Key: waitChild, Parent: waitRoot, Status: tc.status, Seq: moved}
			open := record.ChildOpen(row, &after)
			t.Logf("MEASURED %s: the event carries StatusChanged %t at sequence %d; %s stands at %s, status %q, Dispatch shows %q, closed at sequence %d, person moved at sequence %d, ChildOpen %t",
				tc.name, tc.statusChanged, moved, waitChild, after.Phase, after.Status, after.DispatchStatus, stored.ClosedAtSeq, stored.PersonMovedAtSeq, open)
			if stamped := stored.PersonMovedAtSeq > stored.ClosedAtSeq; stamped != tc.stamps {
				t.Errorf("the Dispatch-event path marked a move of %s past its close = %t, want %t: closedAtSeq %d, personMovedAtSeq %d",
					waitChild, stamped, tc.stamps, stored.ClosedAtSeq, stored.PersonMovedAtSeq)
			}
			if open != tc.stamps {
				t.Errorf("record.ChildOpen of %s = %t, want %t: its parent gives up its slot and stops the phase it runs only for a move that took the child back into its work",
					waitChild, open, tc.stamps)
			}
		})
	}
}
