package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing, its own pull request open. Its reviewer completed with
// no verdict beside a person's request for changes on GitHub at headOne, and A's passed head is on
// the base: every input C attests is on main, so the report alone decides C's step. The fail
// evidence of A under the request is what this release records of it: a fail whose receipt answers
// it with a return of nothing, under A's gap as it then stood (record.Receipt, record.PlanTask.PassGap:
// pass less the shadow this release raises with every pass it writes).
//
// Then A's count of returns rises, and A passes again at its merged head, so it stands passed at the
// head C's join holds, and a maintainer's comment settles C's round. Three ways A's count rises:
//
//   - Another attester of this release returns A (recordPass, which every return of
//     workflow's returnAttested counts): the pass and the shadow rise together, the gap stands, and
//     so does C's receipt. Nothing is known against it: C's place and attempt stand.
//   - A daemon of the release before 20261222010428, after a binary-only rollback, returns A for
//     C's same fail through C's same evidence row, which it never rewrites, and counts the return in
//     the pass alone (8ce98428 packages/daemon/internal/record/plan.go:1933, which its recordPass
//     calls at 8ce98428 packages/daemon/internal/workflow/review.go:2229). A's gap moves, so the
//     receipt answers a gap no longer A's: the row keeps no record of what became of this fail, it
//     reads by the rule of that release, where the fail evidence of the attempt alone joins the task
//     again, and C joins again for a fresh read of A (core/workflow's returnedFailure).
//   - A is stopped and restarted at its first step (startAtFirstStep, plan_stop.go:474-485, which
//     counts the restart): the pass and the shadow rise together, and C's receipt stands.
//
// The control makes no change in between: C's place and attempt stand, as for any fail evidence
// GitHub's request wrote beside a report that returned nothing
// (TestAReviewThatNamesAFailedInputOfWorkOnMainIsAFail).
//
// The fault it catches is a receipt read against the count of returns alone, which any return of
// this release moves, so the GitHub-only failure joins C again; and a receipt trusted over a return
// the release before made alone, which skips the rejoin that failure needs.
func TestAReturnUnderTheReleaseBeforeLeavesNoRecordOfTheFail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		raise  func(t *testing.T, f *attestationFixture)
		rejoin bool
	}{
		{name: "another attester of this release returned a", raise: returnedByThisRelease},
		{name: "the release before returned a through the same row", raise: returnedByTheReleaseBefore, rejoin: true},
		{name: "a stopped and restarted at its first step", raise: restartedAtItsFirstStep},
		{name: "control: no change in between"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, pr := attesterReported(t, attesterReport{failed: []string{"a"}, onMain: []string{"a"},
				decision: &record.ReviewDecision{State: "changes_requested", Head: headOne, Body: "a is wrong", Person: true}}, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if tc.raise != nil {
				tc.raise(t, f)
				passedAgainAtItsHead(t, f, "a")
				if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskPassed || a.PassedHead != before["a"].PassedHead ||
					a.Counts.Pass != before["a"].Counts.Pass+1 {
					t.Fatalf("A = state %s, passed head %q (was %q), pass %d (was %d); "+
						"want it passed again at the same head with one return counted: the case's premise",
						a.State, a.PassedHead, before["a"].PassedHead, a.Counts.Pass, before["a"].Counts.Pass)
				}
			}
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if !tc.rejoin {
				if c.Place != before["c"].Place || c.JoinAttempt != before["c"].JoinAttempt {
					t.Fatalf("C after the comment = place %+v (was %+v), wait %q, attempt %d (was %d); want both to stand: "+
						"the receipt answers A's gap, and it says this fail sent nothing back",
						c.Place, before["c"].Place, c.StepWait, c.JoinAttempt, before["c"].JoinAttempt)
				}
				return
			}
			if c.JoinAttempt != before["c"].JoinAttempt+1 {
				t.Fatalf("after the release before's return, C after the comment = place %+v (was %+v), wait %q, attempt %d (was %d); "+
					"want a fresh join: the receipt answers a gap that is no longer A's, so the row keeps no record of this fail",
					c.Place, before["c"].Place, c.StepWait, c.JoinAttempt, before["c"].JoinAttempt)
			}
		})
	}
}

// returnedByThisRelease counts a return of input as this release's returns count it
// (workflow's recordPass, which returnAttested calls for each input it sends back), into the phase
// it stands in, which counts the pass alone.
func returnedByThisRelease(t *testing.T, f *attestationFixture) {
	t.Helper()
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.recordPass(ctx, tx, s, phase.Implementing, phase.Implementing, nil, false)
	})
}

// returnedByTheReleaseBefore does to input a what a daemon of the release before 20261222010428
// does where its rejection returns it: its return counts the pass with that release's own statement
// (8ce98428 packages/daemon/internal/record/plan.go:1933), which names no shadow, and the evidence of
// the fail it returns stands as it was written, with no receipt of that return over it.
func returnedByTheReleaseBefore(t *testing.T, f *attestationFixture) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		counts, err := record.NewStore().ReturnCounts(t.Context(), tx, f.issue.Key, 1, "a")
		if err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `update plan_tasks set pass = $4, backward_moves = $5
			where issue = $1 and generation = $2 and task = $3`, f.issue.Key, int64(1), "a", counts.Pass+1, []byte(`{}`))
		return err
	})
}

// restartedAtItsFirstStep stops input a and starts it again at its first step, as the engine
// restarts a stopped task (startAtFirstStep, which counts the restart at plan_stop.go:474-485).
func restartedAtItsFirstStep(t *testing.T, f *attestationFixture) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.StopTask(t.Context(), tx, storedTaskID(t, tx, records, f.issue.Key, 1, "a"), "stopped for the case")
	})
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.startAtFirstStep(ctx, tx, s, "restarted for the case")
	})
}

// passedAgainAtItsHead has input a's implementer complete again at a's head, its merged one: a goes
// back to its implementation step, running, and stands passed there again at the same head.
func passedAgainAtItsHead(t *testing.T, f *attestationFixture, input string) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		id := storedTaskID(t, tx, records, f.issue.Key, 1, input)
		if err := records.MoveTask(t.Context(), tx, id, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		return records.MoveTask(t.Context(), tx, id, stepPlace(1), record.TaskPassed)
	})
}
