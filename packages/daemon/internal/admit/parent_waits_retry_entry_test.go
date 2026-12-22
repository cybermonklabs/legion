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

// A restart's task belongs to its own entry (record.RunEntry.Given). The
// implementer's claim fails on entry 3, and the workflow core owes that entry again on the
// operator's retry (intake.RestartPhase).
// A later start owed to the same worker must keep the later entry's work when a child opens, not
// reacquire the old restart's task.
func TestOpeningAChildKeepsTheOwedEntryAfterAnEarlierRetry(t *testing.T) {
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
	// The retry's turn ended at the implementer's completion. Entry 4 is written but not sent.
	if _, err := pool.Exec(context.Background(), `delete from pending_task_deliveries where claim_token = $1 and delivery_id = 'outbox:delivered'`,
		string(token)); err != nil {
		t.Fatalf("retire the retry's delivery at the end of its turn: %v", err)
	}
	seedMirrorChild(t, pool, spChild, "todo", spParent)

	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("the parent with its child open = phase %s, wait %+v; want its existing implementation start", got.Phase, got.ChildrenWait)
	}
	if starts := taskedStarts(t, pool, spParent); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
		starts[0].Entry != 4 || starts[0].Task != fixed.Task {
		t.Fatalf("starts of %s = %+v, want the one owed start on entry 4's work %q, not the retry's %q", spParent, starts, fixed.Task, retry.Task)
	}
	spNoChildStop(t, pool, spParent)
}

func TestOpeningAChildPreservesTheRetryOnTheCurrentEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		entry    string
		turnDone bool
	}{
		{name: "the retry's turn is working", entry: pwTask(spParent, phase.Implementing)},
		{name: "the retry's turn ended", entry: pwTask(spParent, phase.Implementing), turnDone: true},
		{name: "readmission cleared the original entry task"},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
			pwPullRequest(t, pool, spParent, record.PullRequestOpen)
			role := claim.RoleImplementer
			token := putWorkerClaim(t, pool, spParent, spParent, role, 1, supervise.StateFailed, "")
			markGivenEntry(t, pool, token, 3)
			seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: role, Claim: token}, 3, row.entry, fixedNow.Add(-time.Hour))
			original := entryRun(t, pool, spParent, role)
			pwApplied(t, pool, admission, "api", "retry", intake.RestartPhase{Issue: spParent, Role: role, Claim: token})
			retry := pnWorkerStart(t, pool, spParent, role)
			if retry.Entry != 3 || !retry.ResendEntry || !strings.Contains(retry.Task, "Reason: "+pwOperatorRetry+".") {
				t.Fatalf("the retry = %+v, want a resend of entry 3 with the retry's own reason", retry)
			}
			state := supervise.StateWorking
			if row.turnDone {
				state = supervise.StateIdle
			}
			if _, err := pool.Exec(t.Context(), `update claims set state = $2 where token = $1`, token, state); err != nil {
				t.Fatal(err)
			}
			pwDeliver(t, pool, spParent, token, retry)
			if row.turnDone {
				tag, err := pool.Exec(t.Context(), `delete from pending_task_deliveries where claim_token = $1 and delivery_id = 'outbox:delivered'`, string(token))
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("finish the retry's delivery at turn end: %d rows, %v", tag.RowsAffected(), err)
				}
			}
			before := entryRun(t, pool, spParent, role)
			if before.Ref != original.Ref || before.Entry.Task != row.entry || !strings.Contains(before.Entry.Given, "Reason: "+pwOperatorRetry+".") {
				t.Fatalf("the retried run = %+v, want the original run and task %q with the saved retry reason", before, row.entry)
			}
			if row.entry == "" && !before.Entry.GivenPull.Known {
				t.Fatalf("the retry of the cleared entry did not save its pull request selection: %+v", before.Entry)
			}

			moveChild(t, pool, admission, "child-opened", spChild, spParent, "backlog", 1)

			if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil || !holdsSlot(t, pool, spParent) {
				t.Fatalf("the parent = phase %s, wait %+v, slots %+v; want its existing implementing entry to keep its slot", got.Phase, got.ChildrenWait, slots(t, pool))
			}
			if got := entryRun(t, pool, spParent, role); got.Ref != before.Ref || got.Entry != before.Entry || got.Entry.Entry != 3 {
				t.Fatalf("the run after child opening = %+v, want the same entry and retry %+v", got.Entry, before.Entry)
			}
			if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
				t.Fatalf("worker starts after child opening = %+v, want none", starts)
			}
			spNoChildStop(t, pool, spParent)
		})
	}
}

func TestOpeningAChildLeavesALevelResumeOnItsExistingEntry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	role := claim.RoleImplementer
	token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateReady, "")
	pwApplied(t, pool, admission, "supervisor", "ready", intake.ClaimReady{Issue: spParent, Role: role, Launch: 1})
	resume := pnWorkerStart(t, pool, spParent, role)
	if !resume.ResumeTask || !resume.ResendEntry || resume.Entry != 3 || !strings.Contains(resume.Task, "Resume the existing phase work.") {
		t.Fatalf("the catch-up's start = %+v, want a level resume fenced to entry 3", resume)
	}
	pwDeliver(t, pool, spParent, token, resume)
	if _, err := pool.Exec(t.Context(), `update claims set state = $2 where token = $1`, string(token), string(supervise.StateWorking)); err != nil {
		t.Fatalf("record the implementer's claim working on the resume: %v", err)
	}

	moveChild(t, pool, admission, "child-opened", spChild, spParent, "backlog", 1)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("the parent = phase %s, wait %+v; want its existing implementation", got.Phase, got.ChildrenWait)
	}
	if run := entryRun(t, pool, spParent, role); run.Entry.Entry != 3 || run.Entry.Task != pwTask(spParent, phase.Implementing) {
		t.Fatalf("the implementer's run = %+v, want the original entry 3 and its work, not a replacement", run.Entry)
	}
	var deliveryEntry int64
	var work string
	if err := pool.QueryRow(t.Context(), `select entry, task from pending_task_deliveries where claim_token = $1 and delivery_id = 'outbox:delivered'`,
		string(token)).Scan(&deliveryEntry, &work); err != nil || deliveryEntry != 0 || work != resume.Task {
		t.Fatalf("the resume delivery = entry %d, task %q (%v); want the same entry-zero delivery", deliveryEntry, work, err)
	}
	if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
		t.Fatalf("worker starts after child opening = %+v, want none", starts)
	}
	spNoChildStop(t, pool, spParent)
}
