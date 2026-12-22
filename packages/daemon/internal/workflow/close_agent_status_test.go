package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later counted pass still closes the child after a session's refused close or park.
func TestNoAgentsStatusEndsTheCloseWaitOfAMergedChild(t *testing.T) {
	t.Parallel()
	const descendant = "LEGION-210"
	for _, tc := range []struct {
		name, status, session string
		beforeRead, openChild bool
	}{
		{name: "the owning architect's backlog", status: "backlog", session: "session-architect"},
		{name: "the owning architect's icebox", status: "icebox", session: "session-architect"},
		{name: "the owning architect's triage", status: "triage", session: "session-architect"},
		{name: "a done by a session that holds no claim of the tree", status: record.DoneStatus, session: "session-outside"},
		{name: "a backlog by a session that holds no claim of the tree", status: "backlog", session: "session-outside"},
		{name: "a session's done before the first counted read", status: record.DoneStatus, session: "session-architect", beforeRead: true},
		{name: "a session's done on a waiting parent accepted by Dispatch", status: record.DoneStatus, session: "session-outside", openChild: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			seedArchitectClaim(t, rig.pool, waitRoot)
			rig.mergeChild()
			want := "testing"
			if tc.beforeRead {
				want = "retro"
			} else {
				var children []dispatch.IssueChild
				if tc.openChild {
					want = "retro"
					children = []dispatch.IssueChild{{Key: descendant, Status: "backlog"}}
				}
				rig.read(waitChild, answerOf(waitChild, children, noResult("c-child", waitChildMerge)))
			}
			kind := "issue.updated"
			if tc.status == record.DoneStatus {
				kind = "issue.closed"
			}
			written := intake.DispatchIssue{Key: waitChild, Seq: 2, Type: kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session}
			writer := tc.session
			rig.fact(written)
			if got := rig.issue(waitChild); got.Phase != phase.Verifying {
				t.Fatalf("%s stands at %s after %s's %s while its close waits for c-child, want verifying: a writer that is no person ended the wait with no judge",
					waitChild, got.Phase, writer, tc.status)
			}
			if got := rig.reassertions(waitChild, want); got != 1 {
				t.Fatalf("%s's set-backs to %s = %d after %s's %s, want one", waitChild, want, got, writer, tc.status)
			}
			rig.stands(waitChild, phase.Verifying, want)
			notClosedByItself(t, rig, waitChild)
			var children []dispatch.IssueChild
			if tc.openChild {
				children = []dispatch.IssueChild{{Key: descendant, Status: "done", SubtreeDone: 1, SubtreeTotal: 1}}
			}
			rig.read(waitChild, answerOf(waitChild, children, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
		})
	}
}

func TestTheOwningArchitectCannotCloseAChildWithAPersonsOpenRequest(t *testing.T) {
	t.Parallel()
	for _, requester := range []claim.Role{record.RequesterPerson, claim.RoleController} {
		t.Run(string(requester), func(t *testing.T) {
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Implementing, "in_progress")
			seedArchitectClaim(t, rig.pool, waitRoot)
			child := rig.issue(waitChild)
			child.NextChange = child.Generation
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				request := record.Defect{Issue: waitChild, Generation: child.Generation, CarriedBy: child.Generation,
					Kind: record.DefectKindRequest, Role: requester, Text: "Please revise the change.", ReportedAt: rig.now}
				if requester == record.RequesterPerson {
					request.Person = "the-asker"
				}
				id, err := records.PutDefect(t.Context(), tx, request)
				if err != nil {
					return err
				}
				child.NextChangeRequestID = id
				return rig.engine.WriteIssue(t.Context(), tx, child)
			})
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
				Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: "session-architect",
				StatusRights: true, StatusChanged: true, PreviousStatus: child.Status})
			got := rig.reassertions(waitChild, "in_progress")
			want := 0
			if requester == record.RequesterPerson {
				want = 1
			}
			if got != want {
				t.Fatalf("set-backs for a request by %s = %d, want %d", requester, got, want)
			}
		})
	}
}

func TestAuthorizedParkAndResumePreservesAChildsVerification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status                     string
		architectParks, architectResumes bool
	}{
		{name: "controller parks at backlog", status: "backlog"},
		{name: "controller parks at icebox", status: "icebox"},
		{name: "marked architect parks", status: "backlog", architectParks: true},
		{name: "marked architect resumes", status: "backlog", architectResumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			entry := rig.stored(waitChild)
			write := func(status string, seq int64, architect bool) {
				session, requester := "ses-controller", claim.RoleController
				if architect {
					session, requester = "ses-managing-architect", ""
				}
				rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
					Parent: waitRoot, Rank: "V", ActorSession: session, Requester: requester, StatusRights: true, StatusChanged: true})
			}
			write(tc.status, 2, tc.architectParks)
			rig.stands(waitChild, phase.Verifying, tc.status)
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Verifying, tc.status)
			notClosedByItself(t, rig, waitChild)
			parked := rig.stored(waitChild)
			if len(parked.Checks) != 1 || parked.Checks[0].ID != "c-child" || !parked.Entered.Equal(entry.Entered) {
				t.Fatalf("parked verification = %+v, want its original entry and c-child", parked)
			}
			rig.ranOut(waitChild, string(record.OutboxKindCloseRead))
			write("todo", 3, tc.architectResumes)
			rig.stands(waitChild, phase.Verifying, "testing")
			if got := rig.rows(waitChild, string(record.OutboxKindCloseRead)); got != 1 {
				t.Fatalf("the resume queued %d close reads for %s, want one", got, waitChild)
			}
			if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
				t.Fatalf("the resumed child has generation %d and change %d, want its original verifying generation", got.Generation, got.NextChange)
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
		})
	}
}

