package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestACloseThatIsNoPersonsNamesItsOwnActorAndWithdrawsOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, person, opening, reason string
	}{
		{name: "a session of the owning architect", session: "session-architect",
			opening: "Session session-architect closed " + waitChild + " before the checks of its goal closed it.",
			reason:  record.DefectClosedOutOfWorkflow},
		{name: "an actor Dispatch did not name",
			opening: "An actor Dispatch did not name closed " + waitChild + " before the checks of its goal closed it.",
			reason:  record.DefectClosedOutOfWorkflow},
		{name: "a person", person: "a-person",
			opening: "A person closed " + waitChild + " before the checks of its goal closed it.",
			reason:  record.DefectClosedByPerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			seedArchitectClaim(t, rig.pool, waitRoot)
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			defect := rig.seedDefect(waitChild, "The widget breaks on an empty input.")
			written := intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: record.DoneStatus, Title: waitChild,
				Parent: waitRoot, Rank: "V", ActorSession: tc.session, PersonActor: tc.person}
			rig.fact(written)
			var told []string
			for _, body := range messageBodies(t, rig.pool) {
				if strings.Contains(body, " closed "+waitChild+" before the checks of its goal closed it.") {
					told = append(told, body)
				}
			}
			if len(told) != 1 || !strings.HasPrefix(told[0], tc.opening) {
				t.Fatalf("the comments of the close of %s by %s = %q, want the one that opens %q", waitChild, tc.name, told, tc.opening)
			}
			var withdrawn string
			if err := rig.pool.QueryRow(t.Context(), "select withdraw_reason from defects where id = $1", defect).Scan(&withdrawn); err != nil ||
				withdrawn != tc.reason {
				t.Fatalf("the defect of %s after the close by %s is withdrawn %q, %v; want %q", waitChild, tc.name, withdrawn, err, tc.reason)
			}
		})
	}
}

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
			rig.stands(waitChild, phase.Verifying, "testing")
			if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
				t.Fatalf("the resumed child has generation %d and change %d, want its original verifying generation", got.Generation, got.NextChange)
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
		})
	}
}
