package workflow

import (
	"strings"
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
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: "session-implementer", StatusChanged: true})
			rig.stands(waitChild, phase.Done, "backlog")
			if got := rig.reassertions(waitChild, before); got != 0 {
				t.Errorf("daemon writes setting the child's status back to %s = %d, want none", before, got)
			}
		})
	}
}

func TestDispatchStatusEndsTheCloseWaitOfAMergedChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session string
		requester             claim.Role
	}{
		{name: "the owning architect's backlog", status: "backlog", session: "session-architect"},
		{name: "the owning architect's icebox", status: "icebox", session: "session-architect"},
		{name: "the owning architect's triage", status: "triage", session: "session-architect"},
		{name: "the owning architect's done", status: record.DoneStatus, session: "session-architect"},
		{name: "a done by a session that holds no claim of the tree", status: record.DoneStatus, session: "session-outside"},
		{name: "a backlog by a session that holds no claim of the tree", status: "backlog", session: "session-outside"},
		{name: "the controller's done", status: record.DoneStatus, session: "session-controller", requester: claim.RoleController},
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
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: kind, Status: tc.status, Title: waitChild,
				Parent: waitRoot, Rank: "V", ActorSession: tc.session, Requester: tc.requester, StatusChanged: true})
			rig.stands(waitChild, phase.Done, tc.status)
			if got := statusWrites(t, rig.pool, waitChild); len(got) != 0 {
				t.Fatalf("%s's queued status writes after Dispatch's %s = %+v, want none", waitChild, tc.status, got)
			}
			notClosedByItself(t, rig, waitChild)
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Done, tc.status)
			notClosedByItself(t, rig, waitChild)
			if got := statusWrites(t, rig.pool, waitChild); len(got) != 0 {
				t.Fatalf("%s's queued status writes after the late passing read = %+v, want none", waitChild, got)
			}
		})
	}
}

func TestDispatchCloseReceiptForAVerifyingChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, person, want string
		requester                   claim.Role
	}{
		{name: "controller", session: "session-controller", requester: claim.RoleController,
			want: waitChild + " was closed by the controller through session session-controller"},
		{name: "person", person: "a-person", want: "A person closed " + waitChild},
		{name: "unknown", want: waitChild + " was closed by an actor Dispatch did not name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Verifying, "testing")

			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: record.DoneStatus, Title: waitChild,
				Parent: waitRoot, ResolvedRepo: waitRepo, Rank: "V", ActorSession: tc.session, PersonActor: tc.person, Requester: tc.requester, StatusChanged: true})
			rig.stands(waitChild, phase.Done, record.DoneStatus)
			notClosedByItself(t, rig, waitChild)
			if got := statusWrites(t, rig.pool, waitChild); len(got) != 0 {
				t.Fatalf("%s's queued status writes after Dispatch closed it = %+v, want none", waitChild, got)
			}
			want := tc.want + " before the checks of its goal closed it."
			if bodies := messageBodies(t, rig.pool); len(bodies) != 1 || !strings.HasPrefix(bodies[0], want) {
				t.Fatalf("close receipts = %q, want one starting with %q", bodies, want)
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
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: status, Title: waitChild,
				Parent: waitRoot, Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})
			rig.stands(waitChild, phase.Verifying, status)
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Verifying, status)
			notClosedByItself(t, rig, waitChild)
			parked := rig.stored(waitChild)
			if len(parked.Checks) != 1 || parked.Checks[0].ID != "c-child" || !parked.Entered.Equal(entry.Entered) {
				t.Fatalf("parked verification = %+v, want its original entry and c-child", parked)
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitChild,
				Parent: waitRoot, Rank: "V", ActorSession: "session-architect", StatusChanged: true})
			rig.stands(waitChild, phase.Verifying, "testing")
			resumed := rig.issue(waitChild)
			if resumed.Generation != waitGeneration || resumed.NextChange != 0 || resumed.DispatchStatus != "todo" || resumed.LastDispatchSeq != 3 {
				t.Fatalf("the resumed child = %+v, want its original verifying generation and Dispatch at todo, sequence 3", resumed)
			}
			if got := rig.reassertions(waitChild, "testing"); got != 1 {
				t.Fatalf("%s holds %d re-assertions of testing after the todo that resumed its verification, want one", waitChild, got)
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
		})
	}
}

func TestTheControllersTodoLeavesAParkedVerifyingRootParked(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-root", waitRootMerge)))
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: status, Title: waitRoot,
				Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})
			rig.stands(waitRoot, phase.Verifying, status)

			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitRoot,
				Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})

			rig.stands(waitRoot, phase.Verifying, status)
			if got := rig.reassertions(waitRoot, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("%s holds %d re-assertions of its verifying status after the controller's todo, want none: only a person resumes a parked root", waitRoot, got)
			}
			if got := rig.reassertions(waitRoot, status); got != 1 {
				t.Fatalf("%s holds %d re-assertions of %s after the controller's todo, want one: the daemon sets the park back", waitRoot, got, status)
			}
		})
	}
}

func TestAPersonsTodoResumesAParkedVerifyingRoot(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-root", waitRootMerge)))
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: status, Title: waitRoot,
				Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})
			rig.stands(waitRoot, phase.Verifying, status)

			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitRoot,
				Rank: "V", PersonActor: "a-person", StatusChanged: true})

			rig.stands(waitRoot, phase.Verifying, PhaseStatus(phase.Verifying))
			if got := rig.reassertions(waitRoot, PhaseStatus(phase.Verifying)); got != 1 {
				t.Fatalf("%s holds %d re-assertions of its verifying status after the person's todo, want one: a person's own move resumes a parked root", waitRoot, got)
			}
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
				Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})
			rig.stands(waitRoot, phase.Verifying, status)

			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitRoot, Rank: "V", StatusChanged: true})

			rig.stands(waitRoot, phase.Verifying, status)
			if got := rig.reassertions(waitRoot, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("%s holds %d re-assertions of its verifying status after a read that carries no person, want none: a parked root resumes only on a person's own move", waitRoot, got)
			}
		})
	}
}

func TestTheControllersTodoResumesAParkedVerifyingChild(t *testing.T) {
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
				Parent: waitRoot, Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})
			rig.stands(waitChild, phase.Verifying, status)

			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: "issue.updated", Status: "todo", Title: waitChild,
				Parent: waitRoot, Rank: "V", ActorSession: "session-controller", Requester: claim.RoleController, StatusChanged: true})

			rig.stands(waitChild, phase.Verifying, PhaseStatus(phase.Verifying))
			if got := rig.reassertions(waitChild, PhaseStatus(phase.Verifying)); got != 1 {
				t.Fatalf("%s holds %d re-assertions of its verifying status after the controller's todo, want one: a parked child resumes on it", waitChild, got)
			}
		})
	}
}
