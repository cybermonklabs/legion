package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// seedWaitingPlan seeds key at testing with tasks x and y, each one tester's step of agent k: x
// running at its step, y running there and waiting for k as an earlier release wrote that wait
// (record.StepWaitAgent with no held start of the core's, which the migration 20261218200127 then
// opens with its three points). The plan's third task z needs x and y, so it is the plan's one task
// that no task needs and the issue stands at testing, as the release before this one wrote it.
func seedWaitingPlan(t *testing.T, pool *store.Pool, records *record.Postgres, key string) {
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
	running := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Do x.", State: record.TaskRunning, Place: running},
		{Issue: key, Generation: 1, Task: "y", PlanVersion: 1, BlockText: "Do y.", State: record.TaskRunning, Place: running},
	}
	plannedSteps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
		{Issue: key, Generation: 1, Task: "y", Position: 1, Role: "tester", AgentKey: "k", Type: planmodel.TypeTesting},
	}
	tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.",
		Needs: []string{"x", "y"}, State: record.TaskWaiting})
	plannedSteps = append(plannedSteps, record.PlanStep{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "reviewer",
		Type: planmodel.TypeReview})
	steps := record.NameAgents(nil, []record.KeyName{{Name: "k", AgentKey: "k", Generation: 1}}, nil, plannedSteps)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", HandedOver: true},
			phase.Testing); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, key, 1, "y", record.StepWaitAgent, &waited)
	}); err != nil {
		t.Fatalf("seed %s with y's wait for k as an earlier release wrote it: %v", key, err)
	}
}

// corePointLane runs the core-point lane of issue once through an outbox built as openWorkflow
// builds the daemon's own over a runtime of pool (workflowRuntime.newOutbox, coreRuntime), so the
// lane hands each row to the runtime's own deliverCorePoint. It answers what the outbox logged.
func corePointLane(t *testing.T, pool *store.Pool, issue string) string {
	t.Helper()
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	out := coreRuntime(t, pool, engine).newOutbox(nil, nil, nil, nil, false)
	var logged bytes.Buffer
	out.log = slog.New(slog.NewTextHandler(&logged, nil))
	if drained, _ := out.drain(t.Context(), issue, record.LaneKinds(record.LaneCorePoint)); !drained {
		t.Fatalf("the core-point lane of %s did not drain", issue)
	}
	return logged.String()
}

// duePoints brings every core_point row of issue due an hour ago, as the migration's own points
// come due a bound after the wait began: the row's next_at, which the lane lists by, and the
// point's runner time in its payload, which the runner refuses a point before
// (corerun.ErrPointNotYetDue). It answers how many rows it brought due, so a case whose premise is
// a due point fails where the migration queued none.
func duePoints(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	past := time.Now().Add(-time.Hour).UTC()
	tag, err := pool.Exec(t.Context(), `update outbox set next_at = $3,
		payload = jsonb_set(payload, '{due}', to_jsonb($4::bigint))
		where issue = $1 and kind = $2`, issue, string(record.OutboxKindCorePoint), past, past.UnixMilli())
	if err != nil {
		t.Fatalf("bring the core points of %s due: %v", issue, err)
	}
	return int(tag.RowsAffected())
}

// A due point of an issue's open obligation is delivered, and the outbox logs neither "outbox row
// waits" nor "outbox row failed"; a row of another core, which the runner refuses and nothing of
// the daemon repairs, logs "outbox row failed", naming the core the point is not the workflow
// core's. Both run on the same seed and the same lane. An issue the workflow core held and stepped
// no event of was one held for its plan's tasks that no task needs, a hold this release no longer
// has: store migration 20261223002503_obsolete_holds stops the upgrade at every such plan.
func TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure(t *testing.T) {
	t.Parallel()
	t.Run("a due point of an open obligation is delivered", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		const key = "LEGION-209"
		seedWaitingPlan(t, pool, record.NewStore(), key)
		if _, err := pool.Exec(t.Context(), migrationSQL(t, legacyAgentWaitsMigration)); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if duePoints(t, pool, key) == 0 {
			t.Fatalf("the migration queued no core point of %s: the case's own premise", key)
		}
		logged := corePointLane(t, pool, key)
		if strings.Contains(logged, "outbox row failed") || strings.Contains(logged, "outbox row waits") {
			t.Fatalf("the lane of %s logged %q, want its points delivered with neither line", key, logged)
		}
	})
	t.Run("a point the runner refuses is a failure", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		const key = "LEGION-210"
		records := record.NewStore()
		seedWaitingPlan(t, pool, records, key)
		enqueueOutbox(t, pool, records, mustOutboxRow(t, key, record.CorePoint{Core: "another", Project: "LEGION", ID: 1,
			Due: time.Now().Add(-time.Hour).UnixMilli(), Obligation: record.ObligationRef{Kind: "step", Subject: key + "/x/1/tester", Episode: 1},
			Point: "work"}, time.Now().Add(-time.Hour)))
		logged := corePointLane(t, pool, key)
		if !strings.Contains(logged, "outbox row failed") {
			t.Fatalf("the lane of a point no runner of this daemon takes logged %q, want it as a failure: the control", logged)
		}
		if !strings.Contains(logged, workflowcore.Name) {
			t.Errorf("the failure says %q, want it to name the core the point is not the %s core's", logged, workflowcore.Name)
		}
	})
}
