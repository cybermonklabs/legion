package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	read := dispatch.Issue{Key: childKey, Project: child.Project, Status: "todo", HandedOver: true,
		Labels: []string{dispatch.LegionLabel}, LastSeq: child.LastDispatchSeq + 1}
	event := issueUpdatedEvent(child.Project, childKey, int(read.LastSeq), map[string]any{
		"status": read.Status, "labels": read.Labels, "changed": []string{"status", "labels"},
	}, start.Format(time.RFC3339Nano))
	event["actor"] = map[string]string{"kind": "session", "id": dispatch.DaemonSession(childKey)}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: &outboxDispatch{issue: read, events: []json.RawMessage{raw}},
		handlers: []intake.Handler{engine, admission}, now: func() time.Time { return clock },
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + childKey}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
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

	applyFact(t, pool, "dispatch", "stop-task", intake.TaskStopped{Issue: childKey, Task: "a", By: owner, Generation: 1}, engine, admission)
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
	handover, err := runner.handoverFact(ctx, childKey, record.HandOverStatusWrite(read.Status, child.Status, rootKey, root.Generation), read)
	if err != nil {
		t.Fatalf("read the hand-over's todo from Dispatch history: %v", err)
	}
	applyFact(t, pool, "outbox", "handover:"+childKey, handover, engine, admission)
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
	named, err := record.SuperviseClaimNamed(runner.project, childKey, claim.RoleImplementer, implementer)
	if err != nil {
		t.Fatalf("name the carried implementer's claim: %v", err)
	}
	retained := mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "start", Tree: carried.Tree, Role: claim.RoleImplementer,
		Claim: named, Generation: carried.Generation, Readmission: carried.Readmitted()}, clock)
	enqueueOutbox(t, pool, records, retained)
	var startRow int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload = $2::jsonb`,
		childKey, retained.Payload).Scan(&startRow); err != nil {
		t.Fatalf("read the retained start of the stopped implementer: %v", err)
	}
	lastStart := machine.Claim().LastStartRow

	for range 4 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		clock = clock.Add(5 * time.Minute)
	}
	var pending bool
	if err := pool.QueryRow(ctx, `select exists(select from outbox where id = $1)`, startRow).Scan(&pending); err != nil || pending {
		t.Fatalf("retained start %d still pending = %t, %v; want the outbox to settle it", startRow, pending, err)
	}
	if got := machine.Claim().LastStartRow; got != lastStart {
		t.Fatalf("the stopped implementer's last start moved from %d to %d while settling row %d", lastStart, got, startRow)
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
