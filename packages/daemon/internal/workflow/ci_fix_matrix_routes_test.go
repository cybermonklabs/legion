package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestVFixTestingPassesWhileFixRuns(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toTesting()
	tester := r.take(claim.RoleTester)
	r.states(ciFixHead, passOf(ciFixUnit, "tester"), ciFixPassed(ciFixCheckOther),
		inCI(stateOf(ciFixCheck, "no", "no_result", "ci"), "not_completed"))
	r.noStarts("the CI job was still running")
	r.failCI(ciFixHead, ciFixCheck)
	fix := r.takeFix()

	r.taken(tester, ciFixHead, "pass", "tester-passed-own-checks", &r.serial)
	r.takeReview()
	_, end := runRecords(t, r.pool, 2, 1)
	if end == nil || end.Result == nil || *end.Result != string(ResultPassed) {
		t.Fatalf("the tester's own checks passed, but its step ended as %+v", end)
	}
	if !strings.Contains(r.review.Task, ciFixCheck) || !strings.Contains(r.review.Task, ciFixHead) {
		t.Fatalf("the review started beside the fix without its check and head: %q", r.review.Task)
	}
	r.endFix(fix, ciFixHead, "pass", "fix-done-during-review")
	r.assertReviewOpen()
}

func TestVFixLaterImplementationGetsFailureWithoutAnotherAttempt(t *testing.T) {
	task := ciFixSteps()
	task.steps = []string{"implementer", "reviewer", "implementer", "reviewer"}
	task.agents = []claim.Agent{"implementer", "reviewer", "implementer-2", "reviewer-2"}
	r := newCIFixFixture(t, task)
	r.toTesting()
	r.takeReview()
	r.endReview("approved")
	impl := r.nextAt(claim.RoleImplementer, 3, 1, ciFixHead)
	before := r.failureMessages(r.token(impl), ciFixCheck, ciFixHead)

	r.failCI(ciFixHead, ciFixCheck)

	r.noStarts("the second implementation step already ran")
	if run := taskRoleRun(t, r.pool, r.engine, r.issue.Key, ciFixTask, claim.RoleImplementer); run.Entry.Entry != impl.Entry || run.Claim != r.token(impl) {
		t.Fatalf("the CI failure displaced the second implementer's active run: %+v", run)
	}
	if got := r.failureMessages(r.token(impl), ciFixCheck, ciFixHead) - before; got != 1 {
		t.Fatalf("the current implementer got %d messages naming its failed check and head, want 1", got)
	}
	r.assertReturns(0)
}

func TestVFixReviewReturnWaitsForFix(t *testing.T) {
	for _, row := range []struct {
		name  string
		role  claim.Role
		to    phase.Phase
		place int
	}{
		{"planner", claim.RolePlanner, phase.Planning, 1},
		{"tester", claim.RoleTester, phase.Testing, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			task := ciFixSteps()
			if row.role == claim.RolePlanner {
				task = ciFixWithPlanner()
			}
			r := newCIFixFixture(t, task)
			if row.role == claim.RolePlanner {
				r.taken(r.take(claim.RolePlanner), "", "", "first-plan", nil)
			}
			r.toReview()
			r.failCI(ciFixHead, ciFixCheck)
			fix := r.takeFix()
			r.reviewerReturns(row.to, row.place)
			r.noStarts("the reviewer requested a return while the fix was open")
			r.endFix(fix, ciFixNewHead, "pass", "fix-with-a-new-commit")
			r.nextAt(row.role, row.place, 2, ciFixNewHead)
			r.assertReturns(1)
		})
	}
}

func TestVFixReviewReturnRecordsItsPlaceAfterFixEnds(t *testing.T) {
	r := newCIFixFixture(t, ciFixWithPlanner())
	r.taken(r.take(claim.RolePlanner), "", "", "first-plan", nil)
	r.toReview()
	r.failCI(ciFixHead, ciFixCheck)
	fix := r.takeFix()
	r.endFix(fix, ciFixNewHead, "pass", "fixed-on-new-head")
	r.noStarts("the review was still open after the fix")

	r.reviewerReturns(phase.Planning, 1)
	r.nextAt(claim.RolePlanner, 1, 2, ciFixNewHead)
	r.assertReturns(1)
	_, reviewEnd := runRecords(t, r.pool, 4, 1)
	if reviewEnd == nil || reviewEnd.ReturnedTo == nil || *reviewEnd.ReturnedTo != 1 {
		t.Fatalf("the review's return counted and started planning, but its end record = %+v; want returned to step 1", reviewEnd)
	}
}

