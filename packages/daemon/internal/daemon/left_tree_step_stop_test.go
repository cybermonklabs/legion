package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestAStoppedStepsRoleStaysStoppedWhenItsIssueLeavesItsTree(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	start := time.Now().UTC().Truncate(time.Second)
	parent := rootKey
	root := record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1}
	child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION",
		Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}
	owner := mustClaimToken(t, rootKey, claim.RoleArchitect)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: childKey, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: owner, GivenAt: start.Add(-time.Hour)}
		task := record.PlanTask{Issue: childKey, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
			State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: childKey, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: childKey, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		for _, seeded := range []record.Issue{root, child} {
			if _, err := seedIssueAt(ctx, tx, records, seeded, seeded.Phase); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the root and its child with its plan: %v", err)
	}
	trees := outboxTreeStore(t, pool, rootKey)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	clock := start
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: childKey, Status: "todo", HandedOver: true, Labels: []string{"legion"}}},
		handlers: []intake.Handler{engine, admission}, now: func() time.Time { return clock },
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + childKey}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		applyFact(t, pool, "dispatch", id, fact, engine, admission)
	}

	implementer := launchedClaim(t, sup, rootKey, childKey, claim.RoleImplementer)
	machine, _ := sup.Machine(implementer)
	stepRun := func() string {
		t.Helper()
		var run string
		if err := pool.QueryRow(ctx, `select run from retained_runs where issue = $1 and task = 'a' and kind = 'step' and place = 1
			order by starts desc limit 1`, childKey).Scan(&run); err != nil {
			t.Fatalf("read the implementer's step run: %v", err)
		}
		return run
	}
	if run := stepRun(); run != string(record.RunOpen) {
		t.Fatalf("the implementer's step run = %q; want it open", run)
	}

	apply("stop-task", intake.TaskStopped{Issue: childKey, Task: "a", By: owner, Generation: 1})
	var stops int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'step_stop'
		and payload->>'tree' = $2 and payload->>'role' = 'implementer' and (payload->>'generation')::int = 1`, childKey, rootKey).Scan(&stops); err != nil || stops != 1 {
		t.Fatalf("the stop queued %d step stops of the implementer in tree %s at generation 1, %v; want one", stops, rootKey, err)
	}
	if run := stepRun(); run != string(record.RunEnded) {
		t.Fatalf("the stopped step's run = %q; want it ended", run)
	}
	var ended int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'step_record' and payload->>'task' = 'a'
		and (payload->>'step')::int = 1 and (payload->>'generation')::int = 1 and payload->>'result' = $2 and payload->>'ended_at' is not null`,
		childKey, string(workflow.ResultStopped)).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("the step records queued %d ends of task a's step 1, stopped, %v; want one", ended, err)
	}

	until := start
	root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		return records.PutHandover(ctx, tx, record.Handover{Issue: childKey, Tree: rootKey, Generation: 1})
	}); err != nil {
		t.Fatalf("finish the root and fence the child's hand-over: %v", err)
	}
	var mu sync.Mutex
	reads := map[string]int{}
	admission.UseTaskReader(func(key string) {
		mu.Lock()
		defer mu.Unlock()
		reads[key]++
	})
	apply("handover:"+childKey, intake.Handover{Issue: childKey, Tree: rootKey, Generation: 1, Seq: 2, TodoMoveSeq: 2})
	var carried *record.Issue
	var stopped claim.Role
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if carried, err = records.Issue(ctx, tx, childKey); err != nil || carried == nil {
			return err
		}
		stopped, err = workflow.StoppedStepRole(ctx, records, tx, *carried, "")
		return err
	}); err != nil || carried == nil || carried.Tree != childKey || carried.Generation != 2 || stopped != claim.RoleImplementer {
		t.Fatalf("the handed-over child = %+v (its stopped step's role %q), %v; want its own tree at generation 2, held for its stopped task", carried, stopped, err)
	}
	mu.Lock()
	asked := reads[childKey]
	mu.Unlock()
	var restarts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'implementer'`, childKey).Scan(&restarts); err != nil || asked == 0 || restarts != 0 {
		t.Fatalf("the hand-over asked for %d reads of the child's tasks and queued %d starts of the stopped step's implementer, %v; want a read and no start: the read of its tasks starts its workers", asked, restarts, err)
	}
	before := machine.Claim().LastStartRow
	var ownStart int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ownStart, err = records.EnqueueID(ctx, tx, mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "start", Tree: childKey,
			Role: claim.RoleImplementer, Generation: 2}, clock))
		return err
	}); err != nil {
		t.Fatalf("queue a start of the stopped step's implementer in the child's own tree at generation 2: %v", err)
	}

	for range 4 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		clock = clock.Add(5 * time.Minute)
	}
	var unrun int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where id = $1`, ownStart).Scan(&unrun); err != nil || unrun != 0 {
		t.Fatalf("the start of the stopped step's implementer, row %d, is still queued (%d rows), %v; want the outbox to have finished it", ownStart, unrun, err)
	}
	if got := machine.Claim().LastStartRow; got != before {
		t.Fatalf("the implementer's last start row = %d, want %d: a start of the role of a stopped task's step reaches no claim", got, before)
	}
	architect := mustClaimToken(t, childKey, claim.RoleArchitect)
	var launched bool
	for _, call := range rt.CallsOf("Spawn") {
		launched = launched || (call.Spec.Claim == architect && call.Spec.Tree == childKey)
	}
	if !launched {
		t.Fatalf("the new tree's architect never launched: the outbox did not run the hand-over's promotion, so this proves nothing of it")
	}
	if got := machine.Claim(); got.State != supervise.StateQueued ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer after the outbox ran = %s on %q (%q); want its process stopped and the claim queued with its session kept",
			got.State, got.Session, got.SessionFile)
	}
	if resumes := resumesOf(rt, implementer); len(resumes) != 0 {
		t.Fatalf("the implementer of the stopped task was resumed %d times (%+v); want none: its task stays stopped", len(resumes), resumes)
	}
}
