package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnAgentsStatusOutOfTheWorkflowTakesAMergedChildOutOfItsCloseWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session string
		controller            bool
	}{
		{name: "the owning architect's backlog", status: "backlog", session: "session-architect"},
		{name: "the owning architect's icebox", status: "icebox", session: "session-architect"},
		{name: "the owning architect's triage", status: "triage", session: "session-architect"},
		{name: "a done by a session that holds no claim of the tree", status: record.DoneStatus, session: "session-outside"},
		{name: "a backlog by a session that holds no claim of the tree", status: "backlog", session: "session-outside"},
		{name: "the controller's done", status: record.DoneStatus, controller: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			seedArchitectClaim(t, rig.pool, waitRoot)
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			kind := "issue.updated"
			if tc.status == record.DoneStatus {
				kind = "issue.closed"
			}
			written := intake.DispatchIssue{Key: waitChild, Seq: 2, Type: kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session}
			writer := tc.session
			if tc.controller {
				written.DaemonActor, written.Requester, written.StatusMoveSeq = true, claim.RoleController, written.Seq
				writer = "the controller"
			}
			rig.fact(written)
			if got := rig.issue(waitChild); record.InWorkflow(got) {
				t.Fatalf("%s stands at %s with status %s after %s's %s while its close waits for c-child, want it out of the workflow, as a person's %s takes it",
					waitChild, got.Phase, got.Status, writer, tc.status, tc.status)
			}
		})
	}
}

func TestTheControllerCanParkAndResumeAVerifyingChild(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			entry := rig.stored(waitChild)
			write := func(status string, seq int64) {
				rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
					Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: seq})
			}
			write(status, 2)
			rig.stands(waitChild, phase.Verifying, status)
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Verifying, status)
			notClosedByItself(t, rig, waitChild)
			parked := rig.stored(waitChild)
			if len(parked.Checks) != 1 || parked.Checks[0].ID != "c-child" || !parked.Entered.Equal(entry.Entered) {
				t.Fatalf("parked verification = %+v, want its original entry and c-child", parked)
			}
			write("todo", 3)
			rig.stands(waitChild, phase.Verifying, "in_progress")
			if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
				t.Fatalf("the resumed child has generation %d and change %d, want its original verifying generation", got.Generation, got.NextChange)
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
		})
	}
}

func TestAReconciledReadLeavesAParkedVerifyingRootParked(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-root", waitRootMerge)))
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: status, Title: waitRoot,
				Rank: "U", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})
			rig.stands(waitRoot, phase.Verifying, status)
			reads := rig.rows(waitRoot, "close_read")

			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitRoot, Rank: "U", StatusChanged: true})

			rig.stands(waitRoot, phase.Verifying, status)
			if got := rig.issue(waitRoot); got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 {
				t.Fatalf("%s after the todo that carries no actor reads Dispatch at %s, sequence %d, want todo at sequence 3: the event is taken, the park is kept",
					waitRoot, got.DispatchStatus, got.LastDispatchSeq)
			}
			if got := rig.rows(waitRoot, "close_read"); got != reads {
				t.Fatalf("%s's close_read rows after a todo that carries no person = %d, want %d: a parked root resumes only on a person's own move", waitRoot, got, reads)
			}
		})
	}
}
