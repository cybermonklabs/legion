package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAnEarlierGenerationsSuperviseRowNeverActsOnTheNextGeneration(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing},
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("put slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", root.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: root.Key, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateExhausted {
		t.Fatalf("implementer = %s, want exhausted", got)
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	handlers := []intake.Handler{engine, admission}
	client := &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}}
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch:  client, notices: &outboxPublisher{}, handlers: handlers, log: quietLogger(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}

	for _, observed := range []intake.DispatchIssue{
		{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", StatusChanged: true, Title: root.Title, Rank: "U"},
		{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: root.Title, Rank: "U", HandedOver: true},
	} {
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-"+observed.Status, observed, handlers...); err != nil {
			t.Fatalf("%s: %v", observed.Status, err)
		}
	}
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer, Task: "Continue. Phase: implementing.", Generation: 2,
		Readmission: &record.Readmission{Issue: root.Key, Seq: 7}}, time.Now())
	start.ID = 9001
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start the implementer in generation 2: %v", err)
	}
	relaunched := machine.Claim()
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: relaunched.Generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: relaunched.Generation, Session: "ses-impl"}); err != nil {
		t.Fatalf("ready: %v", err)
	}

	for range 2 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the generation-1 linger rows: %v", err)
		}
	}
	if got := machine.Claim().State; got != supervise.StateReady {
		t.Fatalf("generation 2's implementer is %s after generation 1's linger rows ran, want ready", got)
	}
	if left := unfinishedSuperviseRows(t, pool); left != 0 {
		t.Fatalf("unfinished supervise rows = %d, want generation 1's finished without acting", left)
	}
}

func TestSuspendingAClaimThatRunsNothingIsDone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "U"})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateExhausted {
		t.Fatalf("implementer = %s, want exhausted", got)
	}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	suspend := mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "end_session", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1}, time.Now())
	if err := runner.execute(ctx, suspend); err != nil {
		t.Fatalf("suspend a failed claim = %v, want done", err)
	}
	if got := machine.Claim().State; got != supervise.StateExhausted {
		t.Fatalf("implementer = %s after the suspend, want still exhausted", got)
	}
}

func TestAPhaseCompletionLeavesTheWorkerResidentUntilItsIssueCloses(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	holdSlot(t, pool, issue.Key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(planner, conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: planner, Generation: generation},
		supervise.RequestRegister{Claim: planner, Generation: generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl", CapabilityHash: []byte("planner-capability")},
		supervise.RequestReady{Claim: planner, Generation: generation, Session: "ses-plan"},
		supervise.RequestDeliver{Claim: planner, Task: "Continue Workflow. Issue: LEGION-208. Phase: planning.", Phase: phase.Planning, Generation: 1},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
		t.Fatalf("start the planning turn: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	clock := time.Now()
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "in_progress"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	run := func(what string) {
		t.Helper()
		clock = clock.Add(time.Hour)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run %s: %v", what, err)
		}
	}
	currentPhase := func() phase.Phase {
		t.Helper()
		var got phase.Phase
		if err := pool.QueryRow(ctx, "select phase from issues where key = $1", issue.Key).Scan(&got); err != nil {
			t.Fatalf("read the issue's phase: %v", err)
		}
		return got
	}
	stops := func() (suspends, releases, launches int) {
		t.Helper()
		for _, call := range rt.Calls() {
			switch {
			case call.Method == "Stop" && call.Locator.Claim == planner:
				suspends++
			case call.Method == "Release" && call.Locator.Claim == planner:
				releases++
			case (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == planner:
				launches++
			}
		}
		return suspends, releases, launches
	}
	before := machine.Claim()
	if before.State != supervise.StateWorking || before.Locator == nil || len(before.CapabilityHash) == 0 {
		t.Fatalf("the planner before its completion is %+v, want working on a live process with its capability", before)
	}

	if result, err := complete(t, ctx, pool, "handoff:planner:planning", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RolePlanner, Claim: planner, HandoffRecord: "plan-1", HandoffVersion: 1},
		engine); err != nil || result.Refusal != nil {
		t.Fatalf("complete planning = %+v, %v", result.Refusal, err)
	}
	var queuedStops int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where kind = 'supervise' and payload->>'op' <> 'start'").Scan(&queuedStops); err != nil {
		t.Fatalf("count the queued stops: %v", err)
	}
	if queuedStops != 0 {
		t.Fatalf("the completion queued %d stops, want none: the planner's assignment ends, not its process", queuedStops)
	}
	run("the transition's effects")
	implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, started := sup.Machine(implementer); !started || currentPhase() != phase.Implementing {
		t.Fatalf("after the completion the issue is in %s with the implementer started %t, want implementing with the implementer started", currentPhase(), started)
	}
	if got := machine.Claim().State; got != supervise.StateWorking {
		t.Fatalf("while its turn still runs the planner is %s, want working", got)
	}

	endTurn(ctx, t, machine, planner)
	run("the rows due after the turn")
	after := machine.Claim()
	if after.State != supervise.StateIdle || after.Generation != before.Generation || after.Session != before.Session || after.SessionFile != before.SessionFile ||
		after.Locator == nil || *after.Locator != *before.Locator || !bytes.Equal(after.CapabilityHash, before.CapabilityHash) || after.Pending != nil {
		t.Fatalf("phase completion ended or replaced the resident planner: before %+v, after %+v", before, after)
	}
	if suspends, releases, launches := stops(); suspends != 0 || releases != 0 || launches != 1 {
		t.Fatalf("the runtime suspended the planner %d times, released it %d times and launched it %d times, want once launched and never stopped", suspends, releases, launches)
	}

	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
		t.Fatalf("answer the Envoy question: %v", err)
	}
	endTurn(ctx, t, machine, planner)
	const question = "Why does the plan keep the old API?"
	prompted := len(conn.Prompts())
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: planner, Task: question}); err != nil {
		t.Fatalf("deliver the architect's question: %v", err)
	}
	testwait.Eventually(t, "the architect's question to reach the planner", func() bool { return len(conn.Prompts()) > prompted })
	if sent := conn.Prompts()[prompted]; sent.Message != question {
		t.Fatalf("the planner was sent %q, want the architect's question", sent.Message)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: planner, DeliveryID: machine.Claim().Pending.ID}); err != nil {
		t.Fatalf("answer the architect's question: %v", err)
	}
	endTurn(ctx, t, machine, planner)
	result, err := complete(t, ctx, pool, "handoff:planner:after", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RolePlanner, Claim: planner, HandoffRecord: "plan-2", HandoffVersion: 2},
		engine)
	if err != nil || result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("the finished planner's later completion = %+v, %v; want HANDOFF_NOT_CURRENT_PHASE", result.Refusal, err)
	}
	run("the rows due after the questions")
	answered := machine.Claim()
	if answered.State != supervise.StateIdle || answered.Generation != before.Generation || answered.Session != before.Session ||
		answered.Locator == nil || *answered.Locator != *before.Locator || answered.Pending != nil {
		t.Fatalf("after answering, the planner is %+v; want it idle on the same process and session, holding nothing", answered)
	}
	if got := currentPhase(); got != phase.Implementing {
		t.Fatalf("after the planner answered, the issue is in %s, want implementing", got)
	}
	if suspends, releases, launches := stops(); suspends != 0 || releases != 0 || launches != 1 {
		t.Fatalf("answering suspended the planner %d times, released it %d times and launched it %d times, want once launched and never stopped", suspends, releases, launches)
	}

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed", Status: "done", Title: issue.Title, Rank: "U"}, engine); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	run("the close's suspends")
	closed := machine.Claim()
	if suspends, _, _ := stops(); closed.State != supervise.StateQueued || closed.Session != before.Session || closed.SessionFile != before.SessionFile || suspends != 1 {
		t.Fatalf("after the close the planner is %+v with %d suspensions, want suspended once with its session kept", closed, suspends)
	}
}

