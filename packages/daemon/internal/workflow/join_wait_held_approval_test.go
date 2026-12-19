package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The held approval after trigger (2a). C, joined again at its reviewer (rejoinedAtItsReviewer, A
// passing again at its same head), waits for that join. A maintainer requests changes again before
// the join ends, which returns A and puts C in its attestation wait over its join wait; then a
// maintainer approves C's head while C waits (approveAttestation holds a person's approval while any
// wait stands, so the decision stays on C's reviewer's row); then A's implementer passes A again at
// head-a. The approval must not pass C on the report C's reviewer gave before the rejoin: Z, which
// needs C, waits. What follows is logged, not asserted (LEGION to rule): whether anything rejoins C
// or starts its reviewer, or C waits for its attestation with nothing to start it.
func TestJoinWaitMoveAHeldApprovalAfterTheRejoinedReviewersRequestForChanges(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-c")
	f, apply, key := r.f, r.apply, r.f.issue.Key
	mustTake(t, "the second request for changes", apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
	held := apply("review-3", r.review(3, "head-c", "approved", "Looks good."))
	mid := tasksOf(t, f.pool, f.engine, key)
	row := reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after the held approval: result %+v (refusal %+v); A = state %s, pass %d; C = state %s, place %+v, wait %q, join attempt %d; C's reviewer's row: commit %q, record %q, completed %t, completed at %v, verdict %q, decision %s",
		held, held.Refusal, mid["a"].State, mid["a"].Counts.Pass, mid["c"].State, mid["c"].Place, mid["c"].StepWait, mid["c"].JoinAttempt,
		row.HandoffCommit, row.HandoffRecord, row.Completed(), row.CompletedAt, row.Verdict, joinWaitDecision(row))
	if mid["a"].State != record.TaskRunning || mid["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("setup: after the second request for changes and the approval, A = state %s, C = wait %q; want A back at its implementation and C waiting for its attestation",
			mid["a"].State, mid["c"].StepWait)
	}
	reviewers := len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c"))
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	third.Commit, third.HandoffRecord = "head-a", "a-third"
	third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
	later := tasksOf(t, f.pool, f.engine, key)
	row = reviewerRowOf(t, f.pool, key, "c")
	attempts := joinRowAttempts(t, f.pool, key, "c")
	last := 0
	if len(attempts) > 0 {
		last = attempts[len(attempts)-1]
	}
	t.Logf("after A passed again: issue in %s; A = state %s, pass %d, passed head %q; C = state %s, place %+v, wait %q, join attempt %d, pass %d, joined head %q, joined inputs %v, passed head %q; C's task_branch rows' attempts %v (the last acts: %t); C's reviewer starts %d (were %d); C's reviewer's row: commit %q, record %q, completed %t, completed at %v, verdict %q, decision %s; Z = state %s, starts %d",
		issueAt(t, f.pool, key), later["a"].State, later["a"].Counts.Pass, later["a"].PassedHead, later["c"].State, later["c"].Place,
		later["c"].StepWait, later["c"].JoinAttempt, later["c"].Counts.Pass, later["c"].JoinedHead, later["c"].JoinedInputs, later["c"].PassedHead,
		attempts, joinRowActs(later["c"], last), len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")), reviewers,
		row.HandoffCommit, row.HandoffRecord, row.Completed(), row.CompletedAt, row.Verdict, joinWaitDecision(row), later["z"].State,
		len(taskStarts(t, f.pool, key, "z")))
	if c := later["c"]; c.State == record.TaskPassed || c.State == record.TaskDone {
		t.Errorf("C after A passed again = state %s, passed head %q; want it not passed: the person's approval waits for a report of C's reviewer on the new join",
			c.State, c.PassedHead)
	}
	if z := later["z"]; z.State != record.TaskWaiting {
		t.Errorf("Z, which needs C, after A passed again = state %s; want it waiting", z.State)
	}
}
