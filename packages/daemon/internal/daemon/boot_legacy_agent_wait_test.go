package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// legacyAgentWaitsMigration is the migration that gives each wait for an agent an earlier release
// kept the workflow core's held start (store migration 20261218200127_legacy_agent_waits).
const legacyAgentWaitsMigration = 20261218200127

// A wait for an agent that an earlier release wrote on a step's row, with no start obligation of
// the workflow core's behind it (plan_tasks.agent_wait_effect 0, as 20261217084907 left every
// wait), starts its step once the agent is free after the deploy: tasks x and y each test on agent
// k, x runs, y's step waits for k on such a row, and z, a reviewer's, needs both. The deploy's
// migration gives y's wait the held start the core's busy entry writes: its mark e, and the open
// start obligation LEGION-208/y/1/tester/agent-wait of episode e, at or below the subject's minted.
// The daemon boots, with no conversion of its own; y still waits; x's tester passes, which frees
// k, and y's step starts once. It holds on a first deploy, where the core has no state of the issue
// yet, and where the core already keeps one.
//
// A wait at no step, a retro's, is cleared by the migration: the task stands unstarted for the
// engine's start, and no obligation is opened for it.
//
// The fault it catches is a wait nobody holds after the deploy: without the migration the loader
// skips the row, whose mark names no open obligation, and y waits for ever.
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
	t.Run("a wait at no step is cleared", func(t *testing.T) {
		t.Parallel()
		legacyRetroWaitIsCleared(t)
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

	if _, err := pool.Exec(ctx, migrationSQL(t, legacyAgentWaitsMigration)); err != nil {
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
	if opened != 1 || points != 3 || minted < mark {
		t.Fatalf("the migration opened %d start obligations of y's wait at episode %d with %d points, minted %d; want one, its three points, minted at or above it",
			opened, mark, points, minted)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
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

// legacyRetroWaitIsCleared seeds a retro's wait for its agent as the release before wrote it (its
// writer names the task's last step, but the task stands at its retro, no step of its line) and
// migrates: the row waits for nothing, and the migration opens nothing for it.
func legacyRetroWaitIsCleared(t *testing.T) {
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-209"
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
	tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: "r", PlanVersion: 1, BlockText: "Do r.", Merges: true,
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceRetro}}}
	steps := []record.PlanStep{{Issue: key, Generation: 1, Task: "r", Position: 1, Role: "implementer", Type: planmodel.TypeImplementation}}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "root", Phase: phase.Retro, Generation: 1, Status: "in_progress", HandedOver: true}, phase.Retro); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, key, 1, "r", record.StepWaitAgent, &waited)
	}); err != nil {
		t.Fatalf("seed %s with r's retro waiting for its agent as an earlier release wrote it: %v", key, err)
	}
	if _, err := pool.Exec(ctx, migrationSQL(t, legacyAgentWaitsMigration)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var stepWait string
	var mark int64
	var opened int
	if err := pool.QueryRow(ctx, `select step_wait, agent_wait_effect, (select count(*) from core_live_obligations where issue = $1)
		from plan_tasks where issue = $1 and generation = 1 and task = 'r'`, key).Scan(&stepWait, &mark, &opened); err != nil {
		t.Fatalf("read r's wait: %v", err)
	}
	if stepWait != "" || mark != 0 || opened != 0 {
		t.Fatalf("r's retro waits for %q with mark %d and %d obligations after the migration, want no wait, no mark and none opened", stepWait, mark, opened)
	}
}