func TestAnIssuesCloseCutsTheWorkersTurn(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(planner, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: planner, Generation: generation},
		supervise.RequestRegister{Claim: planner, Generation: generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl"},
		supervise.RequestReady{Claim: planner, Generation: generation, Session: "ses-plan"},
		supervise.RequestDeliver{Claim: planner, Task: "Continue Workflow. Issue: LEGION-208. Phase: planning.", Phase: phase.Planning, Generation: 1},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
		t.Fatalf("start the planning turn: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	clock := time.Now()
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "done"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	suspendRow := func() (rows, attempts int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "select count(*), coalesce(max(attempts), 0) from outbox where kind = 'supervise' and payload->>'op' = 'end_session' and payload->>'role' = 'planner'").
			Scan(&rows, &attempts); err != nil {
			t.Fatalf("read the planner's end_session rows: %v", err)
		}
		return rows, attempts
	}

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed", Status: "done", Title: issue.Title, Rank: "U"}, engine); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	clock = clock.Add(time.Second)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the close's end_session rows: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Session != "ses-plan" || got.SessionFile != "/tmp/plan.jsonl" || !got.EndedWork.Turn || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("after the close's end_session the planner is %s on %q with ended work %+v and %d stops, want queued at once with its session kept, its turn cut and one stop",
			got.State, got.Session, got.EndedWork, len(rt.CallsOf("Stop")))
	}
	if rows, _ := suspendRow(); rows != 0 {
		t.Fatalf("after the cut the planner's end_session rows left = %d, want the row finished", rows)
	}
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		closed, err := records.Issue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if closed == nil || closed.Phase != phase.Done || closed.OwnState != record.IssueDone || closed.LingerUntil == nil {
			t.Errorf("the issue after the cut is %+v, want its close to stand: phase and own state done, its tree lingering", closed)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestABackwardMoveStartsTheImplementerWhileTheTesterIsStillInItsTurn(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	holdSlot(t, pool, issue.Key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1",
			HeadUpdatedAt: time.Now(), Failing: []string{}, CheckRuns: []record.AttemptRun{}})
	}); err != nil {
		t.Fatalf("seed the pull request: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	boot := func(role claim.Role, task string, p phase.Phase) (*supervise.Machine, *fake.Conn) {
		t.Helper()
		token, err := claim.NewToken("legion", issue.Key, role)
		if err != nil {
			t.Fatal(err)
		}
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: role, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		conn := fake.NewConn()
		sup.deps.Conns.(*fake.Conns).Register(token, conn)
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatalf("spawn the %s: %v", role, err)
		}
		generation := machine.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl", CapabilityHash: []byte(role)},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-" + string(role)},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("boot the %s: handle %T: %v", role, ev, err)
			}
		}
		if task != "" {
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: task, Phase: p, Generation: 1}); err != nil {
				t.Fatalf("deliver the %s's task: %v", role, err)
			}
			testwait.Returns(t, "the "+string(role)+"'s machine's decisions in flight to end", machine.Wait)
			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start the %s's turn: %v", role, err)
			}
		}
		return machine, conn
	}
	implementer, implementerConn := boot(claim.RoleImplementer, "", "")
	tester, _ := boot(claim.RoleTester, "Continue Workflow. Issue: LEGION-208. Phase: testing.", phase.Testing)
	before := tester.Claim()
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	clock := time.Now()
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "testing"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	run := func(what string) {
		t.Helper()
		clock = clock.Add(time.Hour)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run %s: %v", what, err)
		}
		testwait.Returns(t, "the implementer's machine's decisions in flight to end", implementer.Wait)
	}
	const reason = "the fix does not cover the empty list"
	moveBackTasks := func() int {
		t.Helper()
		count := 0
		for _, prompt := range implementerConn.Prompts() {
			if strings.Contains(prompt.Message, "Phase: implementing.") && strings.Contains(prompt.Message, reason) {
				count++
			}
		}
		return count
	}

	if result, err := intake.ApplyFact(ctx, pool, "api", "move-back", intake.BackwardMove{Issue: issue.Key, Requester: claim.RoleTester,
		To: phase.Implementing, Reason: reason}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the tester's move back = %+v, %v", result, err)
	}
	run("the send-back's effects")
	testwait.Eventually(t, "the implementer to be handed its task of the move back", func() bool { return moveBackTasks() == 1 })
	during := tester.Claim()
	if during.State != supervise.StateWorking {
		t.Fatalf("while the implementer started the tester is %s, want working: its turn is its own", during.State)
	}

	endTurn(ctx, t, tester, before.Token)
	run("the rows due after the tester's turn ends")
	after := tester.Claim()
	if after.State != supervise.StateIdle || after.Generation != before.Generation || after.Session != before.Session || after.Locator == nil ||
		*after.Locator != *before.Locator || !bytes.Equal(after.CapabilityHash, before.CapabilityHash) {
		t.Fatalf("after the send-back the tester is %+v, want idle on its launch, session and capability", after)
	}
	if moveBackTasks() != 1 {
		t.Fatalf("the implementer was handed %d tasks of the move back, want the one the start delivered", moveBackTasks())
	}
	for _, method := range []string{"Stop", "Release"} {
		for _, call := range rt.CallsOf(method) {
			if call.Locator.Claim == before.Token {
				t.Fatalf("the runtime was asked to %s the tester: %+v", method, call)
			}
		}
	}
}

func TestAFinishedWorkerThatDiesIsRelaunchedAndItsFailureHoldsNothing(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RolePlanner, Claim: "planner", HandoffRecord: "plan-1", HandoffVersion: 1})
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, jsonLogger(&logs), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}).claimDurableState)
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(planner, conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}
	boot := func() {
		t.Helper()
		generation := machine.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: planner, Generation: generation},
			supervise.RequestRegister{Claim: planner, Generation: generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl", CapabilityHash: []byte("planner-capability")},
			supervise.RequestReady{Claim: planner, Generation: generation, Session: "ses-plan"},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("boot the planner: handle %T: %v", ev, err)
			}
		}
	}
	die := func() error {
		t.Helper()
		return machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	}
	boot()
	launched := machine.Claim()

	if err := die(); err != nil {
		t.Fatalf("the planner's process dies: %v", err)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != "/tmp/plan.jsonl" {
		t.Fatalf("after its death the planner was resumed %+v, want once from its session file", resumes)
	}
	boot()
	relaunched := machine.Claim()
	if relaunched.State != supervise.StateReady || relaunched.Session != "ses-plan" || relaunched.Generation == launched.Generation || relaunched.Pending != nil || len(conn.Prompts()) != 0 {
		t.Fatalf("the relaunched planner is %+v with %d prompts, want ready on its session in a new launch, handed nothing", relaunched, len(conn.Prompts()))
	}

	rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")}, fake.SpawnResult{Err: errors.New("the pod did not start")})
	if err := die(); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	failed := machine.Claim()
	if failed.State != supervise.StateExhausted {
		t.Fatalf("after its relaunches ran out the planner is %s, want exhausted", failed.State)
	}
	if failed.LastDeathCause == "" || failed.LastStartFailure == "" {
		t.Fatalf("the failed planner recorded death %q and start failure %q; want both, since its claim is where they can be read",
			failed.LastDeathCause, failed.LastStartFailure)
	}
	wantFailureOnlyLogged(t, pool, &logs, claim.RolePlanner, supervise.CauseDied)
	var current phase.Phase
	var held bool
	if err := pool.QueryRow(ctx, "select phase, held_from is not null from issues where key = $1", issue.Key).Scan(&current, &held); err != nil {
		t.Fatal(err)
	}
	if current != phase.Implementing || held {
		t.Fatalf("after the finished planner failed the issue is in %s, held %t; want implementing and not held", current, held)
	}
}

// wantFailureOnlyLogged waits until the engine applied the failure of a claim that holds nothing, and wants a log
// line of it and no notice to anyone.
func wantFailureOnlyLogged(t *testing.T, pool *store.Pool, logs *syncBuffer, role claim.Role, cause supervise.FailureCause) {
	t.Helper()
	const line = "workflow: a claim that does not work the issue's phase failed; nothing is held"
	testwait.Eventually(t, "the failure of the finished "+string(role)+" to be applied", func() bool {
		return len(loggedMessages(t, logs.String(), line)) > 0
	})
	if said := loggedMessages(t, logs.String(), line); len(said) != 1 || said[0]["role"] != string(role) || said[0]["cause"] != string(cause) {
		t.Fatalf("the log says %v, want one line of the %s's failure for %s", said, role, cause)
	}
	var notices int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind in ('notice', 'controller_notice')").Scan(&notices); err != nil {
		t.Fatalf("count the notice rows: %v", err)
	}
	if notices != 0 {
		t.Fatalf("the failure of a claim that holds nothing queued %d notices, want none", notices)
	}
}

func unfinishedSuperviseRows(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = 'supervise'").Scan(&rows); err != nil {
		t.Fatalf("count supervise rows: %v", err)
	}
	return rows
}

