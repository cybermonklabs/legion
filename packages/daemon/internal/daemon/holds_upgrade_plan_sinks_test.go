package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An earlier release held an issue for its plan's unrecorded needs (record.HoldPlanSinks): its plan
// of two tasks that no task needs, task a at its implementer's step 1 on a run at entry 1 under the
// implementer's failed claim, task b waiting at no act, and the issue's copy held from implementing
// for that reason. The table keeps a task's hold reason to the three this migration releases
// (plan_tasks_hold_reason_check), so that hold is the issue's alone. It is no obsolete hold: the
// migration keeps it and the issue's copy, which the workflow core keeps from then on
// (corerun/workflowcore's load), and writes no start, no obligation and no point for the issue.
//
//   - plan_sinks: task a runs beneath the hold on its open run. The migration changes nothing.
//   - task_held_under_plan_sinks: task a is held for the failed claim beneath the hold on its open
//     run, as a release before the hold of a plan's needs left it and the release that took that
//     hold kept it. The migration releases task a to running. The version that records the needs
//     ends the hold and starts nothing, since a's run stays open: its entry stands under the failed
//     claim, this release's ordinary failed claim, and the operator's retry (`legion claims retry`,
//     intake.RestartPhase) resends that entry once.
//   - task_held_with_its_run_ended_under_plan_sinks and task_escalated_under_plan_sinks: task a is
//     held for the failed claim, or for an escalation, beneath the hold with its run ended. The
//     migration releases task a, and the version that ends the hold starts a's step once
//     (workflow's endSinksHold), where it stands with no open run.
//   - failed_claim, the control: the same plan, run and claim with the issue's copy and task a held
//     for the failed claim (reason ""), as that release's hold of a failed claim wrote both: the
//     migration releases task a and queues the one start of its entry.
//
// Before, the migration took no issue held for its plan's unrecorded needs, so task a stayed held
// beneath it; no version releases a task (record.Store.PutPlan writes no task's state), the
// version's starts pass over a held task, and the store refuses every start of one, so task a
// waited for ever. The version records b's need of a and gives b a tester, since the workflow
// refuses a task no step attests whose needs a version changes; a keeps its text and steps.
func TestAPlanSinksHoldIsKeptThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reason   record.HoldReason
		taskHold string
		taskHeld bool
		ended    bool
	}{
		{name: "plan_sinks", reason: record.HoldPlanSinks},
		{name: "task_held_under_plan_sinks", reason: record.HoldPlanSinks, taskHeld: true},
		{name: "task_held_with_its_run_ended_under_plan_sinks", reason: record.HoldPlanSinks, taskHeld: true, ended: true},
		{name: "task_escalated_under_plan_sinks", reason: record.HoldPlanSinks, taskHold: "escalated", taskHeld: true, ended: true},
		{name: "failed_claim", reason: "", taskHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planSinksHoldThroughMigration(t, tc.reason, tc.taskHold, tc.taskHeld, tc.ended)
		})
	}
}

