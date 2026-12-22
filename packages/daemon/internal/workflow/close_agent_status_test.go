package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
				ActorSession: tc.session, StatusChanged: true}
			writer := tc.session
			if tc.controller {
				written = controllerVerificationStatus(tc.status, 2)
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
	for _, tc := range []struct {
		status string
		bearer bool
	}{
		{status: "backlog"},
		{status: "icebox"},
		{status: "icebox", bearer: true},
	} {
		name := tc.status
		if tc.bearer {
			name += " resumed by a person's bearer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			entry := rig.stored(waitChild)
			rig.fact(controllerVerificationStatus(tc.status, 2))
			rig.stands(waitChild, phase.Verifying, tc.status)
			if got := rig.issue(waitChild).DispatchStatus; got != tc.status {
				t.Fatalf("Dispatch status after the controller's park = %s, want %s", got, tc.status)
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Verifying, tc.status)
			notClosedByItself(t, rig, waitChild)
			parked := rig.stored(waitChild)
			if len(parked.Checks) != 1 || parked.Checks[0].ID != "c-child" || !parked.Entered.Equal(entry.Entered) {
				t.Fatalf("parked verification = %+v, want its original entry and c-child", parked)
			}
			resume := controllerVerificationStatus("todo", 3)
			if tc.bearer {
				resume = todoBy("person through a bearer", 3)
			}
			rig.fact(resume)
			rig.stands(waitChild, phase.Verifying, "testing")
			if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
				t.Fatalf("the resumed child has generation %d and change %d, want its original verifying generation", got.Generation, got.NextChange)
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
		})
	}
}

// Recover the controller's authority from Dispatch's status event rather than
// simulating a daemon route's synthetic OwnStatusWrite.
func controllerVerificationStatus(status string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: waitChild, Seq: seq, Status: status, Title: waitChild,
		Parent: waitRoot, Rank: "V", ResolvedRepo: waitRepo, ClaimKnown: true}
	fact.TakeStatusSource(intake.StatusChange{Seq: seq, Changed: true, StatusRights: true,
		StatusRole: string(claim.RoleController), Actor: dispatch.Actor{Kind: "session", ID: "ses-controller"}})
	return fact
}

func TestAPersonsDoneThroughABearerClosesAVerifyingChild(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	done := todoBy("person through a bearer", 2)
	done.Status, done.Type = record.DoneStatus, "issue.closed"
	rig.observe(done)
	rig.stands(waitChild, phase.Done, record.DoneStatus)
	if got := rig.reassertions(waitChild, "testing"); got != 0 {
		t.Fatalf("set-backs after the person's done = %d, want none", got)
	}
}