func TestAReadmittedTreeKeepsItsOpenPullRequest(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	const key, artifact = "LEGION-208", "0b6f7c1e-4d5a-4f0e-9f59-2b1c3d4e5f60"
	approved := 1
	root := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key, Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 86, Branch: "legion/" + key, HeadSHA: "sha-1",
			HeadUpdatedAt: time.Now(), Failing: []string{}, CheckRuns: []record.AttemptRun{}, CheckedHead: "sha-1"})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	for _, step := range []struct {
		id   string
		fact intake.Fact
	}{
		{"backlog", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", StatusChanged: true, Title: root.Title, Rank: "U"}},
		{"todo", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: root.Title, Rank: "U", HandedOver: true}},
		{"gate", intake.GateRegistered{Issue: key, ArtifactID: artifact, Version: 2}},
		{"approve", intake.DispatchArtifact{Key: key, ArtifactID: artifact, Kind: intake.DispatchArtifactApproved, Version: 2, Actor: dispatch.Actor{Kind: "user", ID: "alice"}}},
		{"first phase", nil},
		{"plan", intake.HandoffComplete{Generation: 2, Issue: key, Role: claim.RolePlanner, Claim: mustClaimToken(t, key, claim.RolePlanner), Summary: "plan", HandoffRecord: "plan-1", HandoffVersion: 1}},
		{"implement", intake.HandoffComplete{Generation: 2, Issue: key, Role: claim.RoleImplementer, Claim: mustClaimToken(t, key, claim.RoleImplementer), Summary: "impl", Commit: "impl-1", HandoffRecord: "implement-1", HandoffVersion: 1}},
	} {
		if step.fact == nil {
			startFirstPhaseOf(t, pool, engine, key)
			continue
		}
		if completion, ok := step.fact.(intake.HandoffComplete); ok {
			applyCompletion(t, pool, step.id, completion, engine, admission)
			continue
		}
		applyFact(t, pool, "test", step.id, step.fact, engine, admission)
	}
	var current phase.Phase
	var generation uint64
	if err := pool.QueryRow(ctx, "select phase, generation from issues where key = $1", key).Scan(&current, &generation); err != nil {
		t.Fatal(err)
	}
	if current != phase.Testing || generation != 2 {
		t.Fatalf("generation %d is in %s after its implementer completed, want generation 2 in testing on the open pull request #86", generation, current)
	}
	var checkedHead string
	if err := pool.QueryRow(ctx, "select checked_head from pull_requests where issue = $1 and number = 86", key).Scan(&checkedHead); err != nil {
		t.Fatalf("read the kept pull request: %v", err)
	}
	if checkedHead != "" {
		t.Fatalf("kept pull request checked head = %q, want generation 1's reading cleared", checkedHead)
	}
}

func TestAChildAHumanMovesOutOfTheWorkflowStopsAndKeepsTheHumansStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	parent := "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "child", Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V", LastDispatchSeq: 1})
	openTree(t, pool, "LEGION", "LEGION-208")
	holdSlot(t, pool, "LEGION-208", "LEGION-209")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "acme/widgets", Number: 90, Branch: "legion/LEGION-209", HeadSHA: "sha",
			HeadUpdatedAt: time.Now(), Failing: []string{}, CheckRuns: []record.AttemptRun{}})
	}); err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "child-backlog", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: "child", Parent: parent, Rank: "V"}, engine, admission); err != nil {
		t.Fatal(err)
	}
	var suspends int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where kind = 'supervise' and issue = 'LEGION-209' and payload->>'op' = 'end_session'").Scan(&suspends); err != nil {
		t.Fatal(err)
	}
	if suspends != len(claim.Roles) {
		t.Fatalf("suspend rows for the backlogged child = %d, want one per role (%d)", suspends, len(claim.Roles))
	}
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatal(err)
	}
	if _, err := complete(t, ctx, pool, "tester-pass", intake.HandoffComplete{Generation: 1, Issue: "LEGION-209", Role: claim.RoleTester, Claim: mustClaimToken(t, "LEGION-209", claim.RoleTester), Summary: "pass", Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1},
		engine, admission); err != nil {
		t.Fatal(err)
	}
	var childPhase phase.Phase
	if err := pool.QueryRow(ctx, "select phase from issues where key = 'LEGION-209'").Scan(&childPhase); err != nil {
		t.Fatal(err)
	}
	if childPhase != phase.Done {
		t.Fatalf("backlogged child phase = %s after its tester's completion, want parked in done", childPhase)
	}
	rows, err := pool.Query(ctx, "select id, kind, issue, payload from outbox where kind = 'dispatch_status' order by id")
	if err != nil {
		t.Fatal(err)
	}
	var statusRows []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		statusRows = append(statusRows, row)
	}
	rows.Close()
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-209", Status: "backlog"}}
	runner := &outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	for _, row := range statusRows {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if len(client.statuses) > 0 {
		t.Fatalf("the daemon wrote %v over a child a human moved to backlog", client.statuses)
	}
}

func TestASameRoleBackwardMoveNeverStopsTheWorkerInItsNewPhase(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Retro, Generation: 1, Status: "retro", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	holdSlot(t, pool, issue.Key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "claim"})
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	clock := time.Now()
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "retro"}}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine},
		log: quietLogger(), now: func() time.Time { return clock },
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	takeTask := func() {
		t.Helper()
		machine, _ := sup.Machine(token)
		testwait.Returns(t, "the worker's sends", machine.Wait)
		if p := machine.Claim().Pending; p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() {
			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: p.ID}); err != nil {
				t.Fatalf("start the turn: %v", err)
			}
		}
	}
	boot := func() {
		t.Helper()
		machine, _ := sup.Machine(token)
		generation := machine.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
	}

	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Retro, Task: "Continue Workflow. Issue: LEGION-208. Phase: retro."}, clock)); err != nil {
		t.Fatalf("start the implementer's retro: %v", err)
	}
	boot()
	takeTask()
	machine, _ := sup.Machine(token)
	if got := machine.Claim().State; got != supervise.StateWorking {
		t.Fatalf("implementer = %s, want working on its retro", got)
	}

	rt.FailStop(errors.New("the pane did not stop"))
	if _, err := intake.ApplyFact(ctx, pool, "api", "retro-back", intake.BackwardMove{Issue: issue.Key, Requester: claim.RoleImplementer, To: phase.Implementing, Reason: "rework"}, engine); err != nil {
		t.Fatalf("move back to implementing: %v", err)
	}
	run := func() {
		t.Helper()
		clock = clock.Add(10 * time.Minute)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		takeTask()
	}
	run()
	endTurn(ctx, t, machine, token)
	run()

	rt.FailStop(nil)
	run()
	if state := machine.Claim().State; state == supervise.StateLaunching {
		boot()
		takeTask()
	}
	run()

	if left := unfinishedSuperviseRows(t, pool); left != 0 {
		t.Fatalf("unfinished supervise rows = %d, want every row run to its end", left)
	}
	final := machine.Claim()
	if final.State == supervise.StateQueued || final.Pending == nil || final.Pending.Phase != phase.Implementing {
		t.Fatalf("implementer = %s holding %+v in implementing, want it running with the implementing task: a suspended worker holding no task is never resumed", final.State, final.Pending)
	}
}

func TestAStopSupersededByANewerStartNeverActs(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 2, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-plan"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	now := time.Now().UTC()
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), project: "legion", log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	rt.FailStop(errors.New("the pane will not stop"))
	stop := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "end_session", Tree: issue.Tree, Role: claim.RolePlanner, Generation: 2}, now)
	stop.ID = 41
	if err := runner.execute(ctx, stop); err == nil {
		t.Fatal("the stop's first attempt succeeded, want the runtime's refusal")
	}
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Generation: 2, Phase: phase.Planning, Task: "plan it again"}, now)
	start.ID = stop.ID + 1
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the new run's start: %v", err)
	}

	rt.FailStop(nil)
	if err := runner.execute(ctx, stop); err != nil {
		t.Fatalf("the retried stop = %v, want it finished as superseded", err)
	}

	if got := machine.Claim().State; got == supervise.StateQueued {
		t.Error("the superseded stop suspended the run that replaced it")
	}
	if p := machine.Claim().Pending; p == nil || p.Task != "plan it again" {
		t.Fatalf("pending after the retried stop = %+v, want the new run's task kept", p)
	}
	if suspends, releases := len(rt.CallsOf("Stop")), len(rt.CallsOf("Release")); suspends != 1 || releases != 0 {
		t.Errorf("Stop calls = %d and Release calls = %d, want the one refused Stop attempt and no release", suspends, releases)
	}

	if spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")); spawns != 1 || resumes != 0 {
		t.Fatalf("spawns=%d resumes=%d, want the pane launched before the re-entry still serving", spawns, resumes)
	}
	if pending := machine.Claim().Pending; pending.Generation != 2 {
		t.Fatalf("the task being served names generation %d, want the new run's 2", pending.Generation)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: machine.Claim().Pending.ID}); err != nil {
		t.Fatalf("start the new task's turn: %v", err)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.ConfirmedAt.IsZero() || pending.Generation != 2 {
		t.Fatalf("the confirmed delivery is %+v, want the new run's task: a completion now is generation 2's", pending)
	}
}

