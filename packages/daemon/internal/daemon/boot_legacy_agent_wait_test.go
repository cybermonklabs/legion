package daemon

import (
	"context"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// legacyAgentWaitsMigration is the migration that gives each wait for an agent an earlier release
// kept the workflow core's held start (store migration 20261218200127_legacy_agent_waits).
const legacyAgentWaitsMigration = 20261218200127

// legacyWaitsDeploy is a database of the test's own as the deploy of legacyAgentWaitsMigration finds
// it: every embedded migration below that version applied, each as Store.Migrate applies it
// (storeWithholding), and the deploy's migrations, that one and each above it, in version order,
// which the test applies once it seeded the waits (applyMigrationsByHand). The migrations above it
// change what it wrote: 20261222113925_core_issue_tables splits the project table it opens each
// held start in into the tables of the issues.
func legacyWaitsDeploy(t *testing.T) (*store.Store, []migrations.Migration) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var deploy []migrations.Migration
	var versions []int
	for _, migration := range all {
		if migration.Version >= legacyAgentWaitsMigration {
			deploy = append(deploy, migration)
			versions = append(versions, migration.Version)
		}
	}
	st, _ := storeWithholding(t, "legion_legacy_waits", versions...)
	return st, deploy
}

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
// A wait at a retro its line holds is migrated as a step's is: tasks x and r each have agent k
// implement, x implements, and r, at its retro (run by its last implementation step, k), waits for
// k. The migration gives r the held start of its retro place (LEGION-209/r/2/implementer/agent-wait),
// and once x's implementer passes, which frees k, r's retro starts once. A wait at a retro its line
// holds no place for (the run walks the retro beside the merge) is one the release before never
// writes and the core cannot hold, so the migration refuses it, naming the row, and changes nothing.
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
	st, deploy := legacyWaitsDeploy(t)
	pool := st.Pool()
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
				Number: 44 + i, Task: task, Generation: 1, Branch: branch, HeadSHA: "head-" + task, Failing: []string{}}, record.PullRequestWritePut); err != nil {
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

	applyMigrationsByHand(t, st, deploy)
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
	var held int
	if err := pool.QueryRow(ctx, `select count(*) from core_issue_tables t,
		jsonb_array_elements(coalesce(nullif(t.state->'Entries', 'null'), '[]')) e
		where t.core = $1 and t.project = 'LEGION' and t.issue = $2 and e->'ID'->>'Kind' = 'start' and e->'ID'->>'Subject' = $3
		and (e->'ID'->>'Episode')::bigint = $4`, workflowcore.Name, key, key+"/y/1/tester/agent-wait", mark).Scan(&held); err != nil {
		t.Fatalf("read %s's obligation table: %v", key, err)
	}
	if held != 1 {
		t.Fatalf("%s's obligation table holds y's held start %d times after the deploy's migrations, want once", key, held)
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

// seedLegacyRetroWait seeds key with tasks x and r, each of whose implementation steps agent k
// works: x implements at its step 1 with its pull request open at head-x, and r, which needs x and
// so is the plan's one task no task needs, stands at its retro waiting for k, as the release before
// wrote that wait. r's line holds its retro (record.StoredPlan.MergingTask, linesOf).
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
				Number: 54 + i, Task: task, Generation: 1, Branch: branch, HeadSHA: "head-" + task, Failing: []string{}}, record.PullRequestWritePut); err != nil {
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
	st, deploy := legacyWaitsDeploy(t)
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-209"
	seedLegacyRetroWait(t, pool, records, key)
	applyMigrationsByHand(t, st, deploy)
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

// legacyBesideMergeRetroWaitIsRefused seeds the retro wait of seedLegacyRetroWait on a run that walks
// the retro beside the merge, whose line holds no retro place: the migration fails naming the row,
// and its transaction leaves the wait as it was.
func legacyBesideMergeRetroWaitIsRefused(t *testing.T) {
	ctx := context.Background()
	st, _ := legacyWaitsDeploy(t)
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-210"
	seedLegacyRetroWait(t, pool, records, key)
	if _, err := pool.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ($1, 1, $1, now(), true)
		on conflict (issue, generation) do update set retro_beside_merge = true`, key); err != nil {
		t.Fatalf("make %s's run walk the retro beside the merge: %v", key, err)
	}
	// One query string runs as one implicit transaction, so a refusal leaves nothing of it.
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