func TestVFixPlanningDefersFailureToImplementation(t *testing.T) {
	r := newCIFixFixture(t, ciFixWithPlanner())
	r.taken(r.take(claim.RolePlanner), "", "", "first-plan", nil)
	r.toReview()
	r.reviewerReturns(phase.Planning, 1)
	planner := r.take(claim.RolePlanner)
	r.failCI(ciFixHead, ciFixCheck)
	r.noStarts("the planner was revising the plan")

	r.taken(planner, "", "", "revised-plan", nil)
	impl := r.nextAt(claim.RoleImplementer, 2, 2, ciFixHead)
	if !strings.Contains(impl.Task, ciFixCheck) || !strings.Contains(impl.Task, ciFixHead) {
		t.Fatalf("the ordinary implementation did not get the outstanding CI failure: %q", impl.Task)
	}
	r.assertFixRecord(2, 2, "")
	r.assertReturns(1)
}

func TestVFixFailedAttemptsReturnToImplementation(t *testing.T) {
	const withoutCommit = "The fix could not reproduce the failure."
	const withCommit = "The diagnostic commit did not repair the failure."
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	r.failCI(ciFixHead, ciFixCheck)
	fix := r.takeFix()
	r.assertFixRecord(1, 2, ciFixCheck)
	r.endFix(fix, ciFixHead, "fail", withoutCommit)
	r.assertFailedFixEnd(2, ciFixHead)
	r.assertReviewOpen()
	r.endReview("approved")
	impl := r.nextAt(claim.RoleImplementer, 1, 3, ciFixHead)
	r.assertOrdinaryFailureReturn(impl, 3, withoutCommit, 1)

	r.push(ciFixNewHead)
	r.taken(impl, ciFixNewHead, "pass", "implementation-retry", nil)
	r.states(ciFixNewHead, passOf(ciFixUnit, "tester"), ciFixPassed(ciFixCheck), ciFixPassed(ciFixCheckOther))
	r.taken(r.take(claim.RoleTester), ciFixNewHead, "pass", "test-of-retry", &r.serial)
	r.takeReview()
	r.failCI(ciFixNewHead, ciFixCheck)
	fix = r.takeFix()
	r.assertFixRecord(1, 4, ciFixCheck)
	r.endReview("approved")
	r.noStarts("the review passed while the second fix was open")
	r.endFix(fix, headThree, "fail", withCommit)
	r.assertFailedFixEnd(4, headThree)
	impl = r.nextAt(claim.RoleImplementer, 1, 5, headThree)
	r.assertOrdinaryFailureReturn(impl, 5, withCommit, 2)
}

func TestVFixTellsOwnerWithoutASecondFailureEvent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rerun bool
		pass  bool
	}{
		{name: "the completed fix leaves the original failure standing"},
		{name: "the rerun supplies no state before its bound", rerun: true},
		{name: "a passing rerun silences the bound", rerun: true, pass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIFixFixture(t, ciFixSteps())
			r.toReview()
			r.failCI(ciFixHead, ciFixCheck)
			fix := r.takeFix()
			if tc.rerun {
				r.states(ciFixHead, inCI(stateOf(ciFixCheck, "no", "no_result"), "not_completed"))
			}
			r.endFix(fix, ciFixHead, "pass", "The job failed outside this change, with no code to change.")
			notices := func() []record.Notice { return noticesOfKind(t, r.pool, r.issue.Key, "ci-failed") }
			if tc.rerun {
				if got := notices(); len(got) != 0 {
					t.Fatalf("the owner was told before the rerun's bound: %+v", got)
				}
				bounds := testingRows[record.TestingWaitBound](t, r.pool, record.OutboxKindTestingWaitBound)
				if len(bounds) != 1 || bounds[0].payload.Tested != ciFixHead || bounds[0].payload.Entry != fix.Entry {
					t.Fatalf("the fix's rerun has no bound at %s: %+v", ciFixHead, bounds)
				}
				if tc.pass {
					r.states(ciFixHead, ciFixPassed(ciFixCheck))
				}
				bound := bounds[0]
				fact := intake.TestingWaitBound{Issue: r.issue.Key, Row: bound.id, Wait: bound.payload.TestingWait}
				for range 2 {
					applyFactOf(t, r.pool, r.engine, "outbox", record.TestingWaitBoundEventID(r.issue.Key, bound.id), fact)
				}
			}
			got := notices()
			if tc.pass {
				if len(got) != 0 {
					t.Fatalf("a passing check notified the owner: %+v", got)
				}
			} else if len(got) != 1 || !strings.Contains(got[0].Reason, ciFixCheck) || !strings.Contains(got[0].Reason, ciFixHead) {
				t.Fatalf("owner notices = %+v, want one for %s at %s without a second failed event", got, ciFixCheck, ciFixHead)
			}
			r.assertReviewOpen()
		})
	}
}