func TestARootLeavingTheWorkflowSuspendsEveryWorkerOfItsTree(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	ready := func(issue string) *supervise.Machine {
		t.Helper()
		token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatal(err)
		}
		generation := machine.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-" + issue, SessionFile: "/tmp/" + issue + ".jsonl"},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-" + issue},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		return machine
	}
	rootWorker, childWorker := ready(root.Key), ready(child.Key)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), project: "legion", log: quietLogger(), now: time.Now,
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "backlog"}}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-backlog", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", Title: root.Title, Rank: "U"}, engine); err != nil {
		t.Fatalf("backlog: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := childWorker.Claim().State; got != supervise.StateQueued {
		t.Errorf("child implementer = %s after its root moved to backlog, want suspended", got)
	}
	if got := rootWorker.Claim().State; got != supervise.StateQueued {
		t.Errorf("root implementer = %s after its root moved to backlog, want suspended", got)
	}
}

func TestABacklogMoveCutsTheTurnOfEachWorkerItStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    string
		movesRoot bool
		person    bool
	}{
		{name: "the root moves to backlog", status: "backlog", movesRoot: true},
		{name: "the child moves to backlog", status: "backlog"},
		{name: "the child moves to icebox", status: "icebox"},
		{name: "a person stops the root", status: "backlog", movesRoot: true, person: true},
		{name: "a person stops the child", status: "backlog", person: true},
	} {
		movesRoot := tc.movesRoot
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
			parent := root.Key
			child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
			putOutboxIssue(t, pool, records, root)
			putOutboxIssue(t, pool, records, child)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
			}); err != nil {
				t.Fatal(err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			inTurn := func(issue string) (claim.Token, *supervise.Machine) {
				t.Helper()
				token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
				if err != nil {
					t.Fatal(err)
				}
				machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued})
				if err != nil {
					t.Fatal(err)
				}
				sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
				if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
					t.Fatal(err)
				}
				generation := machine.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: generation},
					supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-" + issue, SessionFile: "/tmp/" + issue + ".jsonl"},
					supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-" + issue},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("handle %T: %v", ev, err)
					}
				}
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
					t.Fatalf("start the turn of %s's implementer: %v", issue, err)
				}
				if got := machine.Claim().State; got != supervise.StateWorking {
					t.Fatalf("%s's implementer is %s before the move, want working", issue, got)
				}
				return token, machine
			}
			rootToken, rootWorker := inTurn(root.Key)
			childToken, childWorker := inTurn(child.Key)
			var staleStart int64
			if movesRoot {
				row, err := record.NewOutboxRow(child.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
					Generation: child.Generation}, time.Now().Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					staleStart, err = records.EnqueueID(ctx, tx, row)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			moved := intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: tc.status, Title: root.Title, Rank: "U"}
			if !movesRoot {
				moved = intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: tc.status, Title: child.Title, Parent: parent, Rank: "U"}
			}
			if tc.person {
				moved.PersonActor, moved.StatusChanged = "smoke", true
			}
			engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), project: "legion", log: quietLogger(), now: time.Now,
				dispatch: &outboxDispatch{issue: dispatch.Issue{Key: moved.Key, Status: tc.status}}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-backlog", moved, engine); err != nil {
				t.Fatalf("backlog: %v", err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the backlog's end_session rows: %v", err)
			}

			stopped := map[claim.Token]*supervise.Machine{childToken: childWorker}
			if movesRoot {
				stopped[rootToken] = rootWorker
			} else if got := rootWorker.Claim().State; got != supervise.StateWorking {
				t.Fatalf("the root's implementer is %s after its child moved to backlog, want its turn kept", got)
			}
			for token, machine := range stopped {
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				got := machine.Claim()
				if got.State != supervise.StateQueued || got.Locator != nil || got.Session != "ses-"+got.Issue || !got.EndedWork.Turn {
					t.Fatalf("%s after the backlog's end is %s on %q with process %+v and ended work %+v, want queued at once with its session kept, no process and its turn cut",
						token, got.State, got.Session, got.Locator, got.EndedWork)
				}
				stops, releases := 0, 0
				for _, call := range rt.CallsOf("Stop") {
					if call.Locator.Claim == token {
						stops++
					}
				}
				for _, call := range rt.CallsOf("Release") {
					if call.Released.Claim == token {
						releases++
					}
				}
				if stops != 0 || releases != 1 {
					t.Fatalf("%s's runtime calls: Stop=%d Release=%d, want Stop=0 Release=1", token, stops, releases)
				}
			}
			if !movesRoot {
				return
			}
			kept := childWorker.Claim()
			called := len(rt.Calls())
			if tag, err := pool.Exec(ctx, `update outbox set next_at = now() where id = $1`, staleStart); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("bring the child's start queued before its parent's move due: %d rows, %v; want the one queued row", tag.RowsAffected(), err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the child's start queued before its parent's move: %v", err)
			}
			var queued int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where id = $1`, staleStart).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if launches := launchesSince(rt, childToken, called); len(launches) != 0 || queued != 0 {
				t.Fatalf("the child's start queued before its parent's move launched %+v and left %d rows, want it refused with no launch", launches, queued)
			}
			after, issue := childWorker.Claim(), readIssue(t, pool, child.Key)
			if after.State != supervise.StateQueued || after.Session != kept.Session || after.SessionFile != kept.SessionFile || issue.Generation != child.Generation {
				t.Fatalf("the child after its refused start is %s on %q (%q) at generation %d, want it queued on its kept session %q (%q) at generation %d",
					after.State, after.Session, after.SessionFile, issue.Generation, kept.Session, kept.SessionFile, child.Generation)
			}
		})
	}
}

type heldShutdown struct {
	*fake.Runtime
	entered chan claim.Token
	let     chan struct{}
}

func newHeldShutdown(rt *fake.Runtime) *heldShutdown {
	return &heldShutdown{Runtime: rt, entered: make(chan claim.Token, 16), let: make(chan struct{})}
}

func (r *heldShutdown) Stop(ctx context.Context, loc runtime.Locator) error {
	r.entered <- loc.Claim
	<-r.let
	return r.Runtime.Stop(ctx, loc)
}

func (r *heldShutdown) Release(ctx context.Context, known runtime.Known) error {
	r.entered <- known.Claim
	<-r.let
	return r.Runtime.Release(ctx, known)
}

func (r *heldShutdown) first(t *testing.T, ran <-chan error) claim.Token {
	t.Helper()
	select {
	case got := <-r.entered:
		return got
	case err := <-ran:
		t.Fatalf("the outbox run ended (%v) with no shutdown reaching the launcher", err)
	case <-testwait.Context(t).Done():
		t.Fatal("no shutdown reached the launcher")
	}
	return ""
}

func shutdownsOf(rt *fake.Runtime, token claim.Token) int {
	shutdowns := 0
	for _, call := range rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			shutdowns++
		}
	}
	for _, call := range rt.CallsOf("Release") {
		if call.Released.Claim == token {
			shutdowns++
		}
	}
	return shutdowns
}

func superviseRowsNamed(t *testing.T, pool *store.Pool, issue string, op record.SuperviseOp, role claim.Role) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = $2 and payload->>'role' = $3 order by id`, issue, string(op), string(role))
	if err != nil {
		t.Fatalf("read the %s rows of %s: %v", op, issue, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var got record.OutboxRow
		err := row.Scan(&got.ID, &got.Kind, &got.Issue, &got.Payload)
		return got, err
	})
	if err != nil {
		t.Fatalf("read the %s rows of %s: %v", op, issue, err)
	}
	return found
}

type issueStop struct {
	by, actor string
	seq       int64
}