// planSinksHoldThroughMigration seeds the plan of two sinks with the issue's copy held for reason,
// task a held for taskHold where taskHeld says so, and a's run ended where ended says so, migrates
// once and reads the rows before any daemon boots. Where the issue keeps its hold and task a was
// held, it then registers the version that records the plan's needs and reads the starts it makes,
// and the operator's retry where a's run stays open.
func planSinksHoldThroughMigration(t *testing.T, reason record.HoldReason, taskHold string, taskHeld, ended bool) {
	t.Helper()
	const key, task, role = "LEGION-415", "a", claim.RoleImplementer
	const generation, place, entry = 1, 1, 1
	const artifact, work, workB = "two-sinks-plan", "Implement task a.", "Implement task b."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token, owner := mustClaimToken(t, key, role), mustClaimToken(t, key, claim.RoleArchitect)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: artifact, GivenBy: owner, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: work, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: workB, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: string(role), Type: "implementation"},
	}
	wantTask, wantMark := "running", record.RunOpen
	if taskHeld {
		wantTask = "held"
	}
	if ended {
		wantMark = record.RunEnded
	}
	status := workflow.PhaseStatus(phase.Implementing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two sinks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{task: {Entry: entry, Task: work, Given: work, From: phase.Admitted}},
			map[string]claim.Token{task: token}); err != nil {
			return err
		}
		if ended {
			runs, err := records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			for _, run := range runs {
				if run.Ref.Task().String() != task {
					continue
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state=$4, hold_reason=$5
			where issue=$1 and generation=$2 and task=$3`, key, generation, task, wantTask, taskHold); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='implementing', hold_reason=nullif($3, '')
			where key=$1 and generation=$2`, key, generation, string(reason)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held plan of two sinks: %v", err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
		State: supervise.StateFailed, Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
	if err := st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the failed implementing claim: %v", err)
	}

	read := func() (issuePhase, from, hold, a, aHold, b string, obligations, points, holds int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			(select hold_reason from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='b'),
			(select count(*) from core_live_obligations where core='workflow' and issue=i.key),
			(select count(*) from outbox where kind='core_point' and issue=i.key),
			(select count(*) from issue_holds where issue=i.key)
			from issues i where i.key=$1`, key, task).
			Scan(&issuePhase, &from, &hold, &a, &aHold, &b, &obligations, &points, &holds); err != nil {
			t.Fatalf("read %s, its tasks, obligations and points: %v", key, err)
		}
		return
	}
	issuePhase, from, hold, a, aHold, b, obligations, points, holds := read()
	if issuePhase != "held" || from != "implementing" || hold != string(reason) || a != wantTask || aHold != taskHold ||
		b != "waiting" || obligations != 0 || points != 0 || holds != 1 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s for %q, task b %s, %d obligations, %d points, %d hold rows; want held from implementing for %q, task a %s for %q, task b waiting, none and one",
			issuePhase, from, hold, a, aHold, b, obligations, points, holds, reason, wantTask, taskHold)
	}
	held := roleEntryRun(t, pool, key, role)
	if held.Mark != wantMark || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Kind() != record.PlaceStep || held.Ref.Position() != place || held.Entry.Entry != entry ||
		held.Claim != token || held.Entry.Task != work {
		t.Fatalf("the predecessor holds run %+v; want task %s's %s step %d at generation %d, entry %d, claim %s",
			held, task, wantMark, place, generation, entry, token)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, aHold, b, obligations, points, holds = read()
	starts := entryStartRows(t, pool, key)
	if reason == record.HoldPlanSinks {
		if len(starts) != 0 || obligations != 0 || points != 0 {
			t.Fatalf("after the migration, %s has %d starts, %d obligations and %d points; want none: a hold for the plan's unrecorded needs is no obsolete hold",
				key, len(starts), obligations, points)
		}
		if issuePhase != "held" || from != "implementing" || hold != string(record.HoldPlanSinks) || a != "running" || aHold != "" ||
			b != "waiting" || holds != 1 {
			t.Fatalf("after the migration, issue %s from %s for %q with %d hold rows, task a %s for %q, task b %s; want the hold for the plan's unrecorded needs kept from implementing, task a released to running and b waiting",
				issuePhase, from, hold, holds, a, aHold, b)
		}
		if run := roleEntryRun(t, pool, key, role); run.Ref != held.Ref || run.Mark != held.Mark || run.Claim != held.Claim ||
			run.Entry != held.Entry || run.Branch != held.Branch {
			t.Fatalf("after the migration, the implementer's run is %+v; want the run %+v as it was", run, held)
		}
		if !taskHeld {
			return
		}
		planSinksVersionAfterMigration(t, pool, key, task, role, token, entry, ended)
		return
	}
	if issuePhase != "implementing" || a != "running" || b != "waiting" {
		t.Fatalf("after the migration, issue %s, task a %s, task b %s; want implementing, task a running and b waiting", issuePhase, a, b)
	}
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

// planSinksVersionAfterMigration registers, after the migration released task a of key beneath its
// issue's hold for the plan's unrecorded needs, the version that records the plan's needs
// (givePlanSinksVersion). Where a's run ended, the version starts a's step once (endSinksHold);
// where it stays open under the failed claim, the version starts nothing, and the operator's retry
// of the implementer resends a's entry once under that claim.
func planSinksVersionAfterMigration(t *testing.T, pool *store.Pool, key, task string, role claim.Role, token claim.Token,
	entry int64, ended bool,
) {
	t.Helper()
	engine := entryEngine(t)
	givePlanSinksVersion(t, pool, engine, key, task, role)
	starts := entryStartRows(t, pool, key)
	if ended {
		if len(starts) != 1 {
			t.Fatalf("after the version that ends the hold, %s has %d ordinary queued starts; want one start of task %s's step", key, len(starts), task)
		}
		if start := starts[0].request; start.PlanTask != task || start.Role != role || start.Phase != phase.Implementing || start.Entry < 1 {
			t.Fatalf("after the version that ends the hold, queued start = %+v; want task %s's %s start at implementing", start, task, role)
		}
		return
	}
	if len(starts) != 0 {
		t.Fatalf("after the version that ends the hold, %s has %d ordinary queued starts; want none while task %s's run stays open", key, len(starts), task)
	}
	applyFact(t, pool, "api", "retry:"+key, intake.RestartPhase{Issue: key, Role: role}, engine)
	starts = entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the operator's retry, %s has %d ordinary queued starts; want one resend of task %s's entry %d", key, len(starts), task, entry)
	}
	start := starts[0].request
	got, err := start.ClaimOf("legion", key)
	if err != nil || got != token || start.PlanTask != task || start.Role != role || start.Entry != entry || start.Phase != phase.Implementing {
		t.Fatalf("after the operator's retry, queued start = %+v for %s (%v); want the %s's entry %d of task %s under %s at implementing",
			start, got, err, role, entry, task, token)
	}
}

// givePlanSinksVersion registers through engine version 2 of the plan of two sinks over key, its
// issue held for the plan's unrecorded needs: b needs task and gets a tester, since the workflow
// refuses a task no step attests whose needs a version changes, and task keeps its text and steps.
// The version ends the hold, so the issue then stands at implementing.
func givePlanSinksVersion(t *testing.T, pool *store.Pool, engine *workflow.Engine, key, task string, role claim.Role) {
	t.Helper()
	implementThenTest := []planmodel.Step{{Role: string(role)}, {Role: string(claim.RoleTester)}}
	applyFact(t, pool, "api", "plan-v2:"+key, intake.PlanGiven{Issue: key, Generation: 1, GivenBy: mustClaimToken(t, key, claim.RoleArchitect),
		Plan: planmodel.Plan{ArtifactID: "two-sinks-plan", Version: 2, Tasks: []planmodel.Task{
			{ID: task, Text: "Implement task a.", Steps: implementThenTest},
			{ID: "b", Text: "Implement task b.", Needs: []string{task}, Steps: implementThenTest},
		}},
		Held: intake.HeldPlan{ArtifactID: "two-sinks-plan", Version: 1}}, engine)
	issue := readIssue(t, pool, key)
	if issue == nil || issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("after the version that records the needs, issue = %+v; want %s at implementing with no hold", issue, key)
	}
}

// An earlier release held task a at its merge for its children, with no run of the merge, and the
// release after it held the issue over that for its plan's unrecorded needs (a plan of two tasks
// that no task needs). The migration releases task a to running at its merge as any task held
// beneath that hold, with no wait: it writes no wait on the children, no wait for an agent, no
// start, no obligation and no point, and keeps the issue's hold and its copy. The version that ends
// the hold starts what then stands with no open run (workflow's endSinksHold, startDeferredSteps):
// TestTheVersionThatEndsAPlanSinksHoldStartsTheReleasedMergeOnce.
// Before, the migration wrote the issue's wait on its children for task a's merge beneath the hold.
func TestATaskHeldForItsChildrenUnderAPlanSinksHoldIsReleasedWithNoWaitThroughTheMigration(t *testing.T) {
	t.Parallel()
	migrateMergeHeldForChildrenUnderPlanSinks(t, "LEGION-416")
}

// The version that ends the hold over the merge the migration released beneath it
// (TestATaskHeldForItsChildrenUnderAPlanSinksHoldIsReleasedWithNoWaitThroughTheMigration) starts
// that merge once, at task a's merge (workflow's endSinksHold, startDeferredSteps). The daemon
// boots after the migration, as an upgrade does, and the hold keeps the merge unstarted through
// the boot. The version keeps task a, the one task at its merge, as the task that merges: it drops
// task b, which waits at no act with no work, so a is the one task no task needs
// (record.MergingTaskOf). A version that kept b and made it need a would give b the merge, and a
// would stand at a merge its line no longer holds, which no role works (Walk.endingRole), so
// nothing would start it.
//
//   - the_version_that_ends_the_hold: the version, registered after the boot, ends the hold; the
//     issue stands at merging, and the merger has one start, of task a at its merge, which is the
//     one place of the issue started, once.
//   - no_version, the control: with no version the issue stays held for its plan's unrecorded
//     needs through the boot, and nothing starts.
func TestTheVersionThatEndsAPlanSinksHoldStartsTheReleasedMergeOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version bool
	}{
		{name: "the_version_that_ends_the_hold", version: true},
		{name: "no_version", version: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key, task = "LEGION-416", "a"
			pool := migrateMergeHeldForChildrenUnderPlanSinks(t, key)
			bootAndDeliverPointsDueBy(t, pool, key, time.Now().UTC())
			if tc.version {
				implementThenTest := []planmodel.Step{{Role: string(claim.RoleImplementer)}, {Role: string(claim.RoleTester)}}
				applyFact(t, pool, "api", "plan-v2:"+key, intake.PlanGiven{Issue: key, Generation: 1, GivenBy: mustClaimToken(t, key, claim.RoleArchitect),
					Plan: planmodel.Plan{ArtifactID: "two-sinks-plan", Version: 2, Tasks: []planmodel.Task{
						{ID: task, Text: "Implement task a.", Steps: implementThenTest},
					}},
					Held: intake.HeldPlan{ArtifactID: "two-sinks-plan", Version: 1}}, entryEngine(t))
			}
			issue := readIssue(t, pool, key)
			starts := entryStartRows(t, pool, key)
			var places, merges int
			if err := pool.QueryRow(t.Context(), `select count(*),
				coalesce(sum(starts) filter (where task = $2 and kind = 'merge'), 0)::bigint
				from step_starts where issue = $1`, key, task).Scan(&places, &merges); err != nil {
				t.Fatalf("read the step starts of %s: %v", key, err)
			}
			if !tc.version {
				if issue == nil || issue.Phase != phase.Held || !record.HeldFor(*issue, record.HoldPlanSinks) || len(starts) != 0 || places != 0 {
					t.Fatalf("after the boot with no version, issue = %+v with %d ordinary queued starts and %d places started; want %s held for its plan's unrecorded needs and nothing started",
						issue, len(starts), places, key)
				}
				return
			}
			if issue == nil || issue.Phase != phase.Merging || issue.Hold != nil {
				t.Fatalf("after the version that ends the hold, issue = %+v; want %s at merging with no hold", issue, key)
			}
			if len(starts) != 1 || places != 1 || merges != 1 {
				t.Fatalf("after the version that ends the hold, %s has %d ordinary queued starts, %d places started and %d starts of task %s's merge; want one start, of that merge, started once",
					key, len(starts), places, merges, task)
			}
			if start := starts[0].request; start.PlanTask != task || start.Role != claim.RoleMerger || start.Phase != phase.Merging || start.Entry < 1 {
				t.Fatalf("after the version that ends the hold, queued start = %+v; want the merger's start of task %s at merging", start, task)
			}
		})
	}
}

// migrateMergeHeldForChildrenUnderPlanSinks seeds key as an earlier release left task a held at its
// merge for its children beneath the issue's hold for its plan's unrecorded needs, checks the
// predecessor's rows, migrates once, checks the rows the migration leaves, and answers the pool.
func migrateMergeHeldForChildrenUnderPlanSinks(t *testing.T, key string) *store.Pool {
	t.Helper()
	const task = "a"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-sinks-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
	}
	status := workflow.PhaseStatus(phase.Merging)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two sinks at a merge",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, key, generation, task)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='children'
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='merging', hold_reason='plan-sinks'
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's merge held for its children beneath the hold of the plan's needs: %v", err)
	}
	read := func() (issuePhase, from, hold, a, aHold, kind, wait, waitStart string, starts, obligations, points int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''), t.state, t.hold_reason,
			t.running_kind, t.step_wait, coalesce(i.children_wait_start, ''),
			(select count(*) from step_starts s where s.issue=i.key),
			(select count(*) from core_live_obligations where core='workflow' and issue=i.key),
			(select count(*) from outbox where kind='core_point' and issue=i.key)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task).
			Scan(&issuePhase, &from, &hold, &a, &aHold, &kind, &wait, &waitStart, &starts, &obligations, &points); err != nil {
			t.Fatalf("read %s, task %s and its waits: %v", key, task, err)
		}
		return
	}
	issuePhase, from, hold, a, aHold, kind, wait, waitStart, runs, obligations, points := read()
	if issuePhase != "held" || from != "merging" || hold != string(record.HoldPlanSinks) || a != "held" || aHold != "children" ||
		kind != "merge" || wait != "" || waitStart != "" || runs != 0 || obligations != 0 || points != 0 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s for %q at %s waiting for %q, wait on the children %q, %d runs, %d obligations, %d points; want held from merging for the plan's needs, task a held for its children at its merge, and none of the rest",
			issuePhase, from, hold, a, aHold, kind, wait, waitStart, runs, obligations, points)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, aHold, kind, wait, waitStart, runs, obligations, points = read()
	if a != "running" || aHold != "" || kind != "merge" || wait != "" {
		t.Fatalf("after the migration, task a is %s for %q at %s waiting for %q; want it released to running at its merge with no wait", a, aHold, kind, wait)
	}
	if waitStart != "" {
		t.Fatalf("after the migration, %s's wait on its children holds the start of %q; want no wait on the children", key, waitStart)
	}
	if issuePhase != "held" || from != "merging" || hold != string(record.HoldPlanSinks) {
		t.Fatalf("after the migration, issue %s from %s for %q; want the hold for the plan's unrecorded needs kept from merging", issuePhase, from, hold)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 || runs != 0 || obligations != 0 || points != 0 {
		t.Fatalf("after the migration, %s has %d starts, %d runs, %d obligations and %d points; want none beneath the hold", key, len(starts), runs, obligations, points)
	}
	return pool
}

// An earlier release held task a beneath its issue's hold for its plan's unrecorded needs while a's
// step waited for its agent (plan_tasks.step_wait 'agent'): the plan of two sinks, a at its
// implementer's step 1 with no run there, held for a failed claim, and the issue's copy held from
// implementing for that reason. Migration 20261218200127_legacy_agent_waits gave the core's held
// start only to running tasks, so such a wait can reach this migration with none behind it
// (agent_wait_effect 0), and this migration writes no start, obligation or point beneath that hold.
// The version that records the plan's needs ends the hold, and after the boot, with each point due
// by then delivered, task a has one start of its step.
//
//   - no_held_start: the wait has no held start behind it. The migration releases task a and clears
//     the wait, so the version starts a's step (workflow's endSinksHold), where it stands with no
//     open run.
//   - held_start_behind, the control: the same wait with the core's held start behind it (its mark,
//     the open start obligation <issue>/a/1/implementer/agent-wait and its three points), which the
//     migration keeps: its work point starts a's step.
//
// Before, the migration released task a with no held start behind its kept wait: the workflow
// core's loader builds no waiter for such a row, and the version's starts pass over a task whose
// step waits (startDeferredSteps), so a's step never started.
func TestAHeldAgentWaitUnderAPlanSinksHoldStartsOnceThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		heldStart bool
	}{
		{name: "no_held_start"},
		{name: "held_start_behind", heldStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldAgentWaitUnderPlanSinks(t, tc.heldStart)
		})
	}
}

// heldAgentWaitUnderPlanSinks seeds the plan of two sinks with the issue's copy held from
// implementing for its plan's unrecorded needs and task a held for a failed claim at its
// implementer's step 1, with no run there, while that step waits for its agent, with the core's
// held start behind the wait where heldStart says so. It migrates once, registers the version that
// records the plan's needs, boots, delivers each point due by then, and reads the starts queued.
func heldAgentWaitUnderPlanSinks(t *testing.T, heldStart bool) {
	t.Helper()
	const key, task, role = "LEGION-423", "a", claim.RoleImplementer
	const generation, place = 1, 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	owner := mustClaimToken(t, key, claim.RoleArchitect)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-sinks-plan", GivenBy: owner, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: string(role), Type: "implementation"},
	}
	subject := fmt.Sprintf("%s/%s/%d/%s/agent-wait", key, task, place, role)
	var mark int64
	status := workflow.PhaseStatus(phase.Implementing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two sinks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, key, generation, task)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='', step_wait='agent', step_wait_since=$4
			where issue=$1 and generation=$2 and task=$3`, key, generation, task, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='implementing', hold_reason='plan-sinks'
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now); err != nil {
			return err
		}
		if !heldStart {
			return nil
		}
		// The core's held start as 20261218200127_legacy_agent_waits writes one: the wait's mark, the
		// open start obligation of that episode, its work point the start bound after the wait, and
		// its three points.
		mark = 1
		at := now.UnixMilli()
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,now,state)
			select 'workflow','LEGION',$3,jsonb_build_object('Issues',null,'Table',jsonb_build_object(
				'Entries',jsonb_build_array(jsonb_build_object('ID',ref,'Owner',$4::text,'Created',$3::bigint,
					'WorkPoint',$3+900000,'AlertPoint',$3+2780000,'OutagePoint',$3+2790000,'Deadline',$3+2800000,
					'WorkDue',false,'OwnerTold',false,'Alerted',false,'Outage',0)),
				'Highest',jsonb_build_array(ref),'LastEffect',3))
			from (select jsonb_build_object('Kind','start','Subject',$1::text,'Episode',$2::bigint) as ref) id`,
			subject, mark, at, string(owner)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core,subject,now,minted) values ('workflow',$1,$2,$3)`,
			key, at, mark+1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
			values ('workflow','LEGION',$1,$2,'start',$3,$4)`, key, generation, subject, mark); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into outbox(kind,issue,payload,attempts,next_at,last_error)
			select 'core_point',$1,jsonb_build_object('core','workflow','project','LEGION','id',p.id,
				'due',$4::bigint+p.delay,'point',p.name,
				'obligation',jsonb_build_object('kind','start','subject',$2::text,'episode',$3::bigint)),
				0,to_timestamp(($4+p.delay)/1000.0),''
			from (values (1,900000,'work'),(2,2780000,'alert'),(3,2790000,'outage')) p(id,delay,name)`,
			key, subject, mark, at); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update plan_tasks set agent_wait_effect=$4 where issue=$1 and generation=$2 and task=$3`,
			key, generation, task, mark)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's agent wait beneath the hold of the plan's needs: %v", err)
	}
	wantHeld, wantPoints := 0, 0
	if heldStart {
		wantHeld, wantPoints = 1, 3
	}
	read := func() (issuePhase, from, hold, a, aHold, wait string, effect int64, held, obligations, points, runs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''), t.state, t.hold_reason,
			t.step_wait, t.agent_wait_effect,
			(select count(*) from core_live_obligations l where l.core='workflow' and l.issue=i.key
				and l.kind='start' and l.subject=$3 and l.episode=t.agent_wait_effect),
			(select count(*) from core_live_obligations l where l.core='workflow' and l.issue=i.key),
			(select count(*) from outbox o where o.kind='core_point' and o.issue=i.key),
			(select count(*) from step_starts s where s.issue=i.key)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task, subject).
			Scan(&issuePhase, &from, &hold, &a, &aHold, &wait, &effect, &held, &obligations, &points, &runs); err != nil {
			t.Fatalf("read %s, task %s and its wait: %v", key, task, err)
		}
		return
	}
	issuePhase, from, hold, a, aHold, wait, effect, held, obligations, points, runs := read()
	if issuePhase != "held" || from != "implementing" || hold != string(record.HoldPlanSinks) || a != "held" || aHold != "" ||
		wait != "agent" || effect != mark || held != wantHeld || obligations != wantHeld || points != wantPoints || runs != 0 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s for %q waiting for %q with mark %d, %d held starts of it, %d obligations, %d points, %d runs; want held from implementing for the plan's needs, task a held for a failed claim waiting for its agent with mark %d, %d held starts, as many obligations, %d points and no run",
			issuePhase, from, hold, a, aHold, wait, effect, held, obligations, points, runs, mark, wantHeld, wantPoints)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, aHold, wait, effect, held, obligations, points, runs = read()
	if issuePhase != "held" || from != "implementing" || hold != string(record.HoldPlanSinks) || a != "running" || aHold != "" {
		t.Fatalf("after the migration, issue %s from %s for %q, task a %s for %q; want the hold for the plan's unrecorded needs kept from implementing and task a released to running",
			issuePhase, from, hold, a, aHold)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 || obligations != wantHeld || points != wantPoints || runs != 0 {
		t.Fatalf("after the migration, %s has %d starts, %d obligations, %d points and %d runs; want no start or run, and %d obligations and %d points as before: none is written beneath the hold",
			key, len(starts), obligations, points, runs, wantHeld, wantPoints)
	}
	if heldStart && (wait != "agent" || effect != mark || held != 1) {
		t.Fatalf("after the migration, task a waits for %q with mark %d and %d held starts of it; want the wait for its agent kept on its held start %d",
			wait, effect, held, mark)
	}

	givePlanSinksVersion(t, pool, entryEngine(t), key, task, role)
	later := time.Now().Add(20 * time.Minute).UTC()
	due := bootAndDeliverPointsDueBy(t, pool, key, later)
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the version that ends the hold, the boot and the %d points due by %v, %s has %d ordinary queued starts; want one start of task %s's step %d",
			due, later, key, len(starts), task, place)
	}
	if start := starts[0].request; start.PlanTask != task || start.Role != role || start.Phase != phase.Implementing || start.Entry < 1 {
		t.Fatalf("the queued start is %+v; want task %s's %s start of step %d at implementing", start, task, role, place)
	}
}
