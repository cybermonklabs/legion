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
	worker.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, reserved); err != nil {
		t.Fatal(err)
	}
	replacement, err := st.ReserveTaskLaunch(ctx, next, take.TeamRun, worker.Token)
	if err != nil || replacement.Launch != 2 || replacement.BindingID == reserved.BindingID {
		t.Fatalf("replacement = %+v, %v, want a new exact launch after the process ended", replacement, err)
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
	worker := tmuxClaim("legion-legion-source-11-implementer")
	worker.Issue = "SOURCE-11"
	if err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	other := tmuxClaim("legion-legion-source-11-tester")
	other.Issue, other.Role = worker.Issue, claim.RoleTester
	other.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: other.Generation, Incarnation: other.Locator.Incarnation}
	if err := st.PutClaim(ctx, other); err != nil {
		t.Fatal(err)
	}
	original := claim.TaskLaunch{Issue: worker.Issue, Task: "work", Attempt: uuid.NewString(), Launch: 1}
	saved, err := st.ReserveTaskLaunch(ctx, original, team.TeamRun, worker.Token)
	if err != nil || saved.BindingID == "" {
		t.Fatalf("reserve the source launch using the admitted team's run: %+v, %v", saved, err)
	}
	placement := report.Placement{Workspace: "worktree", PlaceKey: "work", Repository: "source/widgets"}
	if err := st.RecordTaskConfirmation(ctx, saved, placement, worker.Session); err != nil {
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
	if err := st.PutClaim(ctx, worker); err != nil {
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
	if err := st.RecordTaskConfirmation(ctx, unstarted, placement, worker.Session); err != nil {
		t.Fatal(err)
	}
	if err := st.EndUnstartedTaskLaunch(ctx, unstarted); err != nil {
		t.Fatalf("end a confirmed launch before its process started: %v", err)
	}
	if err := st.BindTaskProcess(ctx, unstarted, worker.Generation); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Fatalf("a late process bound to the ended launch: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from issues where key = $1`, worker.Issue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("source admission records = %d, error = %v", count, err)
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

func seedTaskCustodyIssue(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION', 'LEGION-208', 'Durable launch', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
}
