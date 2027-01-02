package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestASpentWorkerLaunchBudgetEndsTheWorkerExhaustedAndObligesItsArchitect has the runtime refuse each
// launch of a planner until its launch budget of two is spent. The planner ends exhausted, and its
// issue's architect, not the controller, gets one notice that the planner died with both launches spent.
func TestASpentWorkerLaunchBudgetEndsTheWorkerExhaustedAndObligesItsArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}
	var mu sync.Mutex
	var reported []string
	sup.OnDurableState(func(c supervise.Claim, state supervise.ClaimState) {
		w.claimDurableState(c, state)
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, string(state))
	})
	trees := outboxTreeStore(t, pool, issue.Tree)
	onTheClaimsStore(sup, trees, false)
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("the pane did not start")}, fake.SpawnResult{Err: errors.New("the pane did not start")})

	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token})

	if got := machine.Claim(); string(got.State) != "exhausted" || string(got.FailureCause) != "launch_refused" || got.Budgets.LaunchFailures != 2 {
		t.Fatalf("after two refused launches the planner is %s with the cause %q and %d launch failures, want exhausted with the cause %q after 2",
			got.State, got.FailureCause, got.Budgets.LaunchFailures, "launch_refused")
	}
	mu.Lock()
	ended := append([]string(nil), reported...)
	mu.Unlock()
	if len(ended) == 0 || ended[len(ended)-1] != "exhausted" {
		t.Fatalf("the supervisor reported the durable states %q, want the last to be exhausted", ended)
	}
	rows := spentBudgetNoticeRows(t, pool)
	if len(rows) != 1 || rows[0].Issue != "LEGION-208" || string(rows[0].Kind) != "notice" {
		t.Fatalf("the exhausted planner left the notice rows %+v, want one architect notice of LEGION-208 and no controller notice", rows)
	}
	payload, err := record.DecodeOutboxPayload(rows[0])
	if err != nil {
		t.Fatalf("decode the notice row: %v", err)
	}
	notice, ok := payload.(record.Notice)
	if !ok || string(notice.Kind) != "worker-died" || string(notice.Role) != "planner" || notice.Failure == nil ||
		notice.Failure.Cause != "launch_refused" || notice.Failure.LaunchFailures != (record.FailureBudget{Count: 2, Limit: 2}) ||
		notice.Failure.StartFailure != "the pane did not start" {
		t.Fatalf("the notice of the exhausted planner is %+v with the failure %+v, want a worker-died notice of the planner with the cause %q, 2 of 2 launch failures and the start failure %q",
			payload, notice.Failure, "launch_refused", "the pane did not start")
	}

	published := &outboxPublisher{}
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "in_progress"}}, notices: published, handlers: []intake.Handler{engine},
		log: quietLogger(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	for range 3 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
	var told []string
	for _, p := range published.publishes() {
		if n, ok := p.payload.(record.Notice); ok && string(n.Kind) == "worker-died" {
			told = append(told, p.topic)
		}
	}
	if len(told) != 1 || told[0] != "notifications.role.legion-legion-legion-208-architect" {
		t.Fatalf("the worker-died notice of the exhausted planner went to %q, want once to notifications.role.legion-legion-legion-208-architect", told)
	}
}

func spentBudgetNoticeRows(t *testing.T, pool *store.Pool) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id, kind, issue, payload from outbox where kind in ('notice', 'controller_notice') order by id")
	if err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	var failures []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a notice row: %v", err)
		}
		var kind struct{ Kind string }
		if err := json.Unmarshal(row.Payload, &kind); err != nil {
			t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		if kind.Kind == "held" || kind.Kind == "worker-died" {
			failures = append(failures, row)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	return failures
}
