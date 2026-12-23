package admit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const pwOperatorRetry = "the operator retried this phase's worker"

// TestParentWaitsHoldsTheWorkOfAnEntryRaisedAfterARetryOfTheOneBefore: the task of a restart is
// kept on the run of the entry it was given for (record.RunEntry.Given, record.Run.GivenFor) and no
// longer. The implementer's claim fails on entry 3, and the workflow core owes that entry again on
// the operator's retry (intake.RestartPhase). The implementer completes the work, then a failing
// test report raises entry 4 with the work needed to address the failure. When a child opens
// during entry 4, the admission pass holds entry 4's work, not the task from the restart of entry
// 3. When the child finishes, implementation resumes with entry 4's work.
func TestParentWaitsHoldsTheWorkOfAnEntryRaisedAfterARetryOfTheOneBefore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	token := putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateFailed, "")
	markGivenEntry(t, pool, token, 3)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token}, 3, pwTask(spParent, phase.Implementing), fixedNow.Add(-time.Hour))
	pwApplied(t, pool, admission, "api", "retry", intake.RestartPhase{Issue: spParent, Role: claim.RoleImplementer, Claim: token})
	retry := pnWorkerStart(t, pool, spParent, claim.RoleImplementer)
	if retry.Entry != 3 || !retry.ResendEntry || !strings.Contains(retry.Task, "Reason: "+pwOperatorRetry+".") {
		t.Fatalf("the retry's start = %+v; want the retry's own task on entry 3", retry)
	}
	if _, err := pool.Exec(t.Context(), `update claims set state = $2 where token = $1`, token, supervise.StateIdle); err != nil {
		t.Fatal(err)
	}
	pwDeliver(t, pool, spParent, token, retry)

	pwApplied(t, pool, admission, "api", "implemented", intake.HandoffComplete{Generation: 1, Issue: spParent,
		Role: claim.RoleImplementer, Claim: token, Summary: "implemented after the retry", Commit: "head-42",
		HandoffRecord: "implement-2", HandoffVersion: 1})
	if got := issue(t, pool, spParent); got.Phase != phase.Testing {
		t.Fatalf("the parent after the implementer's completion = phase %s, want testing", got.Phase)
	}
	tester := pwRoleToken(t, spParent, claim.RoleTester)
	putWorkerClaim(t, pool, spParent, spParent, claim.RoleTester, 1, supervise.StateIdle, "")
	pwDeliver(t, pool, spParent, tester, pnWorkerStart(t, pool, spParent, claim.RoleTester))
	pwApplied(t, pool, admission, "api", "failed", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester,
		Claim: tester, Summary: "a check failed", Verdict: "fail", Commit: "head-42",
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issue(t, pool, spParent); got.Phase != phase.Implementing {
		t.Fatalf("the parent after the tester's failure = phase %s, want implementing", got.Phase)
	}
	fixed := pnWorkerStart(t, pool, spParent, claim.RoleImplementer)
	if fixed.Entry != 4 || fixed.Task == retry.Task || strings.Contains(fixed.Task, pwOperatorRetry) {
		t.Fatalf("the implementer's start after the tester's failure = %+v; want entry 4 on the work of that failure, not the restart's task %q", fixed, retry.Task)
	}
	// The turn that took the retry ended with the implementer's completion, which retires the
	// claim's pending delivery (store's RetireDelivery), and the lane then delivers entry 4.
	if _, err := pool.Exec(context.Background(), `delete from pending_task_deliveries where claim_token = $1 and delivery_id = 'outbox:delivered'`,
		string(token)); err != nil {
		t.Fatalf("retire the retry's delivery as the end of the turn that took it does: %v", err)
	}
	pwDeliver(t, pool, spParent, token, fixed)
	seedMirrorChild(t, pool, spChild, "todo", spParent)

	spPass(t, pool, admission)

	wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
	if wait.Task != fixed.Task {
		t.Fatalf("the held task = %q, want the work entry 4 was raised with, %q, not the task of the retry of entry 3, %q",
			wait.Task, fixed.Task, retry.Task)
	}

	pnChildMerged(t, pool, spChild, spParent, 51)
	spPass(t, pool, admission)

	if back := issue(t, pool, spParent); back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("the parent after its child is done = phase %s, held start %+v; want implementing, the start it held", back.Phase, back.ChildrenWait)
	}
	work := fixed.Task + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + "."
	if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != work {
		t.Fatalf("starts of %s = %+v, want one implementer start on entry 4's work %q", spParent, starts, work)
	}
}
