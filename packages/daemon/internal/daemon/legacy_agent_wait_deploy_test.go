package daemon

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// storeBeforeTheLegacyWaitConversion is a database of its own as a daemon of the release before the
// conversion of legacy waits left it: every embedded migration stamped below
// legacyAgentWaitsMigration, applied as the store applies one (the SQL and its schema_version row in
// one transaction), so 20261217084907_core_agent_wait has marked each wait for an agent 0. Its
// Migrate is the deploy of this release: it applies what the binary embeds at or above that stamp,
// and a release that ships no conversion of legacy waits embeds none there.
func storeBeforeTheLegacyWaitConversion(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, testdb.Database(t, "legion_legacy_wait_deploy"))
	if err != nil {
		t.Fatalf("open the store of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	widened := false
	for _, migration := range all {
		if migration.Version >= legacyAgentWaitsMigration {
			break
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatalf("build the claims' indexes: %v", err)
	}
	return st
}

// A wait for an agent that a release before the workflow core wrote on a step's row is held over
// the deploy and starts its step once the agent is free: tasks x and y each test on agent k, x runs,
// y's step waits for k on its row alone (step_wait 'agent', and the mark 0 that
// 20261217084907_core_agent_wait gave every such wait), and z, a reviewer's, needs both. The deploy
// migrates the store as the daemon's boot does (store.Store.Migrate, over a store that holds every
// migration of the release before), and the daemon boots. Then y still waits, nothing of its step has
// started, and the core holds its wait: y's row's mark names the start obligation of y's place
// (LEGION-208/y/1/tester/agent-wait) that the project's table holds open at generation 1. x's tester
// passes, which frees k, and y's step starts once.
//
// The fault it catches is a deploy after which the core holds no wait of y's (no migration converts
// such a wait, so y's mark stays 0 and the loader gives it as a waiter of episode 0, which a settle
// that adopts waits hands the core only at a later fact; its control: the deploy with the conversion
// taken out, under which the loader skips the row and y waits for ever).
func TestALegacyWaitForAnAgentIsHeldOverTheDeployAndStartsOnceItsAgentIsFree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storeBeforeTheLegacyWaitConversion(t)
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
	xBranch, yBranch := claim.TaskBranchOfGive(key, "x", 1), claim.IssueBranch(key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, handed_over,
			repo, default_branch, github_repo, rank, last_dispatch_seq, dispatch_status)
			values ($1, $1, 'LEGION', 'root', 'testing', 1, 'in_progress', true, 'acme/widgets', 'main', 'acme/widgets', 'U', 0, 'in_progress')`, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', 'plan-artifact', $2, $3)`, key, string(architect), waited.Add(-time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, branch, step_wait, step_wait_since)
			values ($1, 1, 'x', 1, 'Do x.', '{}', 'running', 'step', 1, $2, '', null),
			       ($1, 1, 'y', 1, 'Do y.', '{}', 'running', 'step', 1, $3, 'agent', $4),
			       ($1, 1, 'z', 1, 'Do z.', '{x,y}', 'waiting', '', 0, '', '', null)`, key, xBranch, yBranch, waited); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, 'x', 1, 'tester', 'testing', 'k', 'k'),
			       ($1, 1, 'y', 1, 'tester', 'testing', 'k', 'k'),
			       ($1, 1, 'z', 1, 'reviewer', 'review', '', 'reviewer')`, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, 'k', 'k', 1)`, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch, one_task)
			values ($1, 1, $2, false), ($1, 1, $3, false)`, key, xBranch, yBranch); err != nil {
			return err
		}
		start := workflow.StepID(key, 1, record.StepPlace{Task: "x", Kind: record.PlaceStep, Place: 1}, 1)
		if _, err := tx.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run,
				record, entry, entry_task, given_task, plan_artifact, plan_version, branch, role)
			values ($1, 1, 'x', 'step', 1, 1, $2, $3, 'open',
				jsonb_build_object('id', $4::text, 'task', 'x', 'kind', 'step', 'step', 1, 'generation', 1, 'role', 'tester', 'type', 'testing', 'agent', $2::text),
				1, 'Test x.', 'Test x.', 'plan-artifact', 1, $5, 'tester')`, key, string(k), waited, start, xBranch); err != nil {
			return err
		}
		for _, pr := range []record.PullRequest{
			{Issue: key, Repo: "acme/widgets", Number: 44, Generation: 1, Branch: xBranch, HeadSHA: "head-x", HeadUpdatedAt: waited, State: record.PullRequestOpen},
			{Issue: key, Repo: "acme/widgets", Number: 45, Generation: 1, Branch: yBranch, HeadSHA: "head-y", HeadUpdatedAt: waited, State: record.PullRequestOpen},
		} {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s with y's wait for k as a release before the core wrote it: %v", key, err)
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
	starts := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'planTask' = 'y'`,
			key, string(record.OutboxKindSupervise)).Scan(&n); err != nil {
			t.Fatalf("count y's starts: %v", err)
		}
		return n
	}
	if stepWait, mark := wait(); stepWait != string(record.StepWaitAgent) || mark != 0 {
		t.Fatalf("y's row waits for %q with mark %d before the deploy, want its agent with mark 0: the case is not seeded", stepWait, mark)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	if err := coreRuntime(t, pool, engine).booted(ctx, 42); err != nil {
		t.Fatalf("boot: %v", err)
	}

	stepWait, mark := wait()
	var opened int
	if err := pool.QueryRow(ctx, `select count(*) from core_live_obligations where core = $1 and issue = $2 and generation = 1 and kind = 'start'
		and subject = $3 and episode = $4`, workflowcore.Name, key, key+"/y/1/tester/agent-wait", mark).Scan(&opened); err != nil {
		t.Fatalf("read the start obligation of y's wait: %v", err)
	}
	if stepWait != string(record.StepWaitAgent) || starts() != 0 || mark <= 0 || opened != 1 {
		t.Fatalf("after the deploy and the boot y's row waits for %q with mark %d, %d starts queued and %d open start obligations of its place at that episode; "+
			"want it held: waiting for its agent, nothing started, its mark naming the one start obligation the core holds open", stepWait, mark, starts(), opened)
	}

	applyCompletion(t, pool, "x-tested", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester, Claim: k, Task: "x",
		Verdict: "pass", Summary: "tested", Commit: "head-x", HandoffRecord: "test-x", HandoffVersion: 1}, engine)

	if stepWait, _ := wait(); stepWait != "" || starts() != 1 {
		t.Fatalf("after x's pass y's row waits for %q with %d starts queued, want its step started once: k is free", stepWait, starts())
	}
}
