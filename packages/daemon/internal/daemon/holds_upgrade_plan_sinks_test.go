package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An earlier release held an issue for its plan's unrecorded needs (hold reason plan-sinks), a
// hold this release no longer has: its plan of two tasks, task a at its implementer's step 1 on a
// run at entry 1 under the implementer's failed claim and held for that claim, task b waiting at
// no act, and the issue's copy held from implementing. No writer of this release stores a plan of
// two or more tasks with no needs among them, so the migration stops at such a plan, naming the
// issue, its generation, the plan's version and its tasks, and writes nothing, whatever the copy's
// hold:
//   - two_sinks_under_the_plan_sinks_hold: the copy held for the plan's unrecorded needs.
//   - two_sinks_under_a_failed_claim_hold: the copy held for the failed claim (reason "").
//
// Where b needs a, the plan records its needs, and the migration releases the issue whatever the
// copy's hold: task a to running with the one start of its entry, and the copy to implementing.
//   - needs_recorded_under_the_plan_sinks_hold: the copy's hold for the plan's unrecorded needs is
//     released as any other hold.
//   - needs_recorded_under_a_failed_claim_hold, the control: as before.
//
// Before, the migration took no such plan and kept the copy held for the plan's unrecorded needs,
// with no start beneath it.
func TestAPlanOfTwoTasksWithNoNeedsStopsTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason string
		needs  bool
	}{
		{name: "two_sinks_under_the_plan_sinks_hold", reason: "plan-sinks"},
		{name: "two_sinks_under_a_failed_claim_hold", reason: ""},
		{name: "needs_recorded_under_the_plan_sinks_hold", reason: "plan-sinks", needs: true},
		{name: "needs_recorded_under_a_failed_claim_hold", reason: "", needs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planOfTwoTasksThroughMigration(t, tc.reason, tc.needs)
		})
	}
}

// planOfTwoTasksThroughMigration seeds the plan of tasks a and b, b needing a where needs says so,
// with task a held for its implementer's failed claim on its open run and the issue's copy held
// from implementing for reason. It migrates once and reads the rows before any daemon boots.
func planOfTwoTasksThroughMigration(t *testing.T, reason string, needs bool) {
	t.Helper()
	const key, task, role = "LEGION-415", "a", claim.RoleImplementer
	const generation, place, entry = 1, 1, 1
	const artifact, work, workB = "two-task-plan", "Implement task a.", "Implement task b."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token, owner := mustClaimToken(t, key, role), mustClaimToken(t, key, claim.RoleArchitect)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: artifact, GivenBy: owner, GivenAt: now}
	var needsOfB []string
	if needs {
		needsOfB = []string{task}
	}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: work, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: workB, State: record.TaskWaiting, Needs: needsOfB},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: string(role), Type: "implementation"},
	}
	status := workflow.PhaseStatus(phase.Implementing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two tasks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{task: {Entry: entry, Task: work, Given: work, From: phase.Admitted}},
			map[string]claim.Token{task: token}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='implementing', hold_reason=nullif($3, '')
			where key=$1 and generation=$2`, key, generation, reason); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held plan of two tasks: %v", err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
		State: supervise.StateFailed, Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
	if err := st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the failed implementing claim: %v", err)
	}

	read := func() (issuePhase, from, hold, a, b string, obligations, points int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='b'),
			(select count(*) from core_live_obligations where core='workflow' and issue=i.key),
			(select count(*) from outbox where kind='core_point' and issue=i.key)
			from issues i where i.key=$1`, key, task).
			Scan(&issuePhase, &from, &hold, &a, &b, &obligations, &points); err != nil {
			t.Fatalf("read %s, its tasks, obligations and points: %v", key, err)
		}
		return
	}
	issuePhase, from, hold, a, b, obligations, points := read()
	if issuePhase != "held" || from != "implementing" || hold != reason || a != "held" || b != "waiting" || obligations != 0 || points != 0 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s, task b %s, %d obligations, %d points; want held from implementing for %q, task a held, task b waiting and none",
			issuePhase, from, hold, a, b, obligations, points, reason)
	}
	held := roleEntryRun(t, pool, key, role)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Kind() != record.PlaceStep || held.Ref.Position() != place || held.Entry.Entry != entry ||
		held.Claim != token || held.Entry.Task != work {
		t.Fatalf("the predecessor holds run %+v; want task %s's open step %d at generation %d, entry %d, claim %s",
			held, task, place, generation, entry, token)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if !needs {
		const stop = "plan of two or more tasks records no needs: issue " + key + ", generation 1, version 1, sinks a, b"
		if n, err := st.Migrate(ctx); err == nil || n != 0 || !strings.Contains(err.Error(), stop) {
			t.Fatalf("migrate over the plan of two tasks with no needs = %d, %v; want it stopped: %q", n, err, stop)
		}
		if p, f, h, ga, gb, o, pts := read(); p != issuePhase || f != from || h != hold || ga != a || gb != b || o != 0 || pts != 0 ||
			len(entryStartRows(t, pool, key)) != 0 {
			t.Fatalf("after the stop, issue %s from %s for %q, task a %s, task b %s, %d obligations, %d points; want the predecessor's rows as they were",
				p, f, h, ga, gb, o, pts)
		}
		return
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, b, _, _ = read()
	if issuePhase != "implementing" || from != "" || hold != "" || a != "running" || b != "waiting" {
		t.Fatalf("after the migration, issue %s from %q for %q, task a %s, task b %s; want implementing with no hold, task a running and b waiting",
			issuePhase, from, hold, a, b)
	}
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one for task %s, role %s, entry %d, claim %s",
			key, len(starts), task, role, entry, token)
	}
	start := starts[0].request
	slot, _, err := claim.ResolveSlot("legion", key, start.Role, start.Claim)
	if err != nil {
		t.Fatalf("resolve the claim of the queued start %+v: %v", start, err)
	}
	if start.Tree != key || start.Generation != generation || start.PlanTask != task || start.Role != role ||
		start.Entry != entry || slot != token || start.Phase != phase.Implementing ||
		start.Task != work || !start.ResendEntry || start.ResumeTask {
		t.Fatalf("after the migration, queued start = %+v; want a resend of implementing work for task %s, generation %d, role %s, entry %d, claim %s",
			start, task, generation, role, entry, token)
	}
	wantSubject := fmt.Sprintf("%s/%s/%d/%s/%d", key, task, place, role, entry)
	if start.OwedEffect <= 0 || start.ObligationGeneration != generation || start.Obligation == nil ||
		start.Obligation.Kind != "step" || start.Obligation.Subject != wantSubject || start.Obligation.Episode != start.OwedEffect {
		t.Fatalf("after the migration, queued start has obligation %+v, generation %d, effect %d; want subject %s at generation %d",
			start.Obligation, start.ObligationGeneration, start.OwedEffect, wantSubject, generation)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, wantSubject, start.OwedEffect)
}
