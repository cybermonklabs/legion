package daemon

import (
	"context"
	"fmt"
	"math"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const attestationBlockIdentityStamp = 20261222161400

const dismissedReviewsStamp = 20261222161500

func storeBeforeTheLegacyWaitConversion(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_legacy_wait_deploy"))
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
		if migration.Version >= legacyAgentWaitsMigration && migration.Version != attestationBlockIdentityStamp &&
			migration.Version != dismissedReviewsStamp && !planColumnMigrations[migration.Version] &&
			!strings.HasSuffix(migration.Name, "_start_fresh.up.sql") && !strings.HasSuffix(migration.Name, "_pull_request_merge_read_fence.up.sql") {
			continue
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
	if _, err := st.Pool().Exec(ctx, `create index claims_architect on claims (tree) with (deduplicate_items = off) where role = 'architect' and not retired`); err != nil {
		t.Fatalf("build claims_architect as the release before built it: %v", err)
	}
	return st
}

// The fixture writes old data with readers that still require these columns.
var planColumnMigrations = map[int]bool{
	20261224115612: true, 20261224115613: true, 20261224115614: true, issueStoppedByMigration: true, 20261228153523: true,
	migrations.MergeHeadConfirmation: true, 20270101215501: true,
}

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
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: architect, GivenAt: waited.Add(-time.Hour)}
	running := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Do x.", State: record.TaskRunning, Place: running,
			Branch: claim.TaskBranch(key, "x")},
		{Issue: key, Generation: 1, Task: "y", PlanVersion: 1, BlockText: "Do y.", State: record.TaskRunning, Place: running,
			Branch: claim.IssueBranch(key)},
		{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.", Needs: []string{"x", "y"}, State: record.TaskWaiting},
	}
	steps := record.NameAgents(nil, []record.KeyName{{Name: "k", AgentKey: "k", Generation: 1}}, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: "implementer", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "x", Position: 2, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "y", Position: 1, Role: "implementer", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "y", Position: 2, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "implementer", Type: planmodel.TypeImplementation},
		{Issue: key, Generation: 1, Task: "z", Position: 2, Role: "reviewer", Type: planmodel.TypeReview},
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", HandedOver: true}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
			return err
		}
		for i, task := range tasks {
			if task.Branch == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
				failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
				values ($1, $2, $3, $4, $5, $6, '[]', 0, 0, 'null', 1, '', '', 'open', '', '')`,
				key, issue.Repo, 44+i, task.Branch, "head-"+task.Task, time.Time{}); err != nil {
				return fmt.Errorf("seed the pull request of legacy task %s: %w", task.Task, err)
			}
		}
		_, err := tx.Exec(ctx, `update plan_tasks set step_wait = 'agent', step_wait_since = $2 where issue = $1 and generation = 1 and task = 'y'`,
			key, waited)
		return err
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
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatalf("build the claims' indexes as the daemon does once it serves after the deploy: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	if err := coreRuntime(t, pool, engine).booted(ctx, 42); err != nil {
		t.Fatalf("boot: %v", err)
	}

	stepWait, mark := wait()
	var opened int
	if err := pool.QueryRow(ctx, `select count(*) from core_live_obligations where core = $1 and issue = $2 and generation = 1 and kind = 'start'
		and subject = $3 and episode = $4`, workflowcore.Name, key, key+"/y/2/tester/agent-wait", mark).Scan(&opened); err != nil {
		t.Fatalf("read the start obligation of y's wait: %v", err)
	}
	if stepWait != string(record.StepWaitAgent) || starts() != 0 || mark <= 0 || opened != 1 {
		t.Fatalf("after the deploy and the boot y's row waits for %q with mark %d, %d starts queued and %d open start obligations of its place at that episode; "+
			"want it held: waiting for its agent, nothing started, its mark naming the one start obligation the core holds open", stepWait, mark, starts(), opened)
	}

	agent := requireCapturedAgentWait(t, pool, key, "y", 2, key+"/y/2/tester/agent-wait", mark)
	requirePositionalCompletionRefused(t, pool, "x-tested", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester, Claim: k, Task: "x",
		Verdict: "pass", Summary: "tested", Commit: "head-x", HandoffRecord: "test-x", HandoffVersion: 1}, engine)

	if stepWait, after := wait(); stepWait != string(record.StepWaitAgent) || after != mark || starts() != 0 {
		t.Fatalf("the positional report left y waiting for %q at %d with %d starts, want its agent wait at %d and no starts", stepWait, after, starts(), mark)
	}
	checkTasksTakeTurnsOnAgent(t, agent)
}
