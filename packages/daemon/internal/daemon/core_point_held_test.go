package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planmodel "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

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

func dueUntilPoint(t *testing.T, pool *store.Pool, records *record.Postgres, issue string) {
	t.Helper()
	var episode int64
	if err := pool.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'y'`,
		issue).Scan(&episode); err != nil || episode <= 0 {
		t.Fatalf("read the start obligation of y's wait: episode %d, %v", episode, err)
	}
	subject, due := issue+"/y/1/tester/agent-wait", time.Now().Add(-time.Hour).UTC()
	tag, err := pool.Exec(t.Context(), `update core_obligation_tables t set state = jsonb_set(t.state, '{Table,Entries}', (
		select jsonb_agg(case when e->'ID'->>'Subject' = $1 then e || jsonb_build_object('Until', $2::bigint) else e end order by n)
		from jsonb_array_elements(t.state->'Table'->'Entries') with ordinality as x(e, n)))
		where t.core = 'workflow' and t.project = 'LEGION' and jsonb_typeof(t.state->'Table'->'Entries') = 'array'`, subject, due.UnixMilli())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the start obligation %s a deadline: %d rows, %v", subject, tag.RowsAffected(), err)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.CorePoint{Core: workflowcore.Name, Project: "LEGION", ID: 1_000_000,
		Due: due.UnixMilli(), Obligation: record.ObligationRef{Kind: "start", Subject: subject, Episode: episode}, Point: "until"}, due))
}

func TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure(t *testing.T) {
	t.Parallel()
	t.Run("a due point of an open obligation is delivered", func(t *testing.T) {
		t.Parallel()
		st := storeBeforeTheLegacyWaitConversion(t)
		pool := st.Pool()
		const key = "LEGION-209"
		records := record.NewStore()
		seedLegacyAgentWait(t, pool, key)
		if err := applyLegacyAgentWaits(t, st); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		dueUntilPoint(t, pool, records, key)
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
			Point: "until"}, time.Now().Add(-time.Hour)))
		logged := corePointLane(t, pool, key)
		if !strings.Contains(logged, "outbox row failed") {
			t.Fatalf("the lane of a point no runner of this daemon takes logged %q, want it as a failure: the control", logged)
		}
		if !strings.Contains(logged, workflowcore.Name) {
			t.Errorf("the failure says %q, want it to name the core the point is not the %s core's", logged, workflowcore.Name)
		}
	})
}