func issueStopOf(t *testing.T, pool *store.Pool, issue string) issueStop {
	t.Helper()
	var stop issueStop
	if err := pool.QueryRow(context.Background(), `select stopped_by, stop_actor, stop_seq from issues where key = $1`, issue).
		Scan(&stop.by, &stop.actor, &stop.seq); err != nil {
		t.Fatalf("read the stop of %s: %v", issue, err)
	}
	return stop
}

// TestAPersonsBacklogMoveDeliveredAgainWhileItsReleaseIsHeldEndsTheAgentOnce delivers a person's backlog move of an
// issue whose implementer is in a turn, holds the launcher's release, and delivers the move again before the release
// and after the launch ends, with the outbox's end row run again: the stop is recorded once, the launcher releases the
// agent once, and nothing launches it again.
func TestAPersonsBacklogMoveDeliveredAgainWhileItsReleaseIsHeldEndsTheAgentOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	held := newHeldShutdown(rt)
	sup.deps.Runtime = held
	token, err := claim.NewToken("legion", root.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: root.Key, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the implementer's turn: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateWorking {
		t.Fatalf("the implementer is %s before the move, want working", got)
	}
	moved := intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", Title: root.Title, Rank: "U",
		PersonActor: "smoke", StatusChanged: true}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), project: "legion", log: quietLogger(), now: time.Now,
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "backlog"}}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	deliver := func(ids ...string) error {
		for _, id := range ids {
			if _, err := intake.ApplyFact(ctx, pool, "dispatch", id, moved, engine); err != nil {
				return fmt.Errorf("deliver %s: %w", id, err)
			}
		}
		return nil
	}

	if err := deliver("ev-backlog"); err != nil {
		t.Fatal(err)
	}
	stop := issueStopOf(t, pool, root.Key)
	ends := superviseRowsNamed(t, pool, root.Key, "end_session", claim.RoleImplementer)
	if stop.by != root.Key || len(ends) != 1 {
		t.Fatalf("the backlog move recorded the stop %+v and the implementer's end rows %+v, want %s stopped by its own move and one end row", stop, ends, root.Key)
	}
	ran := make(chan error, 1)
	go func() { ran <- runner.RunOnce(ctx) }()
	if got := held.first(t, ran); got != token {
		t.Fatalf("the launcher's first shutdown names %s, want the implementer %s", got, token)
	}
	retried := make(chan error, 1)
	go func() { retried <- deliver("ev-backlog", "ev-backlog-retried") }()
	retryTaken := testwait.Holds(time.Second, testwait.Poll, func() bool { return len(retried) == 0 })
	close(held.let)
	if err := testwait.Receive(t, "the outbox run to end", ran); err != nil {
		t.Fatalf("run the backlog's end row: %v", err)
	}
	if err := testwait.Receive(t, "the retried move to be delivered", retried); err != nil {
		t.Fatal(err)
	}
	t.Logf("the retried move waited for the release: %t", retryTaken)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil {
		t.Fatalf("the implementer after the release is %s with process %+v, want queued with no process", got.State, got.Locator)
	}

	if err := deliver("ev-backlog", "ev-backlog-replayed"); err != nil {
		t.Fatal(err)
	}
	if err := runner.execute(ctx, ends[0]); err != nil {
		t.Fatalf("run the backlog's end row again: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox after the replay: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	if got := issueStopOf(t, pool, root.Key); got != stop {
		t.Errorf("the stop after the repeats is %+v, want the first move's %+v", got, stop)
	}
	if left := superviseRowsNamed(t, pool, root.Key, "end_session", claim.RoleImplementer); len(left) != 0 {
		t.Errorf("the implementer's end rows left after the repeats: %+v, want none", left)
	}
	if got := shutdownsOf(rt, token); got != 1 {
		t.Errorf("the launcher shut the implementer down %d times, want once", got)
	}
	if got := len(launchesOf(rt, token)); got != 1 {
		t.Errorf("the implementer was launched %d times, want only its first launch", got)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Generation != generation {
		t.Errorf("the implementer after the repeats is %s at launch %d, want queued at launch %d", got.State, got.Generation, generation)
	}
}

// TestAStopTaskRetriedWhileItsWorkersShutdownIsHeldShutsTheWorkerDownOnce stops a plan task whose implementer runs,
// holds the launcher's shutdown of that worker, and sends the owner's stop again before the shutdown and after the
// launch ends, with the outbox's step stop run again: each stop is taken, and the launcher shuts the worker down once.
func TestAStopTaskRetriedWhileItsWorkersShutdownIsHeldShutsTheWorkerDownOnce(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	start := time.Now().UTC().Truncate(time.Second)
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1}
	owner := mustClaimToken(t, key, claim.RoleArchitect)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: owner, GivenAt: start.Add(-time.Hour)}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
		return err
	}); err != nil {
		t.Fatalf("seed the issue with its plan: %v", err)
	}
	trees := outboxTreeStore(t, pool, key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	held := newHeldShutdown(rt)
	sup.deps.Runtime = held
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "in_progress", HandedOver: true, Labels: []string{"legion"}}},
		handlers: []intake.Handler{engine, admission}, now: time.Now,
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	implementer := launchedClaim(t, sup, key, key, claim.RoleImplementer)
	machine, _ := sup.Machine(implementer)
	launch := machine.Claim().Generation
	stop := intake.TaskStopped{Issue: key, Task: "a", By: owner, Generation: 1}
	ask := func(id string) error {
		result, err := intake.ApplyFact(ctx, pool, "api", id, stop, engine, admission)
		if err != nil || result.Refusal != nil {
			return fmt.Errorf("the owner's stop %s = %+v, %v; want it taken", id, result.Refusal, err)
		}
		return nil
	}

	if err := ask("stop-task"); err != nil {
		t.Fatal(err)
	}
	stops := superviseRowsNamed(t, pool, key, "step_stop", claim.RoleImplementer)
	if len(stops) != 1 {
		t.Fatalf("the owner's stop queued the step stops %+v, want one", stops)
	}
	ran := make(chan error, 1)
	go func() { ran <- runner.RunOnce(ctx) }()
	if got := held.first(t, ran); got != implementer {
		t.Fatalf("the launcher's first shutdown names %s, want the implementer %s", got, implementer)
	}
	retried := make(chan error, 1)
	go func() { retried <- ask("stop-task-retried") }()
	retryTaken := testwait.Holds(time.Second, testwait.Poll, func() bool { return len(retried) == 0 })
	close(held.let)
	if err := testwait.Receive(t, "the outbox run to end", ran); err != nil {
		t.Fatalf("run the step stop: %v", err)
	}
	if err := testwait.Receive(t, "the retried stop to be taken", retried); err != nil {
		t.Fatal(err)
	}
	t.Logf("the retried stop waited for the shutdown: %t", retryTaken)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil {
		t.Fatalf("the implementer after the shutdown is %s with process %+v, want queued with no process", got.State, got.Locator)
	}

	if err := ask("stop-task-replayed"); err != nil {
		t.Fatal(err)
	}
	if err := runner.execute(ctx, stops[0]); err != nil {
		t.Fatalf("run the step stop again: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox after the replay: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	if left := superviseRowsNamed(t, pool, key, "step_stop", claim.RoleImplementer); len(left) != 0 {
		t.Errorf("step stops left after the repeats: %+v, want none", left)
	}
	if got := shutdownsOf(rt, implementer); got != 1 {
		t.Errorf("the launcher shut the stopped task's implementer down %d times, want once", got)
	}
	if got := len(launchesOf(rt, implementer)); got != 1 {
		t.Errorf("the implementer was launched %d times, want only its first launch", got)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Generation != launch {
		t.Errorf("the implementer after the repeats is %s at launch %d, want queued at launch %d", got.State, got.Generation, launch)
	}
}

// TestAStopRowForAClaimTheDaemonNeitherRunsNorStoresFinishesWithoutALauncherCall gives the outbox an end or a step stop
// that names a claim with no machine and no stored claim: the row finishes and the launcher is not called.
func TestAStopRowForAClaimTheDaemonNeitherRunsNorStoresFinishesWithoutALauncherCall(t *testing.T) {
	t.Parallel()
	for _, op := range []record.SuperviseOp{"end_session", "step_stop"} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			trees := outboxTreeStore(t, pool, issue.Tree)
			sup.deps.Store = trees
			now := time.Now().UTC()
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: trees, project: "legion", log: quietLogger(),
				now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: op, Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Reason: "an obsolete stop"}, now)
			row.ID = 41

			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("the obsolete %s = %v, want it finished", op, err)
			}
			if calls := rt.Methods(); len(calls) != 0 {
				t.Fatalf("the obsolete %s called the launcher: %v, want no call", op, calls)
			}
		})
	}
}

