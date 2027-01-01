package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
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

func TestTaskTakeKeepsItsSavedDependencyEvidenceAcrossTheWayBack(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	const issue = "LEGION-209"
	const originalBasis = `[{"task":"prerequisite","attempt":"22b1103c-f1c4-498b-84fa-87cbc48339bc"}]`
	const changedBasis = `[{"task":"prerequisite","attempt":"6cbf2673-4ad6-47f6-8d31-28c74712bb58"}]`
	before, err := st.ReserveTaskTakeWithBasis(ctx, issue, "work", 6, originalBasis)
	if err != nil || before.RequestID == "" || before.TeamRun == "" || before.TakeBasis == "" {
		t.Fatalf("reserve a take that still owes a reply: %+v, %v", before, err)
	}

	runTheWaysBack(t, openWayBackConn(t, st), 20261225032802, 20261228153507, "LEGION")
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	retry, err := st.ReserveTaskTakeWithBasis(ctx, issue, "work", 8, changedBasis)
	if err != nil || retry != before {
		t.Fatalf("take after rolling back and forward = %+v, %v, want the original %+v", retry, err, before)
	}
	fresh, err := st.ReserveTaskTakeWithBasis(ctx, issue, "other-work", 8, changedBasis)
	if err != nil || fresh.RequestID == "" || fresh.RequestID == before.RequestID ||
		fresh.TeamRun != before.TeamRun || fresh.ReadinessRevision != 8 || fresh.TakeBasis == before.TakeBasis {
		t.Fatalf("reserve new work after rolling forward: %+v, %v", fresh, err)
	}
}

func TestOutsideTakeKeepsTheOriginalRequestUntilItsEvidenceChanges(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	team, err := st.ReserveTaskTake(ctx, "LEGION-209", "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	const previous = `{"team_issue":"LEGION-209","dependency_inputs":[{"issue":"FOREIGN-11","evidence":"43"}]}`
	const current = `{"team_issue":"LEGION-209","dependency_inputs":[{"issue":"FOREIGN-11","evidence":"79"}]}`
	reserve := func(basis string) (SavedTaskTake, error) {
		return st.ReserveOutsideTaskTake(ctx, team.Issue, team.TeamRun, "SOURCE-12", "work", 7, basis)
	}
	first, err := reserve(previous)
	if err != nil || first.RequestID == "" {
		t.Fatalf("reserve the original request: %+v, %v", first, err)
	}
	if pending, err := reserve(current); err != nil || pending != first {
		t.Fatalf("the changed evidence replaced an unanswered request: %+v, %v", pending, err)
	}
	if err := st.RefuseTaskTake(ctx, first); err != nil {
		t.Fatal(err)
	}
	if replay, err := reserve(previous); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("replaying the refused evidence reserved another request: %+v, %v", replay, err)
	}
	second, err := reserve(current)
	if err != nil || second.RequestID == "" || second.RequestID == first.RequestID ||
		second.TeamRun != first.TeamRun || second.ReadinessRevision != first.ReadinessRevision {
		t.Fatalf("current evidence needs a fresh request for the same team and local revision: %+v, %v", second, err)
	}
	attempt := uuid.NewString()
	if err := st.RecordTaskTake(ctx, second, attempt); err != nil {
		t.Fatal(err)
	}
	answer, err := reserve(current)
	if err != nil || answer.Attempt != attempt || answer.RequestID != second.RequestID {
		t.Fatalf("replaying accepted evidence did not recover the original receipt: %+v, %v", answer, err)
	}
}