func TestVFixIgnoresStaleAndNonCIFailures(t *testing.T) {
	for _, row := range []struct {
		name  string
		head  string
		state intake.DispatchCheckState
	}{
		{"failure_at_old_head", headThree, inCI(stateOf(ciFixCheck, "no", "fail", "ci"), "failure")},
		{"non_ci_failure_at_current_head", ciFixHead, stateOf(ciFixUnit, "no", "fail", "tester")},
		{"unfinished_ci_at_current_head", ciFixHead, inCI(stateOf(ciFixCheck, "no", "no_result", "ci"), "not_completed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCIFixFixture(t, ciFixSteps())
			r.toReview()
			r.states(row.head, row.state)
			r.assertReviewOpen()
			if got := r.failureMessages(r.token(r.review), row.state.Check, row.head); got != 0 {
				t.Fatalf("a failure that must not start a fix produced %d fix messages to the reviewer", got)
			}

			// Same route, task, and reviewer: an actual failure at the current head must work.
			r.failCI(ciFixHead, ciFixCheck)
			r.takeFix()
			r.assertReviewOpen()
		})
	}
}

func TestVFixReviewRemainsPinnedToItsStartHead(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	r.failCI(ciFixHead, ciFixCheck)
	fix := r.takeFix()
	r.push(ciFixNewHead)
	r.assertReviewOpen()
	// The review App still serves the original review entry. A report about the moving PR head
	// is not a report about that review's commit, even when the fix is the one that pushed it.
	r.reviews++
	r.reviewEvent("review-of-wrong-head", r.reviews, "approved", ciFixNewHead)
	r.assertReviewOpen()
	row := taskRoleRow(t, r.pool, r.engine, r.issue.Key, ciFixTask, claim.RoleReviewer)
	if row.ReviewedHead != "" || row.Decision != nil && row.Decision.State != "" {
		t.Fatalf("the review recorded a decision about the fix's new head: %+v", row)
	}
	r.endReview("approved")
	r.noStarts("the pinned review passed while the fix was open")
	r.endFix(fix, ciFixNewHead, "pass", "fixed-on-new-head")
	r.nextReview(ciFixNewHead)
	r.assertReturns(1)
}

func ciFixWithPlanner() planTask {
	task := ciFixSteps()
	task.steps = append([]string{"planner"}, task.steps...)
	task.agents = append([]claim.Agent{"planner"}, task.agents...)
	return task
}

func (r *ciFixFixture) reviewerReturns(to phase.Phase, place int) {
	r.t.Helper()
	applyFactOf(r.t, r.pool, r.engine, "api", "review-requested-an-earlier-step", intake.BackwardMove{
		Issue: r.issue.Key, Generation: r.issue.Generation, Task: ciFixTask, Requester: claim.RoleReviewer,
		By: r.token(r.review), PhaseEntry: r.review.Entry, To: to, ReturnTo: place, Reason: ciFixReviewFindings,
	})
}

func (r *ciFixFixture) assertOrdinaryFailureReturn(start record.SuperviseRequest, attempt int64, report string, returns int) {
	r.t.Helper()
	if !strings.Contains(start.Task, report) {
		r.t.Fatalf("the returned implementation lost the preceding fix's failure report %q: %q", report, start.Task)
	}
	r.assertFixRecord(1, attempt, "")
	r.assertReturns(returns)
}

func (r *ciFixFixture) assertFailedFixEnd(attempt int64, head string) {
	r.t.Helper()
	_, end := runRecords(r.t, r.pool, 1, attempt)
	if end == nil || end.Result == nil || *end.Result != string(ResultFailed) || commitOf(end.EndCommit) != head {
		r.t.Fatalf("fix attempt %d ended as %+v, want failure at %s", attempt, end, head)
	}
}

func (r *ciFixFixture) failureMessages(to claim.Token, check, head string) int {
	r.t.Helper()
	return r.messagesNaming(to, check, head)
}

func (r *ciFixFixture) messagesNaming(to claim.Token, values ...string) int {
	r.t.Helper()
	var count int
	for _, m := range attestationMessages(r.t, r.pool, r.issue.Key) {
		if m.Claim != to {
			continue
		}
		all := true
		for _, value := range values {
			all = all && strings.Contains(m.Body, value)
		}
		if all {
			count++
		}
	}
	return count
}