func TestOnlyAStopOfTheWorkEndsTheTurnThatAClaimWithoutAProcessOwes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		request  record.SuperviseRequest
		owes     bool
		unproved bool
	}{
		"the step stop of a stopped task":            {request: record.SuperviseRequest{Op: "step_stop"}},
		"the step stop while scope proof is pending": {request: record.SuperviseRequest{Op: "step_stop"}, unproved: true},
		"an end that cuts a turn off":                {request: record.SuperviseRequest{Op: "end_session", CutsTurn: true}},
		"an end that cuts no turn off":               {request: record.SuperviseRequest{Op: "end_session"}, owes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			trees := outboxTreeStore(t, pool, issue.Tree)
			if tc.unproved {
				onTheClaimsStore(sup, trees, false)
			}
			token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatalf("claim token: %v", err)
			}
			machine, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
				Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
				Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", SessionRun: supervise.SessionRun{OwedTurnGeneration: 3},
			})
			if err != nil {
				t.Fatalf("create the queued implementer: %v", err)
			}
			if tc.unproved {
				if err := trees.RequestExecutionScopeStop(t.Context(), runtime.ExecutionScope{
					Claim: token, Generation: 3, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC()
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: trees, project: "legion", log: quietLogger(),
				now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			tc.request.Tree, tc.request.Role, tc.request.Generation, tc.request.Reason = issue.Tree, claim.RoleImplementer, issue.Generation, "the work of the implementer was stopped"
			row := mustOutboxRow(t, issue.Key, tc.request, now)
			row.ID = 41

			err = runner.execute(t.Context(), row)
			if tc.unproved {
				if err == nil || !strings.Contains(err.Error(), "has not confirmed the stop") {
					t.Fatalf("the %s row = %v, want it waiting for proof", tc.request.Op, err)
				}
				scope, found, err := trees.ReadExecutionScope(t.Context(), token, 3)
				if err != nil || !found || scope.StopRequestedAt.IsZero() || !scope.EndedAt.IsZero() {
					t.Fatalf("the durable Stop before proof = %+v, %t, %v", scope, found, err)
				}
				saved, found, err := trees.ReadClaim(t.Context(), token)
				if err != nil || !found || saved.SessionRun.OwesTurn() {
					t.Fatalf("the step stop still owes a turn on disk while waiting for scope proof: %+v, %t, %v", saved.SessionRun, found, err)
				}
			} else if err != nil {
				t.Fatalf("the %s row = %v, want it finished", tc.request.Op, err)
			}
			if got := machine.Claim(); got.SessionRun.OwesTurn() != tc.owes || got.State != supervise.StateQueued {
				t.Errorf("the implementer is %s and owes a turn: %t, want it queued and owing a turn: %t", got.State, got.SessionRun.OwesTurn(), tc.owes)
			}
		})
	}
}

func heldImplementer(t *testing.T, sup *supervisor, issue record.Issue, kept supervise.Delivery) *supervise.Machine {
	t.Helper()
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed,
		Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", Budgets: supervise.Budgets{Deaths: 3}, Pending: &kept,
	})
	if err != nil {
		t.Fatalf("create the held implementer: %v", err)
	}
	return machine
}

func retryHeldPhase(t *testing.T, issue record.Issue) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Task: "Continue Workflow. Reason: retry held phase.", Phase: phase.Implementing, Generation: issue.Generation}, time.Now())
	row.ID = 92
	return row
}

func TestARetryOfAClaimThatKeptItsPhasesTaskDeliversNothingMore(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	kept := supervise.Delivery{ID: "kept-task", Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing.",
		Phase: phase.Implementing, Generation: issue.Generation, QueuedAt: time.Now(), Interrupted: true}
	machine := heldImplementer(t, sup, issue, kept)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), retryHeldPhase(t, issue)); err != nil {
		t.Fatalf("start the held claim: %v", err)
	}
	got := machine.Claim()
	if got.State != supervise.StateLaunching || got.Budgets != (supervise.Budgets{}) || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("retried claim = %+v after %d resumes, want its session relaunched once with fresh budgets", got, len(rt.CallsOf("Resume")))
	}
	if got.Pending == nil || got.Pending.ID != kept.ID || got.Pending.Task != kept.Task {
		t.Fatalf("retried claim pending %+v, want the kept task alone", got.Pending)
	}
}

func TestARetryOfAClaimWhoseKeptTasksTurnWasOverDeliversItsTask(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	kept := supervise.Delivery{ID: "kept-task", Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing.",
		Phase: phase.Implementing, Generation: issue.Generation, QueuedAt: time.Now(), DeliveredAt: time.Now(), ConfirmedAt: time.Now()}
	machine := heldImplementer(t, sup, issue, kept)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), retryHeldPhase(t, issue)); err != nil {
		t.Fatalf("start the held claim: %v", err)
	}
	if got := machine.Claim().Pending; got == nil || got.ID != "outbox:92" {
		t.Fatalf("retried claim pending %+v, want the retry's own task", got)
	}
}

func TestARetryOfAClaimThatKeptOtherWorkStillDeliversItsTask(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*supervise.Delivery){
		"another phase": func(d *supervise.Delivery) { d.Phase = phase.Planning },
		"another run":   func(d *supervise.Delivery) { d.Generation = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			kept := supervise.Delivery{ID: "kept-task", Task: "an earlier task", Phase: phase.Implementing, Generation: issue.Generation, QueuedAt: time.Now()}
			edit(&kept)
			heldImplementer(t, sup, issue, kept)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			err := runner.execute(context.Background(), retryHeldPhase(t, issue))

			if !errors.Is(err, supervise.ErrDeliveryPending) {
				t.Fatalf("start the held claim = %v, want its own task waiting behind the kept one (%v)", err, supervise.ErrDeliveryPending)
			}
		})
	}
}

