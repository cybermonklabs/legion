package workflow

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// noTx is a transaction that runs no statement, the one a test's store.TransactWith begins
// (noTxPool). The fixture's record readers use their own transaction. Every statement method
// is the embedded interface's, nil here: a reader that uses the outer transaction fails the test.
type noTx struct{ pgx.Tx }

func (noTx) Commit(context.Context) error   { return nil }
func (noTx) Rollback(context.Context) error { return nil }

// noTxPool begins a noTx.
type noTxPool struct{}

func (noTxPool) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return noTx{}, nil }

// startRecords is taskRecords that also answers run for the run of any claim (RoleRun) and
// keeps each row a start writes in queued (Enqueue, EnqueueStart): what a ready worker's
// start and the send of an owed entry read and write.
type startRecords struct {
	taskRecords
	run    record.RoleRun
	queued *[]record.OutboxRow
}

func (s startRecords) RoleRun(context.Context, pgx.Tx, claim.Token, record.Issue, claim.Role) (record.RoleRun, error) {
	return s.run, nil
}

func (s startRecords) GiveRunTask(ctx context.Context, _ pgx.Tx, ref record.StepRef, task string, pull record.PullRequestSnapshot) error {
	return s.Store.GiveRunTask(ctx, s.tx, ref, task, pull)
}

func (s startRecords) Enqueue(_ context.Context, _ pgx.Tx, row record.OutboxRow) error {
	*s.queued = append(*s.queued, row)
	return nil
}

func (s startRecords) EnqueueStart(_ context.Context, _ pgx.Tx, row record.OutboxRow) error {
	*s.queued = append(*s.queued, row)
	return nil
}

// inNoTx runs write in a commit scope over no database (noTxPool), failing the test on its error.
func inNoTx(t *testing.T, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactWith(context.Background(), noTxPool{}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, write); err != nil {
		t.Fatal(err)
	}
}

// oneQueuedStart is the one supervise request among rows, failing the test unless there is one.
func oneQueuedStart(t *testing.T, rows []record.OutboxRow) record.SuperviseRequest {
	t.Helper()
	if len(rows) != 1 {
		t.Fatalf("the rows queued = %+v, want one start", rows)
	}
	payload, err := record.DecodeOutboxPayload(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	start, ok := payload.(record.SuperviseRequest)
	if !ok {
		t.Fatalf("the row queued is %T, want a start", payload)
	}
	return start
}

// The ready of a reviewer level with its entry is given its phase's resume task naming the round
// of its stored run's task (readyWorkerTask): at that task's own phase and reviewer's report row,
// as a reviewer's start queued without its round names it (RoundTask); never at the issue's
// aggregate phase or another task's round. On roundKey's plan (roundIssue), a's reviewer reviewed
// head-a at entry 1, which its claim was given, and b's reviewer-2 head-b at entry 2. With both
// tasks at their reviewer's step, a's ready names head-a and entry 1, and it still does with b back
// at its tester's step, where the issue stands in testing. A plan of one task names that task's
// own round too.
//
// Reading the round at the issue's phase instead of the reviewer's task would name no round for
// a's ready while b tests.
func TestAReadyReviewersResumeNamesTheRoundOfItsOwnTask(t *testing.T) {
	t.Parallel()
	token := agentClaim(t, roundKey, "reviewer")
	reviewer := func(task string, entry int64, head string) record.PhaseRow {
		n := 1
		if task == "b" {
			n = 2
		}
		worker := agentClaim(t, roundKey, roundSteps(task, n)[2].Agent)
		return record.PhaseRow{Issue: roundKey, Role: claim.RoleReviewer, Claim: worker, StepTask: task, StepPlace: 3, Entry: entry,
			EntryTask: "Review " + task + ".", ReviewedHead: head,
			Reviews: map[claim.Token]record.ReviewRead{worker: {Head: head, Entry: entry}}}
	}
	rows := []record.PhaseRow{reviewer("a", 1, "head-a"), reviewer("b", 2, "head-b")}
	level := record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateReady, GivenEntry: 1}}
	ready := func(t *testing.T, issue record.Issue, stored *record.StoredPlan) record.SuperviseRequest {
		t.Helper()
		var queued []record.OutboxRow
		records := startRecords{taskRecords: taskRecordsAt(t, issue, stored, rows), run: level, queued: &queued}
		e := New(records, Config{}, slog.New(slog.DiscardHandler), testCore)
		inNoTx(t, func(ctx context.Context, tx pgx.Tx) error {
			runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
			if err != nil {
				return err
			}
			scope, stepped, works, err := readyStepOf(issue, records.plan, claim.RoleReviewer, token, runs)
			if err != nil {
				return err
			}
			if !stepped || !works {
				t.Fatalf("a's reviewer ready selects a step %t and works it %t, want both", stepped, works)
			}
			return e.readyWorkerTask(ctx, tx, issue, scope, intake.ClaimReady{Issue: roundKey, Role: claim.RoleReviewer, Launch: 2}, token, rows)
		})
		start := oneQueuedStart(t, queued)
		run, found, err := records.RunOfClaim(t.Context(), nil, issue.Key, issue.Generation, token)
		if err != nil || !found {
			t.Fatalf("read the resumed review run: found %t, %v", found, err)
		}
		if run.Entry.Given == "" || !strings.HasPrefix(start.Task, run.Entry.Given) {
			t.Fatalf("the resumed run keeps %q, want the task sent to its reviewer", run.Entry.Given)
		}
		if want := (record.PullRequestSnapshot{Known: true}); run.Entry.GivenPull != want {
			t.Fatalf("the resumed run's pull request selection = %+v, want a known absence", run.Entry.GivenPull)
		}
		return start
	}
	for _, tc := range []struct {
		name     string
		aAt, bAt int
	}{
		{"both tasks at their reviewer's step", 3, 3},
		{"b back at its tester's step, which the issue stands at", 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue, stored := roundIssue(t, tc.aAt, tc.bAt)
			issue.Tree = roundKey
			start := ready(t, issue, stored)
			round := reviewround.RoundSentence("head-a")
			if !start.ResumeTask || !start.RoundNamed || start.PlanTask != "a" || !strings.HasSuffix(start.Task, round) {
				t.Errorf("the ready of a's reviewer while %s stands in %s queued %+v, want a's resume task ending with %q", roundKey, issue.Phase, start, round)
			}
		})
	}

	t.Run("a plan of one task", func(t *testing.T) {
		t.Parallel()
		stored := &record.StoredPlan{
			Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: stepPlace(3)}},
			Steps: map[string][]record.PlanStep{"a": roundSteps("a", 1)},
		}
		issue := record.Issue{Key: roundKey, Project: "legion", Phase: phase.Reviewing, Generation: 1, Tree: roundKey}
		issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 3, Role: "reviewer",
			Agent: "reviewer", At: 3}})
		start := ready(t, issue, stored)
		round := reviewround.RoundSentence("head-a")
		if !start.RoundNamed || !strings.HasSuffix(start.Task, round) {
			t.Errorf("the ready of the reviewer of %s's one task queued %+v, want its resume task ending with %q, as before", roundKey, start, round)
		}
	})
}