func TestAWaitingParentSetsBackSessionWritesButTakesAControllerResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session string
		park, person, marked  bool
	}{
		{name: "controller resumes", status: "todo", park: true},
		{name: "session writes a phase status", status: "in_progress", session: "session-architect"},
		{name: "session tries to close", status: "done", session: "session-architect"},
		{name: "session tries to park", status: "backlog", session: "session-architect"},
		{name: "even a marked architect cannot park a root", status: "backlog", session: "session-architect", marked: true},
		{name: "a person parks it", status: "backlog", person: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			seedArchitectClaim(t, rig.pool, waitRoot)
			rig.mergeRoot()
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "backlog"}}, noResult("c-after", waitRootMerge)))
			since := rig.stored(waitRoot).ChildWaitSince
			if since == nil {
				t.Fatal("the fixture must start with a recorded child wait")
			}
			parentWaits := func() (waits []record.ParentWait) {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					var err error
					waits, err = record.NewStore().ParentWaits(t.Context(), tx, "LEGION")
					return err
				})
				return waits
			}
			seq := int64(2)
			if tc.park {
				rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: seq, Type: "issue.updated", Status: "backlog",
					Title: waitRoot, Rank: "U", StatusChanged: true, ActorSession: "ses-controller", Requester: claim.RoleController, StatusRights: true})
				rig.stands(waitRoot, phase.Verifying, "backlog")
				if got := parentWaits(); len(got) != 0 {
					t.Fatalf("controller's parent waits after an authorized park = %+v, want none", got)
				}
				seq++
			}
			kind := "issue.updated"
			if tc.status == record.DoneStatus {
				kind = "issue.closed"
			}
			written := intake.DispatchIssue{Key: waitRoot, Seq: seq, Type: kind, Status: tc.status, Title: waitRoot,
				Rank: "U", StatusChanged: true, ActorSession: tc.session, StatusMoveSeq: seq, StatusRights: tc.marked}
			if tc.park {
				written.ActorSession, written.Requester, written.StatusRights = "ses-controller", claim.RoleController, true
			} else if tc.person {
				written.PersonActor = "operator"
			}
			rig.fact(written)
			if got := rig.reassertions(waitRoot, "testing"); got != 0 {
				t.Fatalf("reassertions of testing while the child is open = %d, want none", got)
			}
			if tc.park {
				rig.stands(waitRoot, phase.Verifying, "todo")
				if got := rig.reassertions(waitRoot, "retro"); got != 0 {
					t.Fatalf("set-backs to retro after an authorized resume = %d, want none", got)
				}
				return
			}
			if tc.person {
				if got := rig.issue(waitRoot); got.Phase != phase.Done || checksJudged(got) {
					t.Fatalf("after the person's park the parent stands in %s, want done and no close judgment", got.Phase)
				}
				if got := rig.reassertions(waitRoot, "retro"); got != 0 {
					t.Fatalf("set-backs to retro after a person's park = %d, want none", got)
				}
				if got := parentWaits(); len(got) != 0 {
					t.Fatalf("controller's parent waits after a person's park = %+v, want none", got)
				}
				return
			}
			if got := rig.reassertions(waitRoot, "retro"); got != 1 {
				t.Errorf("set-backs to retro after the session's %s = %d, want one", tc.status, got)
			}
			parent := rig.issue(waitRoot)
			if parent.Phase != phase.Verifying || parent.Status != "retro" || !checksJudged(parent) || verifiesOutsideWorkflow(parent) {
				t.Errorf("after the session's %s the parent stands in %s at %s, want retro and a judged verification wait", tc.status, parent.Phase, parent.Status)
			}
			if parent.DispatchStatus != tc.status {
				t.Errorf("the last observed Dispatch status = %s, want the session's %s before the echo", parent.DispatchStatus, tc.status)
			}
			if waits := parentWaits(); len(waits) != 1 || waits[0].Issue != waitRoot || !waits[0].Since.Equal(*since) {
				t.Errorf("controller's parent waits before the set-back echoes = %+v, want %s still listed since %s", waits, waitRoot, since)
			}
		})
	}
}