func TestARetryOfAClaimThatKeptARemovedPlanTasksTaskDeliversTheReplacingStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		state           supervise.ClaimState
		readyBeforeTask bool
	}{
		{"failed", supervise.StateFailed, false},
		{"retired", supervise.StateQueued, false},
		{"failed with ready before task handover", supervise.StateFailed, true},
		{"retired with ready before task handover", supervise.StateQueued, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, state := context.Background(), tc.state
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			kept := supervise.Delivery{ID: "kept-task", Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing. Task: t-pr-b.",
				PlanTask: "t-pr-b", Phase: phase.Implementing, Generation: issue.Generation, QueuedAt: time.Now(), Interrupted: true}
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleImplementer, State: state, Generation: 3, GivenEntry: 1, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl",
				Pending: &kept})
			if err != nil {
				t.Fatalf("create the %s implementer: %v", state, err)
			}
			replacing := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
				Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing. Task: t-mechanism.", Phase: phase.Implementing,
				Generation: issue.Generation, Entry: 2, PlanTask: "t-mechanism"}
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, Source: record.PlanSourceOwner,
				ArtifactID: "plan-" + issue.Key, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
			tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: replacing.PlanTask, PlanVersion: 1,
				BlockText: "Build the mechanism.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
			steps := []record.PlanStep{{Issue: issue.Key, Generation: issue.Generation, Task: replacing.PlanTask, Position: 1,
				Role: string(claim.RoleImplementer), Type: "implementation"}}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return seedRunningPlan(ctx, tx, records, version, tasks, steps,
					map[string]record.RunEntry{replacing.PlanTask: {Entry: replacing.Entry, Task: replacing.Task, Given: replacing.Task}},
					map[string]claim.Token{replacing.PlanTask: token})
			}); err != nil {
				t.Fatalf("seed the plan of %s whose %s the implementer runs: %v", issue.Key, replacing.PlanTask, err)
			}
			row := mustOutboxRow(t, issue.Key, replacing, time.Now())
			row.ID = 93
			wantPrompt := replacing.Task + stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
			conn := fake.NewConn()
			ready := func() {
				t.Helper()
				sup.deps.Conns.(*fake.Conns).Register(token, conn)
				generation := machine.Claim().Generation
				for _, event := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: generation},
					supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl",
						CapabilityHash: []byte("capability"), PluginContract: sup.deps.PluginContract},
					supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
				} {
					if err := machine.Handle(ctx, event); err != nil {
						t.Fatalf("bring up the %s claim with %T: %v", state, event, err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				}
				prompts := conn.Prompts()
				if len(prompts) != 1 || prompts[0].DeliveryID != "outbox:93" ||
					!strings.HasSuffix(prompts[0].Message, wantPrompt) || strings.Contains(prompts[0].Message, "Task: t-pr-b.") {
					t.Fatalf("the %s claim was sent %+v, want only t-mechanism's start outbox:93 and nothing of t-pr-b's", state, prompts)
				}
				stored, found, err := sup.deps.Store.ReadClaim(ctx, token)
				if err != nil || !found || stored.Pending == nil || stored.Pending.ID != "outbox:93" ||
					stored.Pending.PlanTask != replacing.PlanTask || stored.GivenEntry != replacing.Entry {
					t.Fatalf("the stored %s claim = %+v (found %t, error %v), want the replacing start at entry %d",
						state, stored, found, err, replacing.Entry)
				}
			}
			handedOver := false
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{},
				project: "legion", stateDir: t.TempDir(),
				acts: outboxActs{
					provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
						return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
					},
				},
				beforeStartTask: func(context.Context, record.OutboxRow, record.SuperviseRequest) {
					handedOver = true
					if got := machine.Claim(); got.State != supervise.StateLaunching || len(rt.CallsOf("Resume")) != 1 {
						t.Fatalf("the %s claim before task handover = %s after %d resumes, want its session relaunched once",
							state, got.State, len(rt.CallsOf("Resume")))
					}
					if tc.readyBeforeTask {
						ready()
					}
				},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				now: time.Now,
			}

			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("start the %s claim: %v", state, err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			if !handedOver {
				t.Fatal("the start did not reach the task handover")
			}

			got := machine.Claim()
			wantState := supervise.StateLaunching
			if tc.readyBeforeTask {
				wantState = supervise.StateReady
			}
			if got.State != wantState || len(rt.CallsOf("Resume")) != 1 {
				t.Fatalf("the %s claim after the start = %s after %d resumes, want %s after one session relaunch",
					state, got.State, len(rt.CallsOf("Resume")), wantState)
			}
			if got.Pending == nil || got.Pending.ID != "outbox:93" || got.Pending.PlanTask != replacing.PlanTask ||
				got.Pending.Task != replacing.Task || got.Pending.Entry != replacing.Entry || got.GivenEntry != replacing.Entry {
				t.Fatalf("the %s claim holds %+v given entry %d, want t-mechanism's start outbox:93 of entry %d in place of t-pr-b's kept task",
					state, got.Pending, got.GivenEntry, replacing.Entry)
			}
			if !tc.readyBeforeTask {
				ready()
			}
			if prompts := conn.Prompts(); len(prompts) != 1 {
				t.Fatalf("the %s claim after task handover was sent %+v, want the replacing start once", state, prompts)
			}
		})
	}
}

func TestARestartedClaimRetriesOnlyItsOwnStandingPlanTask(t *testing.T) {
	t.Parallel()
	checkRestartedClaimDeliveries(t,
		restartedDeliveryCase{name: "cancelled task has the lower entry", aEntry: 2, bEntry: 3, heldTask: "a"},
		restartedDeliveryCase{name: "cancelled task has the higher entry", aEntry: 3, bEntry: 2, heldTask: "a"},
		restartedDeliveryCase{name: "named live delivery is not the latest of the role", aEntry: 3, bEntry: 2, heldTask: "b"},
	)
}

func TestARestartedSharedClaimDoesNotSendAnUnboundLegacyDelivery(t *testing.T) {
	t.Parallel()
	checkRestartedClaimDeliveries(t,
		restartedDeliveryCase{name: "older daemon left the delivery unnamed", aEntry: 3, bEntry: 2},
		restartedDeliveryCase{name: "older daemon left the delivery unnamed at its entry", aEntry: 3, bEntry: 2, unnamedKeepsEntry: true},
	)
}

func TestARestartedClaimSendsAnUnnamedLegacyDeliveryOfItsBoundTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		entry  int64
		shared bool
	}{
		{"one task, no entry", 0, false},
		{"one task, its own entry", 2, false},
		{"shared claim, the live task's entry", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Unnamed implementer task", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			records := record.NewStore()
			putOutboxIssue(t, pool, records, issue)
			st := outboxTreeStore(t, pool, issue.Tree)
			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			const legacy = "Legacy B work."
			if tc.shared {
				seedSharedClaimRuns(t, pool, issue, token, "a",
					record.RunEntry{Entry: 3, Task: "Cancelled A work."}, record.RunEntry{Entry: 2, Task: legacy}, "Cancelled A work.", legacy)
			} else {
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
				version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan",
					Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return seedRunningPlan(ctx, tx, records, version,
						[]record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: stepplan.DefaultTask, PlanVersion: 1, State: record.TaskRunning, Place: place, BlockText: legacy}},
						[]record.PlanStep{{Issue: issue.Key, Generation: issue.Generation, Task: stepplan.DefaultTask, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}},
						map[string]record.RunEntry{stepplan.DefaultTask: {Entry: 2, Task: legacy}}, map[string]claim.Token{stepplan.DefaultTask: token})
				}); err != nil {
					t.Fatalf("record the default task's run on the implementer's claim: %v", err)
				}
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				tasks, err := records.TasksOfClaim(ctx, tx, issue.Key, issue.Generation, token)
				if err == nil && (tc.shared && len(tasks) < 2 || !tc.shared && !slices.Equal(tasks, []string{stepplan.DefaultTask})) {
					t.Fatalf("premise: the implementer's claim ran the steps of %q; want one task alone, or several on the shared claim", tasks)
				}
				return err
			}); err != nil {
				t.Fatalf("read the tasks of the implementer's claim: %v", err)
			}

			old, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			old.deps.Store = st
			held := supervise.Delivery{ID: "outbox:81", Entry: tc.entry, Task: legacy, Phase: phase.Implementing,
				Generation: issue.Generation, QueuedAt: time.Now().UTC()}
			if _, _, err := createPinnedForTest(t, old, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree,
				Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1,
				Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", GivenEntry: tc.entry}); err != nil {
				t.Fatalf("store the failed claim before restarting the daemon: %v", err)
			}
			if err := st.PutDelivery(ctx, token, held); err != nil {
				t.Fatalf("store the earlier daemon's delivery: %v", err)
			}
			old.stop()
			if tc.shared {
				cancelSharedClaimTask(t, pool, issue, token, "a", 3, 2)
			}

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			w := &workflowRuntime{pool: pool, records: records}
			sup.deps.Store, sup.deps.StepStands, sup.deps.TaskText = st, w.stepStands, w.taskText
			saved, err := st.LiveClaims(ctx, "legion")
			if err != nil || len(saved) != 1 || saved[0].Pending == nil || saved[0].Pending.ID != held.ID || saved[0].Pending.PlanTask != "" {
				t.Fatalf("database before boot: %+v, %v; want claim %s holding the unnamed %+v", saved, err, token, held)
			}
			if _, err := sup.restore(ctx, saved); err != nil {
				t.Fatalf("restore the failed claim from the database: %v", err)
			}
			machine, found := sup.Machine(token)
			if !found {
				t.Fatalf("the restarted daemon has no machine for %s", token)
			}
			conn := fake.NewConn()
			sup.deps.Conns.(*fake.Conns).Register(token, conn)
			if err := relaunched(t, machine); err != nil {
				t.Fatal(err)
			}
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != held.ID || !strings.Contains(prompts[0].Message, legacy) {
				t.Fatalf("after reboot the claim whose delivery binds to its task received %+v, want the unnamed %s with that task's text", prompts, held.ID)
			}
			if got, found, err := st.ReadClaim(ctx, token); err != nil || !found || got.Pending == nil || got.Pending.ID != held.ID {
				t.Fatalf("after reboot the claim whose delivery binds to its task holds %+v (found %t, error %v), want the unnamed %s", got.Pending, found, err, held.ID)
			}
		})
	}
}

type restartedDeliveryCase struct {
	name              string
	aEntry, bEntry    int64
	heldTask          string
	unnamedKeepsEntry bool
}

