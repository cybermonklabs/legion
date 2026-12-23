package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A held approval after a request for changes during the rejoin's join. C, joined again at its
// reviewer (rejoinedAtItsReviewer, A passing again at its same head), waits for that join. A
// maintainer requests changes again before the join ends, which returns A and puts C in its
// attestation wait over its join wait; then a maintainer approves C's head while C waits
// (approveAttestation holds a person's approval while any wait stands, so the decision stays on C's
// reviewer's row); then A's implementer passes A again at head-a. C's reviewer's row then holds only
// the completion the rejoin kept, no report on this join, so the settle joins C again, whatever the
// person decided, the held approval staying on the row; Z, which needs C, waits. C's join ends, its
// reviewer reports on the new join at head-c, and the held approval decides the round on that
// report: C passes at head-c. A settle that does not rejoin on such a row leaves C waiting for its
// attestation with nothing to start its reviewer.
func TestJoinWaitMoveAHeldApprovalAfterTheRejoinedReviewersRequestForChanges(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-c")
	f, apply, key := r.f, r.apply, r.f.issue.Key
	mustTake(t, "the second request for changes", apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
	held := apply("review-3", r.review(3, "head-c", "approved", "Looks good."))
	mid := tasksOf(t, f.pool, f.engine, key)
	if mid["a"].State != record.TaskRunning || mid["c"].StepWait != record.StepWaitAttestation {
		row := reviewerRowOf(t, f.pool, key, "c")
		t.Fatalf("setup: after the second request for changes and the approval (result %+v, refusal %+v), A = state %s, C = wait %q, C's reviewer's row decision %s; want A back at its implementation and C waiting for its attestation",
			held, held.Refusal, mid["a"].State, mid["c"].StepWait, joinWaitDecision(row))
	}
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	third.Commit, third.HandoffRecord = "head-a", "a-third"
	third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
	later := tasksOf(t, f.pool, f.engine, key)
	attempts := joinRowAttempts(t, f.pool, key, "c")
	last := 0
	if len(attempts) > 0 {
		last = attempts[len(attempts)-1]
	}
	if c := later["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin ||
		c.JoinAttempt != mid["c"].JoinAttempt+1 || !joinRowActs(c, last) {
		row := reviewerRowOf(t, f.pool, key, "c")
		t.Fatalf("C after A passed again = state %s, place %+v, wait %q, attempt %d (its rows' attempts %v, the last acting: %t), its reviewer's row commit %q, record %q, decision %s; want it joined again at its reviewer at attempt %d, its row acting: C's row holds no report on this join",
			c.State, c.Place, c.StepWait, c.JoinAttempt, attempts, joinRowActs(c, last), row.HandoffCommit, row.HandoffRecord,
			joinWaitDecision(row), mid["c"].JoinAttempt+1)
	}
	if z := later["z"]; z.State != record.TaskWaiting {
		t.Errorf("Z, which needs C, after A passed again = state %s; want it waiting", z.State)
	}
	// C's join ends, its reviewer starts on the new join and reports at head-c: the held approval decides the
	// round on that report.
	joinEnds(t, f.pool, f.engine, key, "c")
	joined := tasksOf(t, f.pool, f.engine, key)
	if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
		t.Fatalf("C after its join = state %s, place %+v, wait %q; want it running at its reviewer with no wait", c.State, c.Place, c.StepWait)
	}
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
	done.Commit, done.HandoffRecord = "head-c", "c-review-new-join"
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
	reported := r.apply("c-review-new-join", done)
	final := tasksOf(t, f.pool, f.engine, key)
	if c := final["c"]; c.State != record.TaskPassed || c.PassedHead != "head-c" {
		row := reviewerRowOf(t, f.pool, key, "c")
		t.Errorf("C after its reviewer's report on the new join (result %+v, refusal %+v) = state %s, passed head %q, its reviewer's row decision %s; want it passed at head-c on the held approval",
			reported, reported.Refusal, c.State, c.PassedHead, joinWaitDecision(row))
	}
}
