package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.State != "changes_requested" || d.ReviewID != rejection.ID {
				t.Fatalf("decision while the inputs are away = %+v; want request %d", d, rejection.ID)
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

// gateWait is M (implementer, then reviewer; merges; needs A, done) with a maintainer's approval of
// M's head (review 3) applied: the fixture, its apply, M's pull request and the approval.
func gateWait(t *testing.T) (*attestationFixture, func(string, intake.Fact) intake.Result, record.PullRequest, intake.PullRequestReview) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-m", "rev-m"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m")
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	pr := f.pulls["m"]
	approval := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 3, SubmittedAt: stepClock.Add(3 * time.Minute),
		State: "approved", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "Looks good."}
	mustTake(t, "the approval", apply("review-3", approval))
	return f, apply, pr, approval
}

// reportAtTheGate delivers M's reviewer's report at M's head, after which M waits for attestation
// at its merge's gate until the read of its head answers.
func reportAtTheGate(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, pr record.PullRequest) {
	t.Helper()
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-m", "m", "")
	report.Commit, report.HandoffRecord = pr.HeadSHA, "m-review"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleReviewer).Entry.Entry
	apply("m-review", report)
}

// answerTheGate answers the queued read of M's head, where M still waits for attestation.
func answerTheGate(t *testing.T, f *attestationFixture, pr record.PullRequest) record.PlanTask {
	t.Helper()
	if read, queued := f.queuedRead("m"); queued && tasksOf(t, f.pool, f.engine, f.issue.Key)["m"].StepWait == record.StepWaitAttestation {
		f.answerRead(read, pr.HeadSHA, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:m": pr.HeadSHA})
	}
	return tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
}

// GitHub dismisses the approval M waits at its merge's gate on, before or after M's reviewer
// reports. An approval leaves the row at once, also during the wait, so M does not go on to its
// merge on it: it stays at its reviewer's step with no decision. With no dismissal M goes on.
func TestAGateWaitDismissalClearsTheApprovalAtOnce(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"held", "dismissed before the report", "dismissed at the gate"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f, apply, pr, approval := gateWait(t)
			dismissal := approval
			dismissal.State = "dismissed"
			if variant == "dismissed before the report" {
				apply("dismiss-3", dismissal)
			}
			reportAtTheGate(t, f, apply, pr)
			if variant == "dismissed at the gate" {
				if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.StepWait != record.StepWaitAttestation || m.Place != stepPlace(2) {
					t.Fatalf("setup: M after the report = %+v; want it waiting for attestation at its reviewer's step", m)
				}
				apply("dismiss-3", dismissal)
			}
			m := answerTheGate(t, f, pr)
			decision := joinWaitDecision(reviewerRowOf(t, f.pool, f.issue.Key, "m"))
			t.Logf("end: M state %s, place %+v, wait %q; row decision %s", m.State, m.Place, m.StepWait, decision)
			if variant == "held" {
				if m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
					t.Errorf("M with no dismissal stands at %+v; want it at its merge", m.Place)
				}
				return
			}
			if decision != "none" || m.Place != stepPlace(2) {
				t.Errorf("M stands at %+v with row decision %s; want it at its reviewer's step with no decision", m.Place, decision)
			}
		})
	}
}

// While M waits at its merge's gate on review 3, a second maintainer's request for changes
// (review 5) is dismissed, and its submission is delivered after the dismissal. A submission GitHub
// already dismissed decides nothing, so M goes on to its merge on review 3 with no pass counted.
func TestADismissedSubmissionDeliveredLateDecidesNothingAtTheGate(t *testing.T) {
	t.Parallel()
	f, apply, pr, approval := gateWait(t)
	reportAtTheGate(t, f, apply, pr)
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.StepWait != record.StepWaitAttestation || m.Place != stepPlace(2) {
		t.Fatalf("setup: M after the report = %+v; want it waiting for attestation at its reviewer's step", m)
	}
	rejection := approval
	rejection.ID, rejection.SubmittedAt, rejection.State, rejection.Body = 5, stepClock.Add(5*time.Minute), "changes_requested", "No."
	dismissal := rejection
	dismissal.State = "dismissed"
	apply("dismiss-5", dismissal)
	apply("review-5", rejection)
	m := answerTheGate(t, f, pr)
	d := reviewerRowOf(t, f.pool, f.issue.Key, "m").Decision
	if d != nil && d.ReviewID == rejection.ID {
		t.Errorf("the dismissed review 5 decides the round: row %+v", d)
	}
	if m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) || m.Counts.Pass != 0 {
		t.Errorf("M = place %+v, pass %d; want it at its merge on review 3, no pass counted", m.Place, m.Counts.Pass)
	}
}