func checkRestartedClaimDeliveries(t *testing.T, cases ...restartedDeliveryCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Shared implementer", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			records := record.NewStore()
			putOutboxIssue(t, pool, records, issue)
			st := outboxTreeStore(t, pool, issue.Tree)
			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			clock := time.Now().UTC()
			const aText, bWas, bNow = "Cancelled A work.", "Original B work.", "Current B work."
			seedSharedClaimRuns(t, pool, issue, token, "a",
				record.RunEntry{Entry: tc.aEntry, Task: aText}, record.RunEntry{Entry: tc.bEntry, Task: bWas}, aText, bNow)

			old, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			old.deps.Store = st
			held := supervise.Delivery{ID: "outbox:81", PlanTask: tc.heldTask, Entry: tc.aEntry,
				Task: aText, Phase: phase.Implementing, Generation: issue.Generation, QueuedAt: clock}
			const bTask = "Continue Workflow. Issue: LEGION-208. Phase: implementing. Task text: " +
				"the text of the task's block, which the owner of the issue wrote in its plan, between the two fence lines below.\n```\n" + bWas + "\n```\n"
			if tc.heldTask == "b" {
				held.ID, held.Entry, held.Task = "outbox:82", tc.bEntry, bTask
			} else if tc.heldTask == "" && !tc.unnamedKeepsEntry {
				held.Entry = 0
			}
			if _, _, err := createPinnedForTest(t, old, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree,
				Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1,
				Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", GivenEntry: held.Entry}); err != nil {
				t.Fatalf("store the failed claim before restarting the daemon: %v", err)
			}
			if err := st.PutDelivery(ctx, token, held); err != nil {
				t.Fatalf("store the earlier daemon's delivery: %v", err)
			}
			old.stop()
			cancelSharedClaimTask(t, pool, issue, token, "a", tc.aEntry, tc.bEntry)

			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			w := &workflowRuntime{pool: pool, records: records}
			sup.deps.Store, sup.deps.StepStands, sup.deps.TaskText = st, w.stepStands, w.taskText
			saved, err := st.LiveClaims(ctx, "legion")
			if err != nil || len(saved) != 1 || saved[0].Token != token || saved[0].Pending == nil ||
				saved[0].Pending.ID != held.ID || saved[0].Pending.PlanTask != held.PlanTask || saved[0].Pending.Entry != held.Entry {
				t.Fatalf("database before boot: %+v, %v; want claim %s holding %+v", saved, err, token, held)
			}
			if _, err := sup.restore(ctx, saved); err != nil {
				t.Fatalf("restore the failed claim from the database: %v", err)
			}
			machine, found := sup.Machine(token)
			if !found {
				t.Fatalf("the restarted daemon has no machine for the shared claim %s", token)
			}
			conn := fake.NewConn()
			sup.deps.Conns.(*fake.Conns).Register(token, conn)
			if err := relaunched(t, machine); err != nil {
				t.Fatal(err)
			}
			if got := len(rt.CallsOf("Resume")); got != 1 {
				t.Fatalf("the restarted daemon resumed the shared claim %d times, want once", got)
			}

			if tc.heldTask != "b" {
				if got := conn.Prompts(); len(got) != 0 || machine.Claim().Pending != nil {
					t.Fatalf("retry after A was cancelled sent %+v and kept %+v; want no prompt or pending delivery of A",
						got, machine.Claim().Pending)
				}
				if stored, found, err := st.ReadClaim(ctx, token); err != nil || !found || stored.Pending != nil {
					t.Fatalf("after retry the database still holds A's delivery %+v (found claim %t, error %v)", stored.Pending, found, err)
				}
				if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: "outbox:82", Row: 82, Task: bTask,
					PlanTask: "b", Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: issue.Generation,
					Entry: tc.bEntry, ResendEntry: true}); err != nil {
					t.Fatalf("give the shared claim B's own delivery: %v", err)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			}
			prompts := conn.Prompts()
			if len(prompts) != 1 || prompts[0].DeliveryID != "outbox:82" ||
				!strings.Contains(prompts[0].Message, bNow) || strings.Contains(prompts[0].Message, bWas) ||
				strings.Contains(prompts[0].Message, aText) {
				t.Fatalf("after reboot the shared claim received %+v, want only outbox:82 with B's current text", prompts)
			}
			got, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found || got.Pending == nil || got.Pending.ID != "outbox:82" ||
				got.Pending.PlanTask != "b" || got.Pending.Entry != tc.bEntry {
				t.Fatalf("after reboot the shared claim holds %+v (found %t, error %v), want B's outbox:82 at entry %d",
					got.Pending, found, err, tc.bEntry)
			}
		})
	}
}

func seedSharedClaimRuns(t *testing.T, pool *store.Pool, issue record.Issue, token claim.Token,
	cancelled string, a, b record.RunEntry, aText, bText string,
) {
	t.Helper()
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan",
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: issue.Key, Generation: issue.Generation, Task: cancelled, PlanVersion: 1, State: record.TaskRunning, Place: place, BlockText: aText},
		{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, State: record.TaskRunning, Place: place, BlockText: bText},
	}
	steps := []record.PlanStep{
		{Issue: issue.Key, Generation: issue.Generation, Task: cancelled, Position: 1, Role: "implementer", Type: "implementation", AgentKey: "shared", Agent: "implementer"},
		{Issue: issue.Key, Generation: issue.Generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "shared", Agent: "implementer"},
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedRunningPlan(ctx, tx, records, version, tasks, steps, map[string]record.RunEntry{cancelled: a, "b": b},
			map[string]claim.Token{cancelled: token, "b": token})
	}); err != nil {
		t.Fatalf("record the two runs of the shared claim: %v", err)
	}
}

func cancelSharedClaimTask(t *testing.T, pool *store.Pool, issue record.Issue, token claim.Token, cancelled string, aEntry, bEntry int64) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		cancelledRun, found, err := records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, token, claim.RoleImplementer, aEntry)
		if err != nil {
			return err
		}
		if !found || cancelledRun.Ref.Task().String() != cancelled {
			t.Fatalf("entry %d names %+v, want %q on the shared claim %s", aEntry, cancelledRun, cancelled, token)
		}
		if _, _, err := records.EndRun(ctx, tx, cancelledRun.Ref, ""); err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, cancelled), "cancel task"); err != nil {
			return err
		}
		live, found, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
		if err != nil {
			return err
		}
		if !found || live.Ref.Task().String() != "b" || live.Mark != record.RunOpen || live.Entry.Entry != bEntry {
			t.Fatalf("after cancelling %q the shared claim's run is %+v, want B's open run at entry %d", cancelled, live, bEntry)
		}
		if aEntry > bEntry {
			runs, err := records.EntryRuns(ctx, tx, []string{issue.Key})
			if err != nil {
				return err
			}
			latest, found := record.RoleEntryRun(runs, issue.Key, claim.RoleImplementer)
			if !found || latest.Ref.Task().String() != cancelled || latest.Entry.Entry != aEntry {
				t.Fatalf("the role's latest run is %+v, want cancelled %q at entry %d", latest, cancelled, aEntry)
			}
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token,
			StepTask: "b", StepPlace: 1})
	}); err != nil {
		t.Fatalf("cancel %q without ending B's run: %v", cancelled, err)
	}
}

func launchComesUp(t *testing.T, machine *supervise.Machine, ready bool) error {
	c := machine.Claim()
	events := []supervise.Event{
		supervise.StreamHello{Claim: c.Token, Generation: c.Generation},
		supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: c.Session, SessionFile: c.SessionFile},
	}
	if ready {
		events = append(events, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: c.Session})
	}
	for _, ev := range events {
		if err := machine.Handle(context.Background(), ev); err != nil {
			return fmt.Errorf("bring up the %s's launch %d: handle %T: %w", c.Role, c.Generation, ev, err)
		}
	}
	return decisionsEnded(t, machine)
}

func decisionsEnded(t *testing.T, machine *supervise.Machine) error {
	bound := testwait.Context(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		machine.Wait()
	}()
	select {
	case <-ended:
		return nil
	case <-bound.Done():
		return fmt.Errorf("gave up waiting for the machine's decisions in flight to end: %w", bound.Err())
	}
}

func relaunched(t *testing.T, machine *supervise.Machine) error {
	ended := machine.Claim()
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: ended.Token, By: supervise.AskedByOperator}); err != nil {
		return fmt.Errorf("the operator's retry of the %s: %w", ended.Role, err)
	}
	if err := decisionsEnded(t, machine); err != nil {
		return err
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Generation <= ended.Generation {
		return fmt.Errorf("after the retry the %s is %s at launch %d, want it launching past launch %d", ended.Role, got.State,
			got.Generation, ended.Generation)
	}
	return launchComesUp(t, machine, true)
}