func TestTaskLaunchDoesNotAdvanceUntilItsExactProcessEnds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.PutClaim(ctx, worker); err != nil {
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
	if err := st.RecordTaskSession(ctx, reserved, worker.Session); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, reserved, "some-other-session"); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a different session replaced the existing launch session: %v", err)
	}
	again, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker.Token)
	if err != nil || again.BindingID != reserved.BindingID || again.Session != worker.Session {
		t.Fatalf("lost confirmation recovered %+v, %v, want the exact launch %s and session %s", again, err, reserved.BindingID, worker.Session)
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
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, reserved); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("recorded the exit of another process incarnation for this launch: %v", err)
	}
	worker.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if _, err := st.PutClaim(ctx, worker); err != nil {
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

func TestOutsideTaskLaunchKeepsSourceAndExecutingTeamSeparate(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	team, err := st.ReserveTaskTake(ctx, "LEGION-209", "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	worker := tmuxClaim("legion-legion-legion-209-outside-worker")
	worker.Issue, worker.Tree = "LEGION-209", "LEGION-208"
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, worker.Issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	other := tmuxClaim("legion-legion-source-11-tester")
	other.Issue, other.Role = worker.Issue, claim.RoleTester
	other.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: other.Generation, Incarnation: other.Locator.Incarnation}
	if _, err := st.PutClaim(ctx, other); err != nil {
		t.Fatal(err)
	}
	original := claim.TaskLaunch{Issue: "SOURCE-11", Task: "work", Attempt: uuid.NewString(), Launch: 1}
	saved, err := st.ReserveTaskLaunch(ctx, original, team.TeamRun, worker.Token)
	if err != nil || saved.BindingID == "" {
		t.Fatalf("reserve the source launch using the admitted team's run: %+v, %v", saved, err)
	}
	if err := st.RecordTaskSession(ctx, saved, worker.Session); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, saved, worker.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.EndUnstartedTaskLaunch(ctx, saved); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("the unstarted-launch end replaced a bound process: %v", err)
	}
	if err := st.RecordTaskProcessExit(ctx, saved); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a different worker's end settled the source launch: %v", err)
	}
	worker.ProcessEnded = supervise.EndedProcess{At: at(6), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	stale := saved
	stale.Task = "different-task"
	if err := st.RecordTaskProcessExit(ctx, stale); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a proof with another source task settled the launch: %v", err)
	}
	stale = saved
	stale.TeamRun = uuid.NewString()
	if err := st.RecordTaskProcessExit(ctx, stale); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a proof naming another team settled the launch: %v", err)
	}
	if err := st.RecordTaskProcessExit(ctx, saved); err != nil {
		t.Fatalf("the exact worker generation did not end the source launch: %v", err)
	}
	next := original
	next.Launch++
	unstarted, err := st.ReserveTaskLaunch(ctx, next, team.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EndUnstartedTaskLaunch(ctx, unstarted); err != nil {
		t.Fatalf("end a confirmed launch before its process started: %v", err)
	}
	ended, err := st.ReadTaskLaunch(ctx, next, team.TeamRun)
	if err != nil || ended.EndedAt == nil || ended.ExecutionEndedAt == nil || !ended.ExecutionEndedAt.Equal(*ended.EndedAt) {
		t.Fatalf("the unstarted launch did not store one exact end: %+v, %v", ended, err)
	}
	if err := st.BindTaskProcess(ctx, unstarted, worker.Generation); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a late process bound to the ended launch: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from issues where key = $1`, "SOURCE-11").Scan(&count); err != nil || count != 0 {
		t.Fatalf("source admission records = %d, error = %v", count, err)
	}
}

func TestClearingAnUnstartedTaskProcessNamesItsExactLaunch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	worker.State, worker.Locator = supervise.StateLaunching, nil
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	bind := func(task string) SavedTaskLaunch {
		t.Helper()
		take, err := st.ReserveTaskTake(ctx, worker.Issue, task, 1)
		if err != nil {
			t.Fatal(err)
		}
		attempt := uuid.NewString()
		if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatal(err)
		}
		key := claim.TaskLaunch{Issue: worker.Issue, Task: task, Attempt: attempt, Launch: 1}
		saved, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker.Token)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.BindTaskProcess(ctx, saved, worker.Generation); err != nil {
			t.Fatal(err)
		}
		return saved
	}
	cut := bind("work")
	other := bind("another-task")
	if err := st.ClearUnstartedTaskProcess(ctx, cut, worker.Generation+1); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Errorf("the clear of a generation this launch never ran = %v, want ErrTaskCustodyChanged", err)
	}
	stale := cut
	stale.BindingID = uuid.NewString()
	if err := st.ClearUnstartedTaskProcess(ctx, stale, worker.Generation); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Errorf("the clear of another binding of the launch = %v, want ErrTaskCustodyChanged", err)
	}
	if bound, err := st.ReadTaskLaunch(ctx, cut.TaskLaunch, cut.TeamRun); err != nil || bound.ProcessGeneration != worker.Generation {
		t.Fatalf("the clears naming another generation or binding left the launch at process generation %d, %v, want %d", bound.ProcessGeneration, err, worker.Generation)
	}
	if err := st.ClearUnstartedTaskProcess(ctx, cut, worker.Generation); err != nil {
		t.Fatalf("clear the exact unstarted launch: %v", err)
	}
	cleared, err := st.ReadTaskLaunch(ctx, cut.TaskLaunch, cut.TeamRun)
	if err != nil || cleared.ProcessGeneration != 0 {
		t.Fatalf("the cut launch reads process generation %d, %v, want 0", cleared.ProcessGeneration, err)
	}
	kept, err := st.ReadTaskLaunch(ctx, other.TaskLaunch, other.TeamRun)
	if err != nil || kept.ProcessGeneration != worker.Generation {
		t.Fatalf("the clear of one launch left the other at process generation %d, %v, want %d", kept.ProcessGeneration, err, worker.Generation)
	}
	if err := st.ClearUnstartedTaskProcess(ctx, cut, worker.Generation); err != nil {
		t.Fatalf("a repeat of the exact clear = %v, want the cleared launch answered again", err)
	}
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set session = 'ses-imported' where binding_id = $1::uuid`, other.BindingID); err != nil {
		t.Fatal(err)
	}
	if err := st.ClearUnstartedTaskProcess(ctx, other, worker.Generation); err != nil {
		t.Fatalf("clear a launch that an import recorded with its session: %v", err)
	}
	if imported, err := st.ReadTaskLaunch(ctx, other.TaskLaunch, other.TeamRun); err != nil || imported.ProcessGeneration != 0 || imported.Session != "ses-imported" {
		t.Fatalf("the cleared launch with a session reads process generation %d and session %q, %v, want 0 and its session kept", imported.ProcessGeneration, imported.Session, err)
	}
}

func TestSandboxTaskCheckoutUsesRecordedProcessOrImportedSession(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-legion-legion-209-implementer")
	worker.State, worker.Locator = supervise.StateLaunching, nil
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, worker.Issue, "work", 1)
	if err != nil {
		t.Fatal(err)
	}
	attempt := claim.TaskLaunch{Issue: worker.Issue, Task: take.Task, Attempt: uuid.NewString(), Launch: 1}
	saved, err := st.ReserveTaskLaunch(ctx, attempt, take.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Claim: worker.Token, Runtime: runtime.RuntimeSandbox,
		Incarnation: runtime.SandboxIncarnation("pod", worker.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", PodUID: "pod",
			Container: runtime.IssuePodContainer, Generation: worker.Generation}}
	if err := loc.Validate(); err != nil {
		t.Fatal(err)
	}
	saved.SandboxWorktree = "legion/task-copy"
	if err := st.BindTaskProcessAt(ctx, saved, loc); err != nil {
		t.Fatal(err)
	}
	if name, err := st.FirstSandboxTaskWorktree(ctx, attempt); name != nil || err != nil {
		t.Fatalf("the pre-start bind answered checkout %v, %v, want no recorded process", name, err)
	}
	imported := attempt
	imported.Attempt = uuid.NewString()
	if err := CompleteTaskWorkflowImport(ctx, st.Pool(), worker.Issue, uuid.NewString(), nil, []ImportedTaskProcess{{
		TaskLaunch: imported, TaskLaunchProof: claim.TaskLaunchProof{TeamRun: take.TeamRun, BindingID: uuid.NewString()},
		Claim: string(worker.Token), Session: worker.Session, Generation: worker.Generation,
	}}); err != nil {
		t.Fatal(err)
	}
	kept, err := st.ReadTaskLaunch(ctx, imported, take.TeamRun)
	if err != nil || kept.Session != worker.Session || kept.ProcessGeneration != 0 || kept.ProcessLocator != nil {
		t.Fatalf("the import must carry only the task's session, got %+v, %v", kept, err)
	}
	if name, err := st.FirstSandboxTaskWorktree(ctx, imported); name == nil || *name != "" || err != nil {
		t.Fatalf("the imported session answered checkout %v, %v, want the shared checkout", name, err)
	}
	worker.Locator = &loc
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if name, err := st.FirstSandboxTaskWorktree(ctx, attempt); name == nil || *name != saved.SandboxWorktree || err != nil {
		t.Fatalf("the recorded process answered checkout %v, %v, want %q", name, err, saved.SandboxWorktree)
	}
}

