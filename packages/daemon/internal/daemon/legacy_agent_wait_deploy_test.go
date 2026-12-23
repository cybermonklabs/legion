package daemon

import (
	"context"
	"math"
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
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// attestationBlockIdentityStamp is the stamp of 20261222161400_attestation_block_identity, which
// adds plan_tasks.block_id and step_starts.block_id with defaults. record's plan writes name them,
// so a fixture that seeds through record below that stamp applies it first, out of order.
const attestationBlockIdentityStamp = 20261222161400

// dismissedReviewsStamp is the stamp of 20261222161500_dismissed_reviews, which adds
// pull_requests.dismissed_review_ids and the review-order columns with defaults. record's pull
// request writes name them, so a fixture that seeds through record below that stamp applies it
// first, out of order.
const dismissedReviewsStamp = 20261222161500

// pullRequestSentReadStamp is the stamp of 20261223191225_pull_request_sent_read, which adds
// pull_requests.sent_read. record's pull request writes name it, so a fixture that seeds through
// record below that stamp applies it first, out of order.
const pullRequestSentReadStamp = 20261223191225

// storeBeforeTheLegacyWaitConversion is a database of its own as a daemon of the release before the
// conversion of legacy waits left it: every embedded migration stamped below
// legacyAgentWaitsMigration, applied as the store applies one (the SQL and its schema_version row in
// one transaction), so 20261217084907_core_agent_wait has marked each wait for an agent 0, and the
// additive block identity, dismissed reviews and sent read migrations (attestationBlockIdentityStamp,
// dismissedReviewsStamp, pullRequestSentReadStamp) the fixture's record writes name. Its Migrate is
// the deploy of this release: it applies what the binary embeds at or above that stamp and has not
// applied, and a release that ships no conversion of legacy waits embeds none there.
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
		// The current record writer needs block_id, the dismissed reviews' columns, sent_read and
		// start_fresh to seed the pre-conversion rows.
		if migration.Version >= legacyAgentWaitsMigration && migration.Version != attestationBlockIdentityStamp &&
			migration.Version != dismissedReviewsStamp && migration.Version != pullRequestSentReadStamp &&
			!strings.HasSuffix(migration.Name, "_start_fresh.up.sql") {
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
