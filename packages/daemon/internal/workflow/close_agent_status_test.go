package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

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

func TestAParkTheReleaseBeforeLeftResumesOnAMoveAndARecordedStopWaitsForTheTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the park as the release before left it, with no stop recorded"},
		{name: "the same park with its stop recorded", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "backlog", Title: waitChild,
				Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})
			rig.backPastTheStopMarkAndForward()
			if tc.stopped {
				if _, err := rig.pool.Exec(t.Context(), `update issues set stopped_by = $1 where key = $1`, waitChild); err != nil {
					t.Fatalf("record the stop of %s's park: %v", waitChild, err)
				}
			}
			if got := rig.issue(waitChild); !record.VerificationParked(got) || (got.StoppedBy != "") != tc.stopped || rig.resumeRuns() != 0 {
				t.Fatalf("premise: %s stands at %s/%s stopped by %q with %d resumed runs, want its verification parked, stop recorded %t, none resumed",
					waitChild, got.Phase, got.Status, got.StoppedBy, rig.resumeRuns(), tc.stopped)
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: "issue.updated", Status: "in_progress", Title: waitChild,
				Parent: waitRoot, Rank: "V", PersonActor: "smoke", StatusChanged: true})
			if !tc.stopped {
				if got := rig.resumeRuns(); got != 1 {
					t.Fatalf("a person's in_progress of the park with no stop recorded opened %d resumed runs of %s, want 1", got, waitChild)
				}
				return
			}
			if got := rig.issue(waitChild); got.StoppedBy != waitChild || rig.resumeRuns() != 0 {
				t.Fatalf("a person's in_progress of the park with its stop recorded left %s stopped by %q with %d resumed runs, want the stop held and none resumed",
					waitChild, got.StoppedBy, rig.resumeRuns())
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 4, Type: "issue.updated", Status: "todo", Title: waitChild,
				Parent: waitRoot, Rank: "V", PersonActor: "smoke", StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != "" || rig.resumeRuns() != 1 {
				t.Fatalf("the person's todo left %s stopped by %q with %d resumed runs, want the stop cleared and one resumed run", waitChild, got.StoppedBy, rig.resumeRuns())
			}
		})
	}
}

func (r *waitRig) backPastTheStopMarkAndForward() {
	r.t.Helper()
	const stopMark = 20261225183748
	back, err := migrations.WayBack(stopMark)
	if err != nil {
		r.t.Fatalf("read the way back of migration %d: %v", stopMark, err)
	}
	if _, err := r.pool.Exec(r.t.Context(), back); err != nil {
		r.t.Fatalf("run the way back of migration %d: %v", stopMark, err)
	}
	all, err := migrations.All()
	if err != nil {
		r.t.Fatalf("read the migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version != stopMark {
			continue
		}
		if _, err := r.pool.Exec(r.t.Context(), migration.SQL); err != nil {
			r.t.Fatalf("roll %s forward: %v", migration.Name, err)
		}
		if _, err := r.pool.Exec(r.t.Context(), `insert into schema_version (version) values ($1::bigint)`, stopMark); err != nil {
			r.t.Fatalf("record %s: %v", migration.Name, err)
		}
		return
	}
	r.t.Fatalf("no migration has version %d", stopMark)
}

func (r *waitRig) resumeRuns() int {
	r.t.Helper()
	var runs int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from flow_runs where project = 'LEGION' and issue = $1 and began_by = 'resume' and ended_at is null`,
		waitChild).Scan(&runs); err != nil {
		r.t.Fatalf("count the resumed runs of %s: %v", waitChild, err)
	}
	return runs
}