func TestUnstartedOutsideReleaseKeepsTheExactParkAndLaunch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	team, err := st.ReserveTaskTake(ctx, "LEGION-209", "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	worker := tmuxClaim("legion-legion-legion-209-outside-worker")
	worker.Issue, worker.Tree = "LEGION-209", "LEGION-208"
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, worker.Issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	reserve := func() SavedTaskLaunch {
		t.Helper()
		launch := claim.TaskLaunch{Issue: "SOURCE-11", Task: "work", Attempt: uuid.NewString(), Launch: 1}
		saved, err := st.ReserveTaskLaunch(ctx, launch, team.TeamRun, worker.Token)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	old := reserve()
	records := record.NewStore()
	var parked []SavedTaskLaunch
	rollback := errors.New("lose the exact park transaction before commit")
	park := func(ctx context.Context, tx pgx.Tx) error {
		changed, err := records.MarkStopped(ctx, tx, []string{worker.Issue}, worker.Issue)
		if err != nil {
			return err
		}
		if len(changed) != 1 || changed[0] != worker.Issue {
			return errors.New("the park did not stop the original executing issue")
		}
		parked, err = EndUnstartedOutsideTaskLaunches(ctx, tx, worker.Issue)
		return err
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := park(ctx, tx); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	held, err := st.ReadTaskLaunch(ctx, old.TaskLaunch, old.TeamRun)
	if err != nil || held.EndedAt != nil || held.ExecutionEndedAt != nil {
		t.Fatalf("a rolled-back stop ended the original binding: %+v, %v", held, err)
	}
	parked = nil
	if err := Transact(ctx, st.Pool(), park); err != nil || len(parked) != 1 ||
		parked[0].BindingID != old.BindingID || parked[0].EndedAt == nil {
		t.Fatalf("committed park did not capture the exact original binding: %+v, %v", parked, err)
	}
	recorded, err := st.ReadTaskLaunch(ctx, old.TaskLaunch, old.TeamRun)
	if err != nil || recorded.ExecutionEndedAt == nil || !recorded.ExecutionEndedAt.Equal(*parked[0].EndedAt) {
		t.Fatalf("the park must commit the execution end with the stop: %+v, %v", recorded, err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.ResumeStopped(ctx, tx, worker.Issue)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fresh := reserve()
	if err := st.EndUnstartedTaskLaunch(ctx, parked[0]); err != nil {
		t.Fatalf("retry of the original end changed after resume: %v", err)
	}
	replayed, err := st.ReadTaskLaunch(ctx, old.TaskLaunch, old.TeamRun)
	if err != nil || replayed.ExecutionEndedAt == nil || !replayed.ExecutionEndedAt.Equal(*recorded.ExecutionEndedAt) {
		t.Fatalf("retry changed the parked launch's durable end: %+v, %v", replayed, err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1 and payload->>'attempt' = $2`,
		workerevent.TaskLaunchExecutionKind, old.Attempt).Scan(&count); err != nil || count != 0 {
		t.Fatalf("park plus retry queued %d execution ends before Dispatch confirmed the launch, want none: %v", count, err)
	}
	if err := st.BindTaskProcess(ctx, old, worker.Generation); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("the now-admitted team's exact old launch bound after its park: %v", err)
	}
	if err := st.BindTaskProcess(ctx, fresh, worker.Generation); err != nil {
		t.Fatalf("the previous park fenced a fresh launch of the same claim and team: %v", err)
	}
}

func TestObservedUnregisteredOutsideProcessEndPublishesItsExactBinding(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	team, err := st.ReserveTaskTake(ctx, "LEGION-209", "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	worker := tmuxClaim("legion-legion-legion-209-outside-worker")
	worker.Issue, worker.Tree = "LEGION-209", "LEGION-208"
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, worker.Issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	original := claim.TaskLaunch{Issue: "SOURCE-11", Task: "work", Attempt: uuid.NewString(), Launch: 1}
	reserved, err := st.ReserveTaskLaunch(ctx, original, team.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, reserved, worker.Generation); err != nil {
		t.Fatal(err)
	}
	saved, err := st.ReadTaskLaunch(ctx, original, team.TeamRun)
	if err != nil || saved.Session != "" || saved.ProcessLocator == nil {
		t.Fatalf("read the unregistered process at its recorded locator: %+v, %v", saved, err)
	}
	exited := runtime.Observation{Locator: *saved.ProcessLocator, Kind: runtime.Gone, At: at(6)}
	wrong := exited
	wrong.Locator.Incarnation += "-stale"
	if err := st.RecordTaskScopeEnd(ctx, saved, wrong); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("the wrong process incarnation closed the outside launch: %v", err)
	}
	for range 2 {
		if err := st.RecordTaskScopeEnd(ctx, saved, exited); err != nil {
			t.Fatal(err)
		}
	}
	next := original
	next.Launch++
	reserved, err = st.ReserveTaskLaunch(ctx, next, team.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, reserved, worker.Generation); err != nil {
		t.Fatal(err)
	}
	beforeRegistration, err := st.ReadTaskLaunch(ctx, next, team.TeamRun)
	if err != nil || beforeRegistration.Session != "" {
		t.Fatalf("read the second launch before its session registers: %+v, %v", beforeRegistration, err)
	}
	if err := st.RecordTaskSession(ctx, beforeRegistration, "session-registered-before-end"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := st.RecordTaskScopeEnd(ctx, beforeRegistration, exited); err != nil {
			t.Fatal(err)
		}
	}
	wantBindings := map[uint64]string{original.Launch: saved.BindingID, next.Launch: beforeRegistration.BindingID}
	rows, err := st.Pool().Query(ctx, `select issue, payload from outbox where kind = $1`, workerevent.TaskLaunchExecutionKind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[uint64]int{}
	for rows.Next() {
		var owner string
		var body []byte
		if err := rows.Scan(&owner, &body); err != nil {
			t.Fatal(err)
		}
		var event workerevent.TaskLaunchExecution
		if err := json.Unmarshal(body, &event); err != nil {
			t.Fatal(err)
		}
		wantSession := ""
		if event.Launch == next.Launch {
			wantSession = "session-registered-before-end"
		}
		proof := event.Execution.ScopeEnd
		if owner != worker.Issue || event.SourceIssue != original.Issue || event.Attempt != original.Attempt ||
			wantBindings[event.Launch] == "" || event.Execution.TeamRun != team.TeamRun ||
			event.Execution.BindingID != wantBindings[event.Launch] || event.Execution.EndedAt != nil ||
			proof == nil || proof.Kind != "stopped" || proof.Generation != worker.Generation ||
			proof.Session != wantSession || !proof.At.Equal(exited.At) {
			t.Fatalf("publish the executing team's exact source-launch end: owner %q, event %+v", owner, event)
		}
		counts[event.Launch]++
	}
	if err := rows.Err(); err != nil || counts[original.Launch] != 1 || counts[next.Launch] != 1 {
		t.Fatalf("expected one durable end per exact binding after replay, got %v, %v", counts, err)
	}
}

func TestReadTaskTeamRequiresASlotAndAnInFlightStatus(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	const issue = "LEGION-209"
	take, err := st.ReserveTaskTake(ctx, issue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		status   string
		admitted bool
	}{
		{"in_progress", true},
		{"testing", true},
		{"needs_review", true},
		{"retro", true},
		{"todo", false},
		{"backlog", false},
		{"icebox", false},
		{"done", false},
	} {
		t.Run(row.status, func(t *testing.T) {
			if _, err := st.Pool().Exec(ctx, `update issues set status = $1 where key = $2`, row.status, issue); err != nil {
				t.Fatal(err)
			}
			team, err := ReadTaskTeam(ctx, st.Pool(), "LEGION", issue, take.TeamRun)
			if err != nil || team.Tree != "LEGION-208" || team.Status != row.status || team.Admitted != row.admitted {
				t.Fatalf("slotted team = %+v, %v, want admission %v at status %s", team, err, row.admitted, row.status)
			}
		})
	}
	if _, err := st.Pool().Exec(ctx, `update issues set status = 'testing' where key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `delete from slots where issue = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if team, err := ReadTaskTeam(ctx, st.Pool(), "LEGION", issue, take.TeamRun); err != nil || team.Status != "testing" || team.Admitted {
		t.Fatalf("in-flight team without a slot = %+v, %v", team, err)
	}
}

func TestTaskCustodyRosterReadsThroughTheLeaderGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := migratedStore(t)
	const issue = "LEGION-209"
	take, err := base.ReserveTaskTake(ctx, issue, "work", 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.ReserveTaskTake(ctx, "OTHER-209", "work", 5); err != nil {
		t.Fatal(err)
	}
	gated, err := OpenGated(ctx, base.Pool().Config().ConnString(), pg.Gate{Project: "LEGION"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	var raw string
	err = gated.Pool().QueryRow(ctx, `select issue from task_issue_custody where issue = $1`, issue).Scan(&raw)
	if !errors.Is(err, pg.ErrWriteOutsideTransaction) {
		t.Fatalf("unguarded roster read = %q, %v, want the pool to refuse a read outside a transaction", raw, err)
	}
	issues, err := gated.HeldTaskIssues(ctx, "LEGION")
	if err != nil || len(issues) != 1 || issues[0] != issue {
		t.Fatalf("startup custody roster = %v, %v, want only %s", issues, err, issue)
	}
	team, err := gated.TaskTeamRun(ctx, issue)
	if err != nil || team != take.TeamRun {
		t.Fatalf("current custody team = %q, %v, want %s", team, err, take.TeamRun)
	}
	pending, found, err := gated.PendingTaskTake(ctx, issue, "work")
	if err != nil || !found || pending != take {
		t.Fatalf("pending take = %+v, %t, %v, want %+v", pending, found, err, take)
	}
}

// A launch the task workflow import wrote for a run the release before left open carries that
// release's process generation. The new daemon resumes the run's session at a later generation, and
// the launch binds there only while Dispatch holds it as that writer sent it (the import's receipted
// payload, or a receipted continuation): the same attempt, number, binding and session, unretired;
// and only in the claim's live session, not ended, and holding no process of its own.
func TestAnImportedLaunchBindsTheResumedSessionOfALaterGeneration(t *testing.T) {
	t.Parallel()
	// A continuation keeps an attempt the import's payload did not hold; its kept request names it.
	const continued = `update task_workflow_imports set payload = jsonb_build_object('attempts', '[]'::jsonb)
			where issue = 'LEGION-209' and $1::uuid is not null` + "; " + `insert into task_workflow_continuations (issue, run, legacy, request)
		select l.issue, l.attempt, '{}', jsonb_build_object('attempt', jsonb_build_object('id', l.attempt::text, 'current', true,
			'launches', jsonb_build_array(jsonb_build_object('number', l.launch, 'session', l.session,
				'binding_id', l.binding_id::text, 'retired', false))))
		from task_agent_launches l where l.binding_id = $1::uuid`
	for _, tc := range []struct {
		name, change string
		binds        bool
	}{
		{name: "the import's launch in the claim's session", binds: true},
		{name: "the launch a receipted continuation wrote", binds: true, change: continued + `; update task_workflow_continuations set receipt = '{}' where $1::uuid is not null`},
		{name: "the launch of a continuation Dispatch has not answered", change: continued},
		{name: "the claim moved to another session", change: `update claims c set session = 'ses_other'
			from task_agent_launches l where l.binding_id = $1::uuid and c.token = l.claim_token`},
		{name: "the retained import names another session", change: `update task_workflow_imports
			set payload = jsonb_set(payload, '{attempts,0,launches,0,session}', '"ses_other"')
			where issue = 'LEGION-209' and $1::uuid is not null`},
		{name: "a launch the import did not write", change: `update task_workflow_imports set payload = jsonb_build_object('attempts', '[]'::jsonb)
			where issue = 'LEGION-209' and $1::uuid is not null`},
		{name: "a launch of the same attempt the import numbered otherwise", change: `update task_workflow_imports
			set payload = jsonb_set(payload, '{attempts,0,launches,0,number}', '2') where issue = 'LEGION-209' and $1::uuid is not null`},
		{name: "a launch whose binding the import did not give", change: `update task_workflow_imports
			set payload = jsonb_set(payload, '{attempts,0,launches,0,binding_id}', to_jsonb(gen_random_uuid()::text))
			where issue = 'LEGION-209' and $1::uuid is not null`},
		{name: "a launch the import retired", change: `update task_workflow_imports
			set payload = jsonb_set(payload, '{attempts,0,launches,0,retired}', 'true') where issue = 'LEGION-209' and $1::uuid is not null`},
		{name: "a launch of an import Dispatch has not answered",
			change: `update task_workflow_imports set imported_at = null where issue = 'LEGION-209' and $1::uuid is not null`},
		{name: "an ended launch", change: `update task_agent_launches set ended_at = now() where binding_id = $1::uuid`},
		{name: "a launch that holds a process",
			change: `update task_agent_launches l set process_locator = c.locator from claims c where c.token = l.claim_token and l.binding_id = $1::uuid`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
			exec := func(sql string, args ...any) {
				t.Helper()
				if tag, err := st.Pool().Exec(ctx, sql, args...); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("%s: %v, %d rows", sql, err, tag.RowsAffected())
				}
			}
			seedTaskCustodyIssue(t, st)
			worker := tmuxClaim("legion-LEGION-209-implementer")
			if _, err := st.PutClaim(ctx, worker); err != nil {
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
			saved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: worker.Issue, Task: "work", Attempt: attempt, Launch: 1}, take.TeamRun, worker.Token)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskSession(ctx, saved, worker.Session); err != nil {
				t.Fatal(err)
			}
			// The import wrote the launch at the generation of the process the release before ran.
			before := worker.Generation - 1
			exec(`update task_agent_launches set process_generation = $2 where binding_id = $1::uuid`, saved.BindingID, before)
			exec(`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
				values ('LEGION-209', 'LEGION', $1::uuid, 1, '[]', '{}', jsonb_build_object('attempts', jsonb_build_array(jsonb_build_object(
					'id', $2::text, 'current', true, 'launches', jsonb_build_array(jsonb_build_object('number', 1, 'session', $3::text,
						'binding_id', $4::text, 'retired', false))))), '{}', now())`,
				uuid.NewString(), attempt, worker.Session, saved.BindingID)
			for change := range strings.SplitSeq(tc.change, "; ") {
				if change != "" {
					exec(change, saved.BindingID)
				}
			}
			err = st.BindTaskProcess(ctx, saved, worker.Generation)
			var bound uint64
			if scan := st.Pool().QueryRow(ctx, `select process_generation from task_agent_launches where binding_id = $1::uuid`, saved.BindingID).Scan(&bound); scan != nil {
				t.Fatal(scan)
			}
			if tc.binds && (err != nil || bound != worker.Generation) {
				t.Fatalf("bind the import's launch to the resumed session = %v, generation %d; want it bound at %d", err, bound, worker.Generation)
			}
			if !tc.binds && (!errors.Is(err, ErrTaskCustodyChanged) || bound != before) {
				t.Fatalf("bind = %v, generation %d; want ErrTaskCustodyChanged and the launch left at %d", err, bound, before)
			}
		})
	}
}

// The task workflow import gives the run of a claim the release before failed at its held step the
// claim's session as its launch. That launch is the claim's to go on in only while nothing moved
// since the import: the claim is still failed at the generation the import recorded, failed before
// the import completed and holds no process, and the launch is the import's, in the claim's
// session, not ended and holding no process of its own.
func TestTheImportsLaunchOfAClaimTheReleaseBeforeFailedIsKnownOnlyUntilItMoves(t *testing.T) {
	t.Parallel()
	process, err := json.Marshal(tmuxClaim("legion-LEGION-209-implementer").Locator)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, change string
		withProcess  bool
		sessionOnly  bool
		imported     bool
	}{
		{name: "the claim the release before failed, in its session", imported: true},
		{name: "a process-free import identifies the failed claim in its retained source", sessionOnly: true, imported: true},
		{name: "a process-free import has no retained claim", sessionOnly: true,
			change: `update task_workflow_imports set legacy = '{}' where issue = 'LEGION-209' and $1 <> ''`},
		{name: "a process-free import names another claim", sessionOnly: true,
			change: `update task_workflow_imports set legacy = jsonb_set(legacy, '{claims,0,token}', '"legion-LEGION-209-tester"')
				where issue = 'LEGION-209' and $1 <> ''`},
		{name: "a process-free import names another session", sessionOnly: true,
			change: `update task_workflow_imports set legacy = jsonb_set(legacy, '{claims,0,session}', '"ses_other"')
				where issue = 'LEGION-209' and $1 <> ''`},
		{name: "a process-free claim ran again since the import", sessionOnly: true,
			change: `update claims set generation = generation + 1 where token = $1`},
		{name: "a process-free import names another launch binding", sessionOnly: true,
			change: `update task_workflow_imports set payload = jsonb_set(payload, '{attempts,0,launches,0,binding_id}',
				'"ef054c14-4443-4ce0-8bdd-67cfdac9ecf7"') where issue = 'LEGION-209' and $1 <> ''`},
		{name: "the claim failed because it never registered",
			change: `update claims set failure_cause = 'never_registered' where token = $1`, imported: true},
		{name: "the claim failed during a provider turn",
			change: `update claims set failure_cause = 'provider_error' where token = $1`},
		{name: "the claim has no failure cause",
			change: `update claims set failure_cause = '' where token = $1`},
		{name: "a claim failed before the claims kept the time of a failure",
			change: `update claims set failed_at = null where token = $1`, imported: true},
		{name: "a claim that failed after the import", change: `update claims set failed_at = now() + interval '1 hour' where token = $1`},
		{name: "a claim that ran again since the import", change: `update claims set generation = generation + 1 where token = $1`},
		{name: "a claim that is not failed", change: `update claims set state = 'queued' where token = $1`},
		{name: "a claim that holds a process", change: `update claims set locator = $2::jsonb where token = $1`, withProcess: true},
		{name: "a launch in another session", change: `update task_agent_launches set session = 'ses_other' where claim_token = $1`},
		{name: "a launch the import did not write",
			change: `update task_workflow_imports set payload = jsonb_build_object('attempts', '[]'::jsonb) where issue = 'LEGION-209' and $1 <> ''`},
		{name: "an import not yet completed", change: `update task_workflow_imports set imported_at = null where issue = 'LEGION-209' and $1 <> ''`},
		{name: "an ended launch", change: `update task_agent_launches set ended_at = now() where claim_token = $1`},
		{name: "a launch that holds a process", change: `update task_agent_launches set process_locator = $2::jsonb where claim_token = $1`, withProcess: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
			exec := func(sql string, args ...any) {
				t.Helper()
				if tag, err := st.Pool().Exec(ctx, sql, args...); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("%s: %v, %d rows", sql, err, tag.RowsAffected())
				}
			}
			seedTaskCustodyIssue(t, st)
			worker := tmuxClaim("legion-LEGION-209-implementer")
			// The release before failed the claim: its launch failed at each try, and no process is left.
			worker.State, worker.Locator = supervise.StateFailed, nil
			worker.Failure, worker.FailureCause = "launch failures ran out", supervise.CauseLaunchRefused
			if tc.sessionOnly {
				worker.Generation = 1
			}
			if _, err := st.PutClaim(ctx, worker); err != nil {
				t.Fatal(err)
			}
			exec(`update claims set failed_at = now() - interval '1 hour' where token = $1`, string(worker.Token))
			take, err := st.ReserveTaskTake(ctx, worker.Issue, "work", 1)
			if err != nil {
				t.Fatal(err)
			}
			attempt := uuid.NewString()
			if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
				t.Fatal(err)
			}
			saved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: worker.Issue, Task: "work", Attempt: attempt, Launch: 1}, take.TeamRun, worker.Token)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskSession(ctx, saved, worker.Session); err != nil {
				t.Fatal(err)
			}
			if !tc.sessionOnly {
				exec(`update task_agent_launches set process_generation = $2 where binding_id = $1::uuid`, saved.BindingID, worker.Generation)
			}
			exec(`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
				values ('LEGION-209', 'LEGION', $1::uuid, 1, '[]',
					jsonb_build_object('claims', jsonb_build_array(jsonb_build_object(
						'token', $4::text, 'session', $3::text, 'generation', $5::bigint, 'state', 'failed',
						'failure_cause', 'launch_refused', 'ended_generation', 0))),
					jsonb_build_object('attempts', jsonb_build_array(jsonb_build_object(
						'id', $2::text, 'team_run', $6::text, 'current', true, 'launches', jsonb_build_array(jsonb_build_object(
							'number', 1, 'session', $3::text, 'binding_id', $7::text, 'agent_key', $4::text, 'retired', false))))),
					'{}', now())`, uuid.NewString(), attempt, worker.Session, worker.Token, worker.Generation, saved.TeamRun, saved.BindingID)
			if tc.change != "" {
				args := []any{string(worker.Token)}
				if tc.withProcess {
					args = append(args, string(process))
				}
				exec(tc.change, args...)
			}
			imported, err := st.ImportedLaunchOfAFailedClaim(ctx, saved)
			if err != nil || imported != tc.imported {
				t.Fatalf("the launch %+v is the import's launch of a claim the release before failed = %t, %v; want %t", saved.TaskLaunch, imported, err, tc.imported)
			}
		})
	}
}

func seedTaskCustodyIssue(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION', 'LEGION-208', 'Durable launch', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
}

// A native task start reads its issue's recorded tree before its insert transaction (daemon/task_launch.go), and a
// join moves that issue into another tree. The issue's row orders the two: the insert re-reads the tree FOR SHARE in
// its own READ COMMITTED transaction and refuses a moved issue, and the join's locked read takes the moving issues'
// rows FOR UPDATE before it reads their claims, so it sees every insert that reached the row first.
//
// A join may also make the member row of an issue that has no record (plan J-b). With no row, FOR SHARE locks nothing
// and the join's claim read does not see an uncommitted insert, so each side that finds no row takes
// LockNativeTaskIssue and reads the row again: the launch before its insert of the claim, the join before its read of
// the issue's claims and its insert of the row.
func TestANativeTaskClaimAndAJoinOrderEachOtherOnTheIssueRow(t *testing.T) {
	t.Parallel()
	const (
		project    = "LEGION"
		moving     = "LEGION-209"
		oldTree    = "LEGION-208"
		joinedTree = "LEGION-300"
		claimsOf   = "legion"
		unrecorded = "LEGION-210"
	)
	// native is the claim a native task start admits (daemon/task_launch.go): queued, with no process yet.
	native := func(t *testing.T, issue, tree string) supervise.Claim {
		t.Helper()
		token, err := claim.NewToken(claimsOf, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		return supervise.Claim{Token: token, Project: claimsOf, Issue: issue, Tree: tree, Role: claim.RoleImplementer, State: supervise.StateQueued}
	}
	joinReadOf := func(ctx context.Context, tx pgx.Tx, issue string) ([]MovingIssueClaim, error) {
		return LockMovingIssueClaims(ctx, tx, project, claimsOf, []string{issue})
	}
	joinRead := func(ctx context.Context, tx pgx.Tx) ([]MovingIssueClaim, error) {
		return joinReadOf(ctx, tx, moving)
	}
	// noRow fails a membership join whose read after LockNativeTaskIssue finds the issue's row.
	noRow := func(ctx context.Context, tx pgx.Tx, issue string) error {
		var tree string
		err := tx.QueryRow(ctx, `select tree from issues where project = $1 and key = $2`, project, issue).Scan(&tree)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return errors.Join(err, fmt.Errorf("the membership join found %s recorded in %q", issue, tree))
	}
	seen := func(t *testing.T, found []MovingIssueClaim, c supervise.Claim) {
		t.Helper()
		for _, f := range found {
			if f.Token == c.Token && f.Issue == c.Issue && f.Tree == c.Tree {
				return
			}
		}
		t.Fatalf("the join's locked read returned %+v, want the claim %s of %s in tree %s", found, c.Token, c.Issue, c.Tree)
	}
	admitted := func(t *testing.T, st *Store, c supervise.Claim) {
		t.Helper()
		stored, found, err := st.ReadClaim(t.Context(), c.Token)
		if err != nil || !found || stored.Issue != c.Issue || stored.Tree != c.Tree {
			t.Fatalf("the claim %s = %+v (found %t, %v), want it for %s in tree %s", c.Token, stored, found, err, c.Issue, c.Tree)
		}
	}
	absent := func(t *testing.T, st *Store, c supervise.Claim) {
		t.Helper()
		stored, found, err := st.ReadClaim(t.Context(), c.Token)
		if err != nil || found {
			t.Fatalf("the refused claim %s has a row %+v (found %t, %v), want none", c.Token, stored, found, err)
		}
	}
	refusedAs := func(t *testing.T, err error, issue, claimed, recorded string) {
		t.Helper()
		var moved *TaskClaimTreeMovedError
		if !errors.Is(err, ErrTaskCustodyChanged) || !errors.As(err, &moved) ||
			moved.Issue != issue || moved.Claimed != claimed || moved.Recorded != recorded {
			t.Fatalf("the stale insert = %v, want a custody change that names %s, built in %s and recorded in %s", err, issue, claimed, recorded)
		}
	}
	refused := func(t *testing.T, err error) {
		t.Helper()
		refusedAs(t, err, moving, oldTree, joinedTree)
	}
	// waitedOn fails the test when the call ends before some backend is seen waiting on holder.
	waitedOn := func(t *testing.T, st *Store, what string, holder int32, ended chan error) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			select {
			case err := <-ended:
				t.Fatalf("%s: it ended (%v) before it was seen waiting on backend %d", what, err, holder)
			default:
			}
			var waits bool
			if err := st.Pool().QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
				where $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&waits); err != nil {
				t.Fatalf("read whether a backend waits on %d: %v", holder, err)
			}
			return waits
		})
	}
	// join holds the join's transaction open after its locked read, which must find no claim, and, when move is
	// set, after the join's write of the issue's tree. That write stands in for the workflow's join; the store's
	// part under test is the locked read.
	join := func(t *testing.T, st *Store, move bool) (backend int32, ended chan error, release func()) {
		t.Helper()
		held, free := make(chan struct{}), make(chan struct{})
		release = sync.OnceFunc(func() { close(free) })
		t.Cleanup(release)
		backend, ended = begun(t, st, "the join", func(ctx context.Context, tx pgx.Tx) error {
			found, err := joinRead(ctx, tx)
			if err != nil || len(found) != 0 {
				return errors.Join(err, fmt.Errorf("the join found claims %+v before any launch", found))
			}
			if move {
				if _, err := tx.Exec(ctx, `update issues set tree = $2 where key = $1`, moving, joinedTree); err != nil {
					return err
				}
			}
			close(held)
			<-free
			return nil
		})
		testwait.Receive(t, "the join to hold the issue's row", held)
		return backend, ended, release
	}
	// member holds a membership join's transaction open after it took the issue's lock, read the issue's row again and
	// its claims, which must be none, and, when insert is set, after it inserted the issue's member row in the joined
	// tree. The insert stands in for the workflow's membership (plan J-b); the store's part under test is the lock and
	// the reads.
	member := func(t *testing.T, st *Store, issue string, insert bool) (backend int32, ended chan error, release func()) {
		t.Helper()
		held, free := make(chan struct{}), make(chan struct{})
		release = sync.OnceFunc(func() { close(free) })
		t.Cleanup(release)
		backend, ended = begun(t, st, "the membership join", func(ctx context.Context, tx pgx.Tx) error {
			if err := LockNativeTaskIssue(ctx, tx, issue); err != nil {
				return err
			}
			if err := noRow(ctx, tx, issue); err != nil {
				return err
			}
			found, err := joinReadOf(ctx, tx, issue)
			if err != nil || len(found) != 0 {
				return errors.Join(err, fmt.Errorf("the membership join found claims %+v before any launch", found))
			}
			if insert {
				if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, $2, $3, 'Joined member', 'implementing', 1, 'in_progress', 'A', 1)`, issue, project, joinedTree); err != nil {
					return err
				}
			}
			close(held)
			<-free
			return nil
		})
		testwait.Receive(t, "the membership join to hold the issue's lock", held)
		return backend, ended, release
	}

	t.Run("a launch committed before the join is in the join's locked read", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		seedTaskCustodyIssue(t, st)
		c := native(t, moving, oldTree)
		if err := st.AdmitTaskClaim(t.Context(), c, project); err != nil {
			t.Fatalf("admit the launch's claim in the recorded tree: %v", err)
		}
		var found []MovingIssueClaim
		if err := Transact(t.Context(), st.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
			found, err = joinRead(ctx, tx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		seen(t, found, c)
	})

	t.Run("a launch in flight before the join holds the join's read until its claim commits", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		seedTaskCustodyIssue(t, st)
		c := native(t, moving, oldTree)
		inserted, free := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(free) })
		t.Cleanup(release)
		launch, launchEnded := begun(t, st, "the launch's insert", func(ctx context.Context, tx pgx.Tx) error {
			if err := st.admitTaskClaim(ctx, tx, c, project); err != nil {
				return err
			}
			close(inserted)
			<-free
			return nil
		})
		testwait.Receive(t, "the launch's claim to be inserted and not yet committed", inserted)
		var found []MovingIssueClaim
		reader, readEnded := begun(t, st, "the join's locked read", func(ctx context.Context, tx pgx.Tx) (err error) {
			found, err = joinRead(ctx, tx)
			return err
		})
		if overtakes(t, st, "the join's locked read to wait for the launch's row lock", reader, launch, readEnded) {
			t.Fatalf("the join's locked read ended (%v) while the launch's insert was open", <-readEnded)
		}
		release()
		if err := testwait.Receive(t, "the launch to commit", launchEnded); err != nil {
			t.Fatalf("the launch's insert: %v", err)
		}
		if err := testwait.Receive(t, "the join's locked read to end", readEnded); err != nil {
			t.Fatalf("the join's locked read: %v", err)
		}
		seen(t, found, c)
	})

	t.Run("a launch that read the tree before a committed join is refused", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		seedTaskCustodyIssue(t, st)
		_, ended, release := join(t, st, true)
		release()
		if err := testwait.Receive(t, "the join to commit", ended); err != nil {
			t.Fatalf("the join: %v", err)
		}
		c := native(t, moving, oldTree)
		refused(t, st.AdmitTaskClaim(t.Context(), c, project))
		absent(t, st, c)
	})

	t.Run("a launch that read the tree before a join in flight waits for it and is refused", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		seedTaskCustodyIssue(t, st)
		holder, ended, release := join(t, st, true)
		c := native(t, moving, oldTree)
		insertEnded := make(chan error, 1)
		go func() { insertEnded <- st.AdmitTaskClaim(context.Background(), c, project) }()
		waitedOn(t, st, "the stale launch's insert to wait for the join's row lock", holder, insertEnded)
		release()
		if err := testwait.Receive(t, "the join to commit", ended); err != nil {
			t.Fatalf("the join: %v", err)
		}
		refused(t, testwait.Receive(t, "the stale launch's insert to end", insertEnded))
		absent(t, st, c)
	})

	t.Run("a launch that waited for a join that moved nothing is admitted in the recorded tree", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		seedTaskCustodyIssue(t, st)
		holder, ended, release := join(t, st, false)
		c := native(t, moving, oldTree)
		insertEnded := make(chan error, 1)
		go func() { insertEnded <- st.AdmitTaskClaim(context.Background(), c, project) }()
		waitedOn(t, st, "the launch's insert to wait for the join's row lock", holder, insertEnded)
		release()
		if err := testwait.Receive(t, "the join to commit", ended); err != nil {
			t.Fatalf("the join: %v", err)
		}
		if err := testwait.Receive(t, "the launch's insert to end", insertEnded); err != nil {
			t.Fatalf("the insert after a join that moved nothing: %v", err)
		}
		admitted(t, st, c)
	})

	t.Run("an outside task's claim does not read the issue's record", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		seedTaskCustodyIssue(t, st)
		c := native(t, moving, "OUTSIDE-1")
		if err := st.AdmitTaskClaim(t.Context(), c, ""); err != nil {
			t.Fatalf("admit an outside task's claim: %v", err)
		}
		admitted(t, st, c)
	})

	// No join is in flight here. The subtests after this one order a native claim of an issue with no record against a
	// membership join (plan J-b).
	t.Run("a native claim of an issue with no record is admitted as before", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		c := native(t, "LEGION-210", oldTree)
		if err := st.AdmitTaskClaim(t.Context(), c, project); err != nil {
			t.Fatalf("admit the claim of an unrecorded issue: %v", err)
		}
		admitted(t, st, c)
	})

	t.Run("a launch in flight for an issue with no record holds a membership join until its claim commits", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		c := native(t, unrecorded, unrecorded)
		inserted, free := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(free) })
		t.Cleanup(release)
		launch, launchEnded := begun(t, st, "the launch's insert", func(ctx context.Context, tx pgx.Tx) error {
			if err := st.admitTaskClaim(ctx, tx, c, project); err != nil {
				return err
			}
			close(inserted)
			<-free
			return nil
		})
		testwait.Receive(t, "the launch's claim to be inserted and not yet committed", inserted)
		var found []MovingIssueClaim
		joiner, joinEnded := begun(t, st, "the membership join's claim read", func(ctx context.Context, tx pgx.Tx) (err error) {
			if err := LockNativeTaskIssue(ctx, tx, unrecorded); err != nil {
				return err
			}
			if err := noRow(ctx, tx, unrecorded); err != nil {
				return err
			}
			found, err = joinReadOf(ctx, tx, unrecorded)
			return err
		})
		if overtakes(t, st, "the membership join to wait for the launch's issue lock", joiner, launch, joinEnded) {
			t.Fatalf("the membership join's claim read ended (%v) while the launch's insert was open", <-joinEnded)
		}
		release()
		if err := testwait.Receive(t, "the launch to commit", launchEnded); err != nil {
			t.Fatalf("the launch's insert: %v", err)
		}
		if err := testwait.Receive(t, "the membership join's claim read to end", joinEnded); err != nil {
			t.Fatalf("the membership join's claim read: %v", err)
		}
		seen(t, found, c)
	})

	t.Run("a launch for an issue with no record waits for a membership join in flight and is refused", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		holder, ended, release := member(t, st, unrecorded, true)
		c := native(t, unrecorded, unrecorded)
		insertEnded := make(chan error, 1)
		go func() { insertEnded <- st.AdmitTaskClaim(context.Background(), c, project) }()
		waitedOn(t, st, "the launch's insert to wait for the membership join's issue lock", holder, insertEnded)
		release()
		if err := testwait.Receive(t, "the membership join to commit", ended); err != nil {
			t.Fatalf("the membership join: %v", err)
		}
		refusedAs(t, testwait.Receive(t, "the launch's insert to end", insertEnded), unrecorded, unrecorded, joinedTree)
		absent(t, st, c)
	})

	t.Run("a launch for an issue with no record that waited for a join that made no row is admitted as before", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		holder, ended, release := member(t, st, unrecorded, false)
		c := native(t, unrecorded, unrecorded)
		insertEnded := make(chan error, 1)
		go func() { insertEnded <- st.AdmitTaskClaim(context.Background(), c, project) }()
		waitedOn(t, st, "the launch's insert to wait for the join's issue lock", holder, insertEnded)
		release()
		if err := testwait.Receive(t, "the join to commit", ended); err != nil {
			t.Fatalf("the join: %v", err)
		}
		if err := testwait.Receive(t, "the launch's insert to end", insertEnded); err != nil {
			t.Fatalf("the insert after a join that made no row: %v", err)
		}
		admitted(t, st, c)
	})
}
