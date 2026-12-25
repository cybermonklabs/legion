package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTaskTakeKeepsItsSavedReadinessUntilDispatchAnswers(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	first, err := st.ReserveTaskTake(ctx, "LEGION-209", "work", 6)
	if err != nil || first.RequestID == "" || first.TeamRun == "" || first.ReadinessRevision != 6 {
		t.Fatalf("reserve the first take = %+v, %v", first, err)
	}
	lost, err := st.ReserveTaskTake(ctx, "LEGION-209", "work", 8)
	if err != nil || lost != first {
		t.Fatalf("after losing the answer, take = %+v, %v, want %+v", lost, err, first)
	}
	if err := st.RefuseTaskTake(ctx, first); err != nil {
		t.Fatal(err)
	}
	second, err := st.ReserveTaskTake(ctx, "LEGION-209", "work", 8)
	if err != nil || second.RequestID == first.RequestID || second.TeamRun != first.TeamRun || second.ReadinessRevision != 8 {
		t.Fatalf("after Dispatch refused the old readiness, take = %+v, %v", second, err)
	}
	attempt := uuid.NewString()
	if err := st.RecordTaskTake(ctx, second, attempt); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, second, uuid.NewString()); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a second attempt replaced the receipt: %v", err)
	}
	answer, err := st.ReserveTaskTake(ctx, "LEGION-209", "work", 8)
	if err != nil || answer.Attempt != attempt || answer.RequestID != second.RequestID {
		t.Fatalf("take after reprocessing = %+v, %v, want original attempt %s", answer, err, attempt)
	}
}

func TestTaskLaunchDoesNotAdvanceUntilItsExactProcessEnds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, worker.Issue, "work", 1)
	if err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: worker.Issue, Task: "work", Attempt: attempt, Launch: 1}
	reserved, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker.Token)
	if err != nil || reserved.BindingID == "" {
		t.Fatalf("reserve the first launch = %+v, %v", reserved, err)
	}
	launch := report.Placement{Workspace: "issue", PlaceKey: "work", Repository: "acme/widgets", Revision: "0123456789abcdef0123456789abcdef01234567"}
	if err := st.RecordTaskConfirmation(ctx, reserved, launch, worker.Session); err != nil {
		t.Fatal(err)
	}
	changed := launch
	changed.Revision = "fedcba9876543210fedcba9876543210fedcba98"
	if err := st.RecordTaskConfirmation(ctx, reserved, changed, worker.Session); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a changed confirmation replaced the saved checkout: %v", err)
	}
	again, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker.Token)
	if err != nil || again.BindingID != reserved.BindingID || again.Session != worker.Session || again.Placement == nil || *again.Placement != launch {
		t.Fatalf("lost confirmation recovered %+v, %v, want the exact launch %s and checkout %+v", again, err, reserved.BindingID, launch)
	}
	if err := st.BindTaskProcess(ctx, reserved, worker.Generation); err != nil {
		t.Fatal(err)
	}
	next := key
	next.Launch++
	if _, err := st.ReserveTaskLaunch(ctx, next, take.TeamRun, worker.Token); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("reserved launch 2 while launch 1 still had a process: %v", err)
	}
	if err := st.RecordTaskProcessExit(ctx, reserved); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("recorded an exit without any process end in the claim: %v", err)
	}
	worker.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: worker.Generation, Incarnation: "878:20"}
	if err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, reserved); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("recorded the exit of another process incarnation for this launch: %v", err)
	}
	worker.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, reserved); err != nil {
		t.Fatal(err)
	}
	otherTask := next
	otherTask.Task = "another-task"
	if _, err := st.ReserveTaskLaunch(ctx, otherTask, take.TeamRun, worker.Token); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("the next launch reused the current attempt under another task: %v", err)
	}
	replacement, err := st.ReserveTaskLaunch(ctx, next, take.TeamRun, worker.Token)
	if err != nil || replacement.Launch != 2 || replacement.BindingID == reserved.BindingID {
		t.Fatalf("replacement = %+v, %v, want a new exact launch after the process ended", replacement, err)
	}
}

func TestTaskCustodySurvivesRemovalOfTheIssueProjection(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	saved, err := st.ReserveTaskTake(ctx, "LEGION-209", "work", 9)
	if err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	if err := st.RecordTaskTake(ctx, saved, attempt); err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: saved.Issue, Task: saved.Task, Attempt: attempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, key, saved.TeamRun, "legion-legion-legion-209-implementer")
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := st.Pool().Exec(ctx, `delete from issues where key = $1`, saved.Issue)
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("delete the local issue projection: %v, %v", deleted, err)
	}
	recovered, found, err := st.LatestTaskLaunch(ctx, saved.Issue, saved.Task, attempt)
	if err != nil || !found || recovered.TaskLaunch != key || recovered.TaskLaunchProof != launch.TaskLaunchProof {
		t.Fatalf("recover launch after deleting the issue projection: %+v, %t, %v", recovered, found, err)
	}
	kept, err := st.ReserveTaskTake(ctx, saved.Issue, saved.Task, saved.ReadinessRevision)
	if err != nil || kept.RequestID != saved.RequestID || kept.Attempt != attempt {
		t.Fatalf("recover take after deleting the issue projection: %+v, %v", kept, err)
	}
	issues, err := st.HeldTaskIssues(ctx, "LEGION")
	if err != nil || len(issues) != 1 || issues[0] != saved.Issue {
		t.Fatalf("read custody for the startup roster: %v, %v", issues, err)
	}
}

func seedTaskCustodyIssue(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION', 'LEGION-208', 'Durable launch', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
}
