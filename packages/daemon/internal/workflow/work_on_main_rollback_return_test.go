package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing, its own pull request open. Its reviewer completed with
// no verdict beside a person's request for changes on GitHub at headOne, and A's passed head is on
// the base: every input C attests is on main, so the report alone decides C's step. The fail
// evidence of A under the request is what this release records of it: a fail whose receipt answers
// it with a return of nothing, under A's count of returns as it then stood (record.Receipt).
//
// Then a binary-only rollback. A daemon of the release before 20261221115904 returns A for that
// same fail through that same evidence row, which it never rewrites, and counts the return (8ce98428
// packages/daemon/internal/workflow/attestation.go:325, which raises the count at 8ce98428
// packages/daemon/internal/workflow/review.go:2229); A's implementer completes again at A's merged
// head, so A stands passed at the head C's join holds. The new binary is back, and a maintainer's
// comment settles C's round.
//
// The receipt answers a count that is no longer A's, so the row keeps no record of what became of
// this fail: it reads by the rule of that release, where the fail evidence of the attempt alone
// joins the task again, and C joins again for a fresh read of A (core/workflow's returnedFailure,
// TestLateMergedFailureStillRejoins). The control makes no return in between: the count the
// receipt answers is A's, the receipt stands, and C's place and attempt stand with it, as for any
// fail evidence GitHub's request wrote beside a report that returned nothing
// (TestAReviewThatNamesAFailedInputOfWorkOnMainIsAFail).
//
// The fault it catches is a receipt trusted over a return the rollback's own binary made, which
// skips the rejoin that failure needs.
func TestAReturnUnderTheReleaseBeforeLeavesNoRecordOfTheFail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		returned bool
	}{
		{name: "the release before returned a through the same row", returned: true},
		{name: "control: no return in between"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, pr := attesterReported(t, attesterReport{failed: []string{"a"}, onMain: []string{"a"},
				decision: &record.ReviewDecision{State: "changes_requested", Head: headOne, Body: "a is wrong", Person: true}}, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if tc.returned {
				returnedByTheReleaseBefore(t, f, "a")
				if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskPassed || a.PassedHead != before["a"].PassedHead ||
					a.Counts.Pass != before["a"].Counts.Pass+1 {
					t.Fatalf("after the release before's return A = state %s, passed head %q (was %q), pass %d (was %d); "+
						"want it passed again at the same head with one return counted: the case's premise",
						a.State, a.PassedHead, before["a"].PassedHead, a.Counts.Pass, before["a"].Counts.Pass)
				}
			}
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if !tc.returned {
				if c.Place != before["c"].Place || c.JoinAttempt != before["c"].JoinAttempt {
					t.Fatalf("with no return in between, C after the comment = place %+v (was %+v), attempt %d (was %d); want both to stand: "+
						"the receipt answers the count that is A's, and it says this fail sent nothing back",
						c.Place, before["c"].Place, c.JoinAttempt, before["c"].JoinAttempt)
				}
				return
			}
			if c.JoinAttempt != before["c"].JoinAttempt+1 {
				t.Fatalf("after the release before's return, C after the comment = place %+v (was %+v), wait %q, attempt %d (was %d); "+
					"want a fresh join: the receipt answers a count that is no longer A's, so the row keeps no record of this fail",
					c.Place, before["c"].Place, c.StepWait, c.JoinAttempt, before["c"].JoinAttempt)
			}
		})
	}
}

// returnedByTheReleaseBefore does to input what a daemon of the release before 20261221115904 does
// where its rejection returns it, and what follows: the input goes back to its implementation step
// and its count of returns rises (8ce98428 packages/daemon/internal/workflow/attestation.go:325,
// which counts the return at 8ce98428 packages/daemon/internal/workflow/review.go:2229), and its
// implementer completes again at the same head, its merged one, so it stands passed there again.
// The evidence of the fail it returns stands as it was written, with no receipt of that return over
// it.
func returnedByTheReleaseBefore(t *testing.T, f *attestationFixture, input string) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		id := storedTaskID(t, tx, records, f.issue.Key, 1, input)
		if err := records.MoveTask(t.Context(), tx, id, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		counts, err := records.ReturnCounts(t.Context(), tx, f.issue.Key, 1, input)
		if err != nil {
			return err
		}
		counts.Pass++
		if err := records.PutReturnCounts(t.Context(), tx, f.issue.Key, 1, input, counts); err != nil {
			return err
		}
		return records.MoveTask(t.Context(), tx, id, stepPlace(1), record.TaskPassed)
	})
}
