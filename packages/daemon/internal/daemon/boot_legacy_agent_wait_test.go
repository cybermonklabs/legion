package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planmodel "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const legacyAgentWaitsMigration = 20261218200127

func applyLegacyAgentWaits(t *testing.T, st *store.Store) error {
	t.Helper()
	if _, err := st.Migrate(t.Context()); err != nil {
		return err
	}
	return st.BuildClaimIndexes(t.Context())
}

func putLegacyAgentWait(ctx context.Context, tx pgx.Tx, version record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep,
	issue record.Issue, firstPull int, waiting string, waited time.Time) error {
	if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
		return err
	}
	if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
		return err
	}
	number := firstPull
	for _, task := range tasks {
		if task.Branch == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
			values ($1, $2, $3, $4, $5, $6, '[]', 0, 0, 'null', $7, '', '', 'open', '', '')`,
			issue.Key, issue.Repo, number, task.Branch, "head-"+task.Task, time.Time{}, int64(task.Generation)); err != nil {
			return fmt.Errorf("seed the pull request of legacy task %s: %w", task.Task, err)
		}
		number++
	}
	_, err := tx.Exec(ctx, `update plan_tasks set step_wait = 'agent', step_wait_since = $3 where issue = $1 and generation = $2 and task = $4`,
		issue.Key, int64(issue.Generation), waited, waiting)
	return err
}

func seedLegacyAgentWait(t *testing.T, pool *store.Pool, key string) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	waited := time.Now().Add(-time.Hour).UTC()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: architect, GivenAt: waited.Add(-time.Hour)}
	running := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Do x.", State: record.TaskRunning, Place: running,
			Branch: claim.TaskBranch(key, "x")},
		{Issue: key, Generation: 1, Task: "y", PlanVersion: 1, BlockText: "Do y.", State: record.TaskRunning, Place: running,
			Branch: claim.IssueBranch(key)},
		{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.", Needs: []string{"x", "y"}, State: record.TaskWaiting},
	}
	steps := record.NameAgents(nil, []record.KeyName{{Name: "k", AgentKey: "k", Generation: 1}}, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "y", Position: 1, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "reviewer", Type: planmodel.TypeReview},
	})
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", HandedOver: true}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return putLegacyAgentWait(ctx, tx, version, tasks, steps, issue, 44, "y", waited)
	}); err != nil {
		t.Fatalf("seed %s with y's wait for k as an earlier release wrote it: %v", key, err)
	}
}

func TestALegacyWaitForAnAgentStartsItsStepOnceTheAgentIsFreeAfterTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept bool
	}{
		{name: "a first deploy"},
		{name: "a core that keeps a state of the issue", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			legacyAgentWaitStartsAfterTheMigration(t, tc.kept)
		})
	}
	t.Run("the import keeps a retro's wait", func(t *testing.T) {
		t.Parallel()
		legacyRetroWaitStartsAfterTheMigration(t)
	})
	t.Run("a wait at a retro beside the merge is refused", func(t *testing.T) {
		t.Parallel()
		legacyBesideMergeRetroWaitIsRefused(t)
	})
}

func legacyAgentWaitStartsAfterTheMigration(t *testing.T, kept bool) {
	ctx := context.Background()
	st := storeBeforeTheLegacyWaitConversion(t)
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-208"
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	k, err := claim.AgentToken(project, key, "k")
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyAgentWait(t, pool, key)
	if kept {
		if _, err := pool.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, 0, 0)`, workflowcore.Name, key); err != nil {
			t.Fatalf("keep a workflow core state of %s: %v", key, err)
		}
	}
	wait := func() (string, int64) {
		t.Helper()
		var stepWait string
		var mark int64
		if err := pool.QueryRow(ctx, `select step_wait, agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'y'`, key).
			Scan(&stepWait, &mark); err != nil {
			t.Fatalf("read y's wait: %v", err)
		}
		return stepWait, mark
	}
	if stepWait, mark := wait(); stepWait != string(record.StepWaitAgent) || mark != 0 {
		t.Fatalf("y's row waits for %q with mark %d before the migration, want its agent with mark 0: the case is not seeded", stepWait, mark)
	}

	if err := applyLegacyAgentWaits(t, st); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	stepWait, mark := wait()
	if stepWait != string(record.StepWaitAgent) || mark <= 0 {
		t.Fatalf("y's row waits for %q with mark %d after the migration, want its agent with a mark above 0", stepWait, mark)
	}
	var opened, points int
	var minted int64
	if err := pool.QueryRow(ctx, `select
			(select count(*) from core_live_obligations where core = $1 and issue = $2 and generation = 1 and kind = 'start'
				and subject = $3 and episode = $4),
			(select count(*) from outbox where kind = 'core_point' and issue = $2
				and payload @> jsonb_build_object('obligation', jsonb_build_object('kind', 'start', 'subject', $3::text, 'episode', $4::bigint))),
			(select minted from core_subjects where core = $1 and subject = $2)`,
		workflowcore.Name, key, key+"/y/1/tester/agent-wait", mark).Scan(&opened, &points, &minted); err != nil {
		t.Fatalf("read what the migration opened: %v", err)
	}
	if opened != 1 || points != 0 || minted < mark {
		t.Fatalf("the migration opened %d start obligations of y's wait at episode %d with %d points, minted %d; want one, no point, minted at or above it",
			opened, mark, points, minted)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	if err := coreRuntime(t, pool, engine).booted(ctx, 42); err != nil {
		t.Fatalf("boot: %v", err)
	}
	if stepWait, after := wait(); stepWait != string(record.StepWaitAgent) || after != mark {
		t.Fatalf("y's row waits for %q with mark %d after the boot, want its agent still with mark %d: x holds k", stepWait, after, mark)
	}

	agent := requireCapturedAgentWait(t, pool, key, "y", 1, key+"/y/1/tester/agent-wait", mark)
	requirePositionalCompletionRefused(t, pool, "x-tested", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester, Claim: k, Task: "x",
		Verdict: "pass", Summary: "tested", Commit: "head-x", HandoffRecord: "test-x", HandoffVersion: 1}, engine)

	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'planTask' = 'y'`,
		key, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
		t.Fatalf("count y's starts: %v", err)
	}
	if stepWait, after := wait(); stepWait != string(record.StepWaitAgent) || after != mark || starts != 0 {
		t.Fatalf("the positional report left y waiting for %q at %d with %d starts, want its agent wait at %d and no starts", stepWait, after, starts, mark)
	}
	checkTasksTakeTurnsOnAgent(t, agent)
}

func seedLegacyRetroWait(t *testing.T, pool *store.Pool, key string) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	waited := time.Now().Add(-time.Hour).UTC()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: architect, GivenAt: waited.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "r", PlanVersion: 1, BlockText: "Do r.", Needs: []string{"x"}, Merges: true, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceRetro}, Branch: claim.IssueBranch(key)},
		{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Do x.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Branch: claim.TaskBranch(key, "x")},
	}
	steps := record.NameAgents(nil, []record.KeyName{{Name: "k", AgentKey: "k", Generation: 1}}, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "r", Position: 1, Role: "implementer", AgentKey: "k", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: "implementer", AgentKey: "k", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "x", Position: 2, Role: "tester", Type: planmodel.TypeTesting},
	})
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return putLegacyAgentWait(ctx, tx, version, tasks, steps, issue, 54, "r", waited)
	}); err != nil {
		t.Fatalf("seed %s with r's retro waiting for k as an earlier release wrote it: %v", key, err)
	}
}

func legacyRetroWaitStartsAfterTheMigration(t *testing.T) {
	ctx := context.Background()
	st := storeBeforeTheLegacyWaitConversion(t)
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-209"
	seedLegacyRetroWait(t, pool, key)
	if err := applyLegacyAgentWaits(t, st); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	wait := func() (string, int64) {
		t.Helper()
		var stepWait string
		var mark int64
		if err := pool.QueryRow(ctx, `select step_wait, agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'r'`, key).
			Scan(&stepWait, &mark); err != nil {
			t.Fatalf("read r's wait: %v", err)
		}
		return stepWait, mark
	}
	stepWait, mark := wait()
	var opened int
	if err := pool.QueryRow(ctx, `select count(*) from core_live_obligations where core = $1 and issue = $2 and kind = 'start' and subject = $3 and episode = $4`,
		workflowcore.Name, key, key+"/r/2/implementer/agent-wait", mark).Scan(&opened); err != nil {
		t.Fatalf("read the obligation the migration opened: %v", err)
	}
	if stepWait != string(record.StepWaitAgent) || mark <= 0 || opened != 1 {
		t.Fatalf("r's retro waits for %q with mark %d and %d start obligations of its retro place after the migration, want its agent, a mark and one",
			stepWait, mark, opened)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	if err := coreRuntime(t, pool, engine).booted(ctx, 42); err != nil {
		t.Fatalf("boot: %v", err)
	}
	if stepWait, after := wait(); stepWait != string(record.StepWaitAgent) || after != mark {
		t.Fatalf("r's retro waits for %q with mark %d after the boot, want its agent still with mark %d: x holds k", stepWait, after, mark)
	}
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	k, err := claim.AgentToken(project, key, "k")
	if err != nil {
		t.Fatal(err)
	}
	requireCapturedAgentWait(t, pool, key, "r", 1, key+"/r/2/implementer/agent-wait", mark)
	requirePositionalCompletionRefused(t, pool, "x-implemented", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer, Claim: k, Task: "x",
		Summary: "implemented", Commit: "head-x", HandoffRecord: "impl-x", HandoffVersion: 1}, engine)

	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'planTask' = 'r'`,
		key, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
		t.Fatalf("count r's starts: %v", err)
	}
	if stepWait, after := wait(); stepWait != string(record.StepWaitAgent) || after != mark || starts != 0 {
		t.Fatalf("the positional report left r's retro waiting for %q at %d with %d starts, want its agent wait at %d and no starts", stepWait, after, starts, mark)
	}
	checkGeneratedRetroDelivery(t)
}

