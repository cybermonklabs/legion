package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// commitsWaitingRow is one step record row of LEGION-208 the outbox still holds: the record's id,
// whether it names a commit, and how many times the row ran.
type commitsWaitingRow struct {
	id       string
	commits  bool
	attempts int
}

// waitingStepRecords is each step record row of LEGION-208 the outbox holds, in the order they were
// queued.
func waitingStepRecords(t *testing.T, pool *store.Pool) []commitsWaitingRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'id', payload ? 'startCommit' or payload ? 'endCommit', attempts
		from outbox where kind = $1 and issue = 'LEGION-208' order by id`, string(record.OutboxKindStepRecord))
	if err != nil {
		t.Fatalf("read the step record rows of LEGION-208: %v", err)
	}
	waiting, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (commitsWaitingRow, error) {
		var w commitsWaitingRow
		return w, row.Scan(&w.id, &w.commits, &w.attempts)
	})
	if err != nil {
		t.Fatalf("read the step record rows of LEGION-208: %v", err)
	}
	return waiting
}

// runStepRecords moves clock past the longest backoff, so each row a run retried is due, then runs
// each step record row of LEGION-208 that is due, through the record lane's own claim, run and
// settle of a row (runRow), and runs nothing else the outbox holds.
func runStepRecords(t *testing.T, runner *outbox, clock *heldClock) {
	t.Helper()
	clock.advance(2 * fault.BackoffMost)
	ctx := context.Background()
	rows, err := runner.listDue(ctx, "LEGION-208", []record.OutboxKind{record.OutboxKindStepRecord}, runner.now().UTC())
	if err != nil {
		t.Fatalf("list the due step records: %v", err)
	}
	for _, row := range rows {
		_ = runner.runRow(ctx, row)
	}
}

// A refused or timed-out write of a step record's commits to Dispatch holds no step: the step moves
// on, and the write goes back into the outbox. LEGION-208 stands in retro with its pull request
// open at owedAskHead, and the record of the retro's start names that commit, as every start of a
// run names the head of its task's pull request. Dispatch takes the record's own write and refuses
// its commits (503), or does not answer them in time (the client's bound, a TransientError): the
// row goes back into the outbox for its retry. The implementer's completion of the retro is taken
// while it waits, and the issue moves into merging, whose start queues its own record with its
// commit. Run again, the records' commits are refused again, every row stays queued, and the issue
// stays in merging. Its red is the move made to wait on the write: the completion is then refused,
// or the issue stays in retro.
func TestARefusedCommitsWriteHoldsNoStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer error
	}{
		{"Dispatch refuses the commits", &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "come back later"}},
		{"Dispatch does not answer the commits in time", &dispatch.TransientError{Err: fmt.Errorf("PUT …/commit-set: %w", context.DeadlineExceeded)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			runner, _, pool, _ := mergeForwardRunnerAt(t, &holderPublisher{}, phase.Retro, workflow.PhaseStatus(phase.Retro), record.PullRequestOpen, nil)
			client := &commitsDispatch{stepRecordDispatch: &stepRecordDispatch{outboxDispatch: &outboxDispatch{}}, refuse: tc.answer}
			runner.dispatch = client
			clock := microClock()
			runner.now = clock.Now
			engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
			implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			retro := record.TaskPlace{Kind: record.PlaceRetro}.StepPlace("default")
			started := time.Now().UTC().Truncate(time.Microsecond)
			var startRecord record.StepRecord
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer}); err != nil {
					return err
				}
				// The seed in retro opened the retro's run with no commit; this start of the place
				// ends it first, as a start settles the open run of its own place (workflow's
				// settleStart), and names owedAskHead.
				open, found, err := runner.records.LatestRun(ctx, tx, "LEGION-208", retro)
				if err != nil {
					return err
				}
				if found && open.Mark == record.RunOpen {
					if _, _, err := runner.records.EndRun(ctx, tx, open.Ref, ""); err != nil {
						return err
					}
				}
				run, err := runner.records.StartRun(ctx, tx, storedTaskID(t, tx, runner.records, "LEGION-208", 1, "default"), retro.TaskPlace(),
					record.RunStart{Claim: implementer, StartedAt: started, Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID("LEGION-208", 1, ref.Place(), ref.Starts()), Task: "default", Kind: retro.Kind, Role: string(claim.RoleImplementer),
							Agent: string(implementer), Generation: 1, StartedAt: &started, StartCommit: new(owedAskHead)}
					}})
				startRecord = run.Kept
				return err
			}); err != nil {
				t.Fatalf("start the retro's run: %v", err)
			}
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", startRecord, started))

			runStepRecords(t, runner, clock)
			if waiting := waitingStepRecords(t, pool); len(waiting) != 1 || waiting[0].id != startRecord.ID || waiting[0].attempts != 1 {
				t.Fatalf("the step records after the refused commits = %+v, want the retro's start back in the outbox after one attempt", waiting)
			}

			result, err := intake.ApplyFact(ctx, pool, "api", "retro-LEGION-208", intake.HandoffComplete{Generation: 1,
				Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Summary: "retro done", Commit: owedAskHead}, engine)
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply the retro's completion while its start's commits wait = %+v, %v; want it taken", result.Refusal, err)
			}
			if issue := readIssue(t, pool, "LEGION-208"); issue == nil || issue.Phase != phase.Merging {
				t.Fatalf("LEGION-208 after the retro's completion = %+v, want it in merging", issue)
			}
			waiting := waitingStepRecords(t, pool)
			if len(waiting) < 3 || waiting[0].id != startRecord.ID || slices.ContainsFunc(waiting, func(w commitsWaitingRow) bool { return !w.commits }) {
				t.Fatalf("the step records after the move = %+v, want the retro's start still queued, then the retro's end and the merge's start, each naming its commit", waiting)
			}

			runStepRecords(t, runner, clock)
			if again := waitingStepRecords(t, pool); len(again) != len(waiting) || again[0].attempts != 2 {
				t.Fatalf("the step records after their commits were refused again = %+v, want every one back in the outbox, the retro's start after two attempts: %+v", again, waiting)
			}
			if issue := readIssue(t, pool, "LEGION-208"); issue == nil || issue.Phase != phase.Merging {
				t.Fatalf("LEGION-208 after its records' commits were refused again = %+v, want it in merging", issue)
			}
		})
	}
}
