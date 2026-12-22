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
	if c := later["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin ||
		c.JoinAttempt != mid["c"].JoinAttempt+1 || !joinRowActs(c, last) {
		t.Fatalf("C after A passed again = state %s, place %+v, wait %q, attempt %d (its row acting: %t); want it joined again at its reviewer at attempt %d, its row acting: C's row holds no report on this join",
			c.State, c.Place, c.StepWait, c.JoinAttempt, joinRowActs(c, last), mid["c"].JoinAttempt+1)
	}
	if z := later["z"]; z.State != record.TaskWaiting {
		t.Errorf("Z, which needs C, after A passed again = state %s; want it waiting", z.State)
	}
	// C's join ends, its reviewer starts on the new join and reports at head-c: the held approval decides the
	// round on that report.
	joinEnds(t, f.pool, f.engine, key, "c")
	joined := tasksOf(t, f.pool, f.engine, key)
	row = reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after C's join: C = state %s, place %+v, wait %q, joined head %q; C's reviewer starts %d; C's reviewer's row: commit %q, record %q, completed %t, decision %s; Z = state %s",
		joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead, len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")),
		row.HandoffCommit, row.HandoffRecord, row.Completed(), joinWaitDecision(row), joined["z"].State)
	if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
		t.Fatalf("C after its join = state %s, place %+v, wait %q; want it running at its reviewer with no wait", c.State, c.Place, c.StepWait)
	}
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
	done.Commit, done.HandoffRecord = "head-c", "c-review-new-join"
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
	reported := r.apply("c-review-new-join", done)
	final := tasksOf(t, f.pool, f.engine, key)
	row = reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after C's reviewer reported on the new join: result %+v (refusal %+v); C = state %s, place %+v, wait %q, passed head %q; C's reviewer's row: commit %q, record %q, decision %s; Z = state %s, starts %d",
		reported, reported.Refusal, final["c"].State, final["c"].Place, final["c"].StepWait, final["c"].PassedHead,
		row.HandoffCommit, row.HandoffRecord, joinWaitDecision(row), final["z"].State, len(taskStarts(t, f.pool, key, "z")))
	if c := final["c"]; c.State != record.TaskPassed || c.PassedHead != "head-c" {
		t.Errorf("C after its reviewer's report on the new join = state %s, passed head %q; want it passed at head-c on the held approval",
			c.State, c.PassedHead)
	}
}

func TestADismissalLeavesTheReviewDecisionWhileReturningInputs(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		name := "dismiss the request that returned the inputs"
		if late {
			name = "replay a dismissed review while the inputs are away"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			rejection := r.review(2, "head-c", "changes_requested", "Again.")
			mustTake(t, "the request that returns the inputs", r.apply("reject", rejection))
			if got := tasksOf(t, f.pool, f.engine, key)["c"].StepWait; got != record.StepWaitAttestation {
				t.Fatalf("step wait = %q; want attestation", got)
			}
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.ReviewID != rejection.ID {
				t.Fatalf("saved decision = %+v; want request %d", d, rejection.ID)
			}
			dismissed := rejection
			if late {
				dismissed = r.review(3, "head-c", "approved", "Looks good.")
			}
			cue := dismissed
			cue.State = "dismissed"
			r.apply("dismiss", cue)
			if late {
				r.apply("late-submission", dismissed)
			}
			// A dismissal waits with the step: a dismissed submission still decides during the wait,
			// and the end of the step's next join clears it (dropDismissedDecisions).
			want, state := rejection.ID, "changes_requested"
			if late {
				want, state = dismissed.ID, "approved"
			}
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.State != state || d.ReviewID != want {
				t.Fatalf("decision while the inputs are away = %+v; want %s %d", d, state, want)
			}
		})
	}
}

// GitHub dismisses the held approval of
// TestJoinWaitMoveAHeldApprovalAfterTheRejoinedReviewersRequestForChanges (review 3) while C waits
// for its attestation, its submission delivered before or after the dismissal. The end of C's next
// join clears the approval, so in either order C's reviewer reports on that join with no decision,
// C does not pass, and both orders end the same. With no dismissal C passes at head-c.
func TestJoinWaitMoveADismissedHeldApprovalPassesNothing(t *testing.T) {
	t.Parallel()
	type end struct {
		state    record.TaskState
		passed   string
		decision string
	}
	ends := map[string]end{}
	for _, variant := range []string{"held", "held then dismissed", "dismissed then held"} {
		t.Run(variant, func(t *testing.T) {
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, apply, key := r.f, r.apply, r.f.issue.Key
			mustTake(t, "the second request for changes", apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
			approval := r.review(3, "head-c", "approved", "Looks good.")
			dismissal := approval
			dismissal.State = "dismissed"
			switch variant {
			case "held":
				apply("review-3", approval)
			case "held then dismissed":
				apply("review-3", approval)
				apply("dismiss-3", dismissal)
			case "dismissed then held":
				apply("dismiss-3", dismissal)
				apply("review-3", approval)
			}
			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
			third.Commit, third.HandoffRecord = "head-a", "a-third"
			third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
			joinEnds(t, f.pool, f.engine, key, "c")
			joined := joinWaitDecision(reviewerRowOf(t, f.pool, key, "c"))
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			done.Commit, done.HandoffRecord = "head-c", "c-review-new-join"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
			reported := apply("c-review-new-join", done)
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			e := end{c.State, c.PassedHead, joinWaitDecision(reviewerRowOf(t, f.pool, key, "c"))}
			ends[variant] = e
			t.Logf("C's reviewer's row after C's join: decision %s; after its report (refusal %+v): C %+v", joined, reported.Refusal, e)
			if variant == "held" {
				if e.state != record.TaskPassed || e.passed != "head-c" {
					t.Errorf("C with no dismissal = %+v; want it passed at head-c on the held approval", e)
				}
				return
			}
			if joined != "none" {
				t.Errorf("C's reviewer's row after C's join holds %s; want the dismissed approval cleared", joined)
			}
			if e.state == record.TaskPassed {
				t.Errorf("C passed at %q on a dismissed approval", e.passed)
			}
		})
	}
	if a, b := ends["held then dismissed"], ends["dismissed then held"]; a != b {
		t.Errorf("the end depends on the delivery order: held then dismissed = %+v; dismissed then held = %+v", a, b)
	}
}