func requireCapturedAgentWait(t *testing.T, pool *store.Pool, issue, task string, place int, subject string, mark int64) string {
	t.Helper()
	var keptWait, keptStart bool
	var agent string
	err := pool.QueryRow(t.Context(), `select
		legacy->'tasks' @> jsonb_build_array(jsonb_build_object('task', $2::text, 'generation', 1, 'step_wait', 'agent', 'agent_wait_effect', $4::bigint)),
		legacy->'live_obligations' @> jsonb_build_array(jsonb_build_object('kind', 'start', 'subject', $3::text, 'episode', $4::bigint)),
		coalesce((select step->>'agent' from jsonb_array_elements(tasks) step
			where step->>'legacy_task' = $2 and (step->>'legacy_place')::int = $5), '')
		from task_workflow_imports where issue = $1 and project = 'LEGION' and generation = 1`, issue, task, subject, mark, place).
		Scan(&keptWait, &keptStart, &agent)
	if err != nil || !keptWait || !keptStart || agent != "k" {
		t.Fatalf("import of %s: captured %s's agent wait %t and start %t at episode %d with agent %q, want k: %v", issue, task, keptWait, keptStart, mark, agent, err)
	}
	return agent
}

func requirePositionalCompletionRefused(t *testing.T, pool *store.Pool, id string, fact intake.HandoffComplete, engine *workflow.Engine) {
	t.Helper()
	result, err := complete(t, t.Context(), pool, id, fact, engine)
	if err != nil || result.Refusal == nil || result.Refusal.Code != "TASK_WORKFLOW_OWNED_BY_DISPATCH" {
		t.Fatalf("positional report %s: refusal %+v, error %v, want Dispatch ownership refusal", id, result.Refusal, err)
	}
}

func legacyBesideMergeRetroWaitIsRefused(t *testing.T) {
	ctx := context.Background()
	pool := storeBeforeTheLegacyWaitConversion(t).Pool()
	const key = "LEGION-210"
	seedLegacyRetroWait(t, pool, key)
	if _, err := pool.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ($1, 1, $1, now(), true)
		on conflict (issue, generation) do update set retro_beside_merge = true`, key); err != nil {
		t.Fatalf("make %s's run walk the retro beside the merge: %v", key, err)
	}
	_, err := pool.Exec(ctx, migrationSQL(t, legacyAgentWaitsMigration))
	want := "legacy agent wait at a retro its line holds no place for: issue LEGION-210, task r, generation 1"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the migration of a wait at a retro beside the merge = %v, want it refused with %q", err, want)
	}
	var stepWait string
	var mark int64
	if err := pool.QueryRow(ctx, `select step_wait, agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'r'`, key).
		Scan(&stepWait, &mark); err != nil {
		t.Fatalf("read r's wait: %v", err)
	}
	if stepWait != string(record.StepWaitAgent) || mark != 0 {
		t.Fatalf("r's retro waits for %q with mark %d after the refused migration, want its agent and mark 0, as the release before left it", stepWait, mark)
	}
}
