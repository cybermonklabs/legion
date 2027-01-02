package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

func corePointRuntime(t *testing.T, pool *store.Pool) *workflowRuntime {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	return coreRuntime(t, pool, engine)
}

func corePointLane(t *testing.T, w *workflowRuntime, issue string) string {
	t.Helper()
	out := w.newOutbox(nil, nil, nil, nil, false)
	var logged bytes.Buffer
	out.log = slog.New(slog.NewTextHandler(&logged, nil))
	drainCorePointLane(t, out, issue)
	return logged.String()
}

func drainCorePointLane(t *testing.T, out *outbox, issue string) {
	t.Helper()
	if drained, _ := out.drain(t.Context(), issue, record.LaneKinds(record.LaneCorePoint)); !drained {
		t.Fatalf("the core-point lane of %s did not drain", issue)
	}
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
		w := corePointRuntime(t, pool)
		nativeCorePointReader(t, w, key, nil, nil)
		logged := corePointLane(t, w, key)
		if strings.Contains(logged, "outbox row failed") || strings.Contains(logged, "outbox row waits") ||
			strings.Contains(logged, "the core point owes neither an event nor a task reconciliation") {
			t.Fatalf("the lane of %s logged %q, want its current points delivered, not dropped or retried", key, logged)
		}
		var events int
		if err := pool.QueryRow(t.Context(), `select count(*) from core_events
			where core = $1 and subject = $2 and key = 'point:LEGION:1000000'`, workflowcore.Name, key).Scan(&events); err != nil || events != 1 {
			t.Fatalf("the due point produced %d core events under its key, want 1 (read error %v)", events, err)
		}
	})
	t.Run("a point with no obligation or imported work is dropped", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		const key = "LEGION-210"
		records := record.NewStore()
		seedWaitingPlan(t, pool, records, key)
		due := time.Now().Add(-time.Hour).UTC()
		enqueueOutbox(t, pool, records, mustOutboxRow(t, key, record.CorePoint{Core: workflowcore.Name, Project: "LEGION", ID: 1_000_002,
			Due: due.UnixMilli(), Obligation: record.ObligationRef{Kind: "start", Subject: key + "/missing/1/tester/agent-wait", Episode: 91},
			Point: "until"}, due))
		logged := corePointLane(t, corePointRuntime(t, pool), key)
		if !strings.Contains(logged, "the core point owes neither an event nor a task reconciliation") {
			t.Fatalf("the stale point had no validator drop: %s", logged)
		}
		var applied bool
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from core_events
			where core = $1 and subject = $2 and key = 'point:LEGION:1000002')`, workflowcore.Name, key).Scan(&applied); err != nil || applied {
			t.Fatalf("the stale point produced a core event: %t, %v", applied, err)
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
		logged := corePointLane(t, corePointRuntime(t, pool), key)
		if !strings.Contains(logged, "outbox row failed") {
			t.Fatalf("the lane of a point no runner of this daemon takes logged %q, want it as a failure: the control", logged)
		}
		if !strings.Contains(logged, workflowcore.Name) {
			t.Errorf("the failure says %q, want it to name the core the point is not the %s core's", logged, workflowcore.Name)
		}
	})
}

func TestAnImportedStartPointUsesTheNativeTaskRead(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	ctx := t.Context()
	st := storeBeforeTheLegacyWaitConversion(t)
	pool, records := st.Pool(), record.NewStore()
	seedLegacyAgentWait(t, pool, issue)
	if err := applyLegacyAgentWaits(t, st); err != nil {
		t.Fatal(err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil || stage.ID == "" {
		t.Fatalf("read the migrated import of %s: %+v, %v", issue, stage, err)
	}
	dueUntilPoint(t, pool, records, issue)
	w := corePointRuntime(t, pool)
	var unavailable atomic.Bool
	unavailable.Store(true)
	observed := make(chan dispatch.WorkflowSnapshot, 1)
	nativeCorePointReader(t, w, issue, &unavailable, observed)
	out := w.newOutbox(nil, nil, nil, nil, false)

	out.drain(ctx, issue, record.LaneKinds(record.LaneCorePoint))
	var retryAt time.Time
	var attempts int
	if err := pool.QueryRow(ctx, `select next_at, attempts from outbox where issue = $1 and kind = $2 and payload->>'id' = '1000000'`,
		issue, record.OutboxKindCorePoint).Scan(&retryAt, &attempts); err != nil || attempts != 1 {
		t.Fatalf("read the retry of the same start point: %d failed attempts, %v", attempts, err)
	}
	var recorded bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from core_events where core = $1 and subject = $2 and key = $3)`,
		workflowcore.Name, issue, "point:LEGION:1000000").Scan(&recorded); err != nil || !recorded {
		t.Fatalf("the migrated start point was not recorded: %t, %v", recorded, err)
	}

	unavailable.Store(false)
	out.coreNow = func() time.Time { return retryAt.Add(time.Millisecond) }
	drainCorePointLane(t, out, issue)
	var queued bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2 and payload->>'id' = '1000000')`,
		issue, record.OutboxKindCorePoint).Scan(&queued); err != nil || queued {
		t.Fatalf("the recovered start point still has an outbox row: %t, %v", queued, err)
	}

	select {
	case snapshot := <-observed:
		if snapshot.Issue != issue || snapshot.Revision != 9 {
			t.Fatalf("the retained point read %+v, want the native workflow of %s at revision 9", snapshot, issue)
		}
	default:
		t.Fatal("the retained start point drained without reading the native task workflow")
	}
}

func nativeCorePointReader(t *testing.T, w *workflowRuntime, issue string, unavailable *atomic.Bool, observed chan<- dispatch.WorkflowSnapshot) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+issue+"/workflow" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if unavailable != nil && unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 9})
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
		if observed != nil {
			observed <- snapshot
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	w.dispatch, w.taskIssues = client, queue
}
