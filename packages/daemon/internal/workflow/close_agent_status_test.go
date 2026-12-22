package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDispatchCanParkAChildWithoutADaemonSetback(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "implementing"
		if merged {
			name = "waiting for checks"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			seedRunClaim(t, rig.pool, waitRoot, claim.RoleImplementer, 1, "working", "", "session-implementer")
			before := "in_progress"
			if merged {
				rig.seedChild(waitChild, phase.Merging, "retro")
				rig.mergeChild()
				rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
				before = "testing"
			} else {
				rig.seedChild(waitChild, phase.Implementing, before)
			}
			// The authenticated event already says Dispatch accepted the park.
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: "session-implementer", StatusChanged: true})
			if got := rig.issue(waitChild).Status; got != "backlog" {
				t.Errorf("child's status after Dispatch accepted backlog = %s, want backlog", got)
			}
			if got := rig.reassertions(waitChild, before); got != 0 {
				t.Errorf("daemon writes setting the child's status back to %s = %d, want none", before, got)
			}
		})
	}
}

// A session cannot park or close a merged child while its checks wait. A controller can park it
// but cannot close it. A later counted pass still closes the issue.
func TestNoAgentsStatusEndsTheCloseWaitOfAMergedChild(t *testing.T) {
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
				// The controller's set_status, as its route applies it (intake.OwnStatusWrite).
				written.DaemonActor, written.Requester, written.StatusMoveSeq = true, claim.RoleController, written.Seq
				writer = "the controller"
			}
			rig.fact(written)
			if got := rig.issue(waitChild); got.Phase != phase.Verifying {
				t.Fatalf("%s stands at %s after %s's %s while its close waits for c-child, want verifying: a writer that is no person ended the wait with no judge",
					waitChild, got.Phase, writer, tc.status)
			}
			if got := rig.reassertions(waitChild, "testing"); got != 1 {
				t.Fatalf("%s's set-backs to testing = %d after %s's %s, want one", waitChild, got, writer, tc.status)
			}
			notClosedByItself(t, rig, waitChild)
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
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
