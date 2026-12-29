package daemon

import (
	"context"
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

const obligationTimersRemoved = `update core_obligation_tables t set state = jsonb_set(t.state, '{Table,Entries}', (
	select coalesce(jsonb_agg(e - 'WorkPoint' - 'AlertPoint' - 'OutagePoint' - 'Deadline' - 'WorkDue' - 'OwnerTold' - 'Alerted' - 'Outage' order by n), '[]'::jsonb)
	from jsonb_array_elements(t.state->'Table'->'Entries') with ordinality as x(e, n)))
	where t.core = 'workflow' and jsonb_typeof(t.state->'Table'->'Entries') = 'array';
delete from outbox where kind = 'core_point' and payload->>'point' in ('work', 'alert', 'outage')`

func applyLegacyAgentWaits(t *testing.T, pool *store.Pool) error {
	t.Helper()
	if _, err := pool.Exec(t.Context(), migrationSQL(t, legacyAgentWaitsMigration)); err != nil {
		return err
	}
	_, err := pool.Exec(t.Context(), obligationTimersRemoved)
	return err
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
	t.Run("a retro's wait starts the retro once its agent is free", func(t *testing.T) {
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
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-208"
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	k, err := claim.AgentToken(project, key, "k")
	if err != nil {
		t.Fatal(err)
	}
	waited := time.Now().Add(-time.Hour).UTC()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: architect, GivenAt: waited.Add(-time.Hour)}
	running := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Do x.", State: record.TaskRunning, Place: running},
		{Issue: key, Generation: 1, Task: "y", PlanVersion: 1, BlockText: "Do y.", State: record.TaskRunning, Place: running},
		{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.", Needs: []string{"x", "y"}, State: record.TaskWaiting},
	}
	steps := record.NameAgents(nil, []record.KeyName{{Name: "k", AgentKey: "k", Generation: 1}}, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "y", Position: 1, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "reviewer", Type: planmodel.TypeReview},
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", HandedOver: true}, phase.Testing); err != nil {
			return err
		}
		for i, task := range []string{"x", "y"} {
			stored, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			row, _ := stored.TaskOf(task)
			branch, err := records.AssignTaskBranch(ctx, tx, row.ID)
			if err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
				Number: 44 + i, Task: task, Generation: 1, Branch: branch, HeadSHA: "head-" + task, Failing: []string{}}); err != nil {
				return err
			}
		}
		return records.SetStepWait(ctx, tx, key, 1, "y", record.StepWaitAgent, &waited)
	}); err != nil {
		t.Fatalf("seed %s with y's wait for k as an earlier release wrote it: %v", key, err)
	}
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

	if err := applyLegacyAgentWaits(t, pool); err != nil {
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

	applyCompletion(t, pool, "x-tested", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester, Claim: k, Task: "x",
		Verdict: "pass", Summary: "tested", Commit: "head-x", HandoffRecord: "test-x", HandoffVersion: 1}, engine)

	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'planTask' = 'y'`,
		key, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
		t.Fatalf("count y's starts: %v", err)
	}
	if stepWait, _ := wait(); stepWait != "" || starts != 1 {
		t.Fatalf("after x's pass y's row waits for %q with %d starts queued, want its step started once: k is free", stepWait, starts)
	}
}

func seedLegacyRetroWait(t *testing.T, pool *store.Pool, records *record.Postgres, key string) {
	t.Helper()
	ctx := context.Background()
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
			Place: record.TaskPlace{Kind: record.PlaceRetro}},
		{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Do x.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
	}
	steps := record.NameAgents(nil, []record.KeyName{{Name: "k", AgentKey: "k", Generation: 1}}, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "r", Position: 1, Role: "implementer", AgentKey: "k", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: "implementer", AgentKey: "k", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "x", Position: 2, Role: "tester", Type: planmodel.TypeTesting},
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true},
			phase.Implementing); err != nil {
			return err
		}
		for i, task := range []string{"r", "x"} {
			stored, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			row, _ := stored.TaskOf(task)
			branch, err := records.AssignTaskBranch(ctx, tx, row.ID)
			if err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
				Number: 54 + i, Task: task, Generation: 1, Branch: branch, HeadSHA: "head-" + task, Failing: []string{}}); err != nil {
				return err
			}
		}
		return records.SetStepWait(ctx, tx, key, 1, "r", record.StepWaitAgent, &waited)
	}); err != nil {
		t.Fatalf("seed %s with r's retro waiting for k as an earlier release wrote it: %v", key, err)
	}
}

func legacyRetroWaitStartsAfterTheMigration(t *testing.T) {
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-209"
	seedLegacyRetroWait(t, pool, records, key)
	if err := applyLegacyAgentWaits(t, pool); err != nil {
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
	applyCompletion(t, pool, "x-implemented", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer, Claim: k, Task: "x",
		Summary: "implemented", Commit: "head-x", HandoffRecord: "impl-x", HandoffVersion: 1}, engine)

	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'planTask' = 'r'`,
		key, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
		t.Fatalf("count r's starts: %v", err)
	}
	if stepWait, _ := wait(); stepWait != "" || starts != 1 {
		t.Fatalf("after x's implementer passed r's retro waits for %q with %d starts queued, want its retro started once: k is free", stepWait, starts)
	}
}

func legacyBesideMergeRetroWaitIsRefused(t *testing.T) {
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-210"
	seedLegacyRetroWait(t, pool, records, key)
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
