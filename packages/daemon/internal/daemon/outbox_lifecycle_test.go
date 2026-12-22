package daemon

import (
	"bytes"
	"context"
	"errors"
	"reflect"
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

// A supervise row serves one generation of its issue. A held tree (its implementer's claim failed)
// is closed by a human, whose icebox lingers it and queues a suspend for every claim, then set
// back to todo before those rows run. Generation 2 starts the implementer again; when the
// generation-1 rows run, they must finish without acting, never suspending the new generation's
// worker (nothing would restart it: the phase waits for that worker's handoff).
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
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: root.Key, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()})
	if got := machine.Claim().State; got != supervise.StateFailed {
		t.Fatalf("implementer = %s, want failed", got)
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

	// The root leaves by a person's icebox and comes back by todo, a re-admission: a backlog would
	// stop it and return the same run (R36 of dispatch://INFRA-3570/spec).
	for _, observed := range []intake.DispatchIssue{
		{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "icebox", Title: root.Title, Rank: "U"},
		{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated", Status: "todo", Title: root.Title, Rank: "U", HandedOver: true},
	} {
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-"+observed.Status, observed, handlers...); err != nil {
			t.Fatalf("%s: %v", observed.Status, err)
		}
	}
	// The two refused spawns filled the implementer's hour of failed launches. Generation 2 is the
	// person's re-admission of the root, the todo at sequence 7, and its start of the implementer
	// names it, which starts that hour over at once (record.SuperviseRequest.Readmission).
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

	// The first run creates the re-admitted root's branch, which its architect's start waits for;
	// the second runs that start.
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

// A suspend of a claim that already runs nothing (failed or retired) is done: the linger's suspend
// of a held tree's failed worker finishes, instead of being refused and retried for as long as the
// daemon runs.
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
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()})
	if got := machine.Claim().State; got != supervise.StateFailed {
		t.Fatalf("implementer = %s, want failed", got)
	}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	suspend := mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "end_session", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1}, time.Now())
	if err := runner.execute(ctx, suspend); err != nil {
		t.Fatalf("suspend a failed claim = %v, want done", err)
	}
	if got := machine.Claim().State; got != supervise.StateFailed {
		t.Fatalf("implementer = %s after the suspend, want still failed", got)
	}
}

// A worker reports its phase complete from a tool call inside its turn, and it stays resident:
// the transition that records the report starts the next role while that turn still runs, and
// stops nobody. Once the turn ends the planner keeps its process, its launch, its session and the
// capability its registration was issued. A later question reaches it — one an Envoy message
// starts a turn for, and one its architect delivers — and it answers with the issue still in
// implementing and nothing relaunched; a completion it reports for a phase it no longer works is
// refused. Only the issue's close stops it, and its session is kept.
func TestAPhaseCompletionLeavesTheWorkerResidentUntilItsIssueCloses(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	// The issue is at work, so it holds one of the cap's slots: a phase worker's start is one
	// row, which carries the task and runs when the issue holds a slot (workflow.StartOrOwe).
	// This test runs no admission pass of its own, so the slot is seeded here.
	holdSlot(t, pool, issue.Key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(planner, conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner, From: supervise.AutomaticLaunch()}); err != nil {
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
	machine.Wait()
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
		t.Fatalf("start the planning turn: %v", err)
	}
	// The linger outlasts the test's clock, so the close's suspends are all the close does here.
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
	// stops counts the runtime's stops and relaunches of the planner's process.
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

	// Inside that turn the planner reports planning complete, and the issue moves to implementing:
	// the implementer is started while the planner's turn still runs, and no stop is queued.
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

	// Another role's question arrives through Envoy, which starts a turn of the planner's own with no
	// delivery behind it; then its architect asks one through the daemon, a task of no phase.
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
	// Answering, it completes again, and the completion changes nothing.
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

	// A person closes the issue: its tree lingers, and the close suspends the planner, keeping its
	// session for a re-admission to resume.
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed", Status: "done", Title: issue.Title, Rank: "U"}, engine); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	run("the close's suspends")
	closed := machine.Claim()
	if suspends, _, _ := stops(); closed.State != supervise.StateQueued || closed.Session != before.Session || closed.SessionFile != before.SessionFile || suspends != 1 {
		t.Fatalf("after the close the planner is %+v with %d suspensions, want suspended once with its session kept", closed, suspends)
	}
}

// An issue's close ends its workers' sessions, and a worker the close finds in a turn has its
// session ended once that turn ends rather than in the middle of a tool call (LEGION-283): the
// end_session row runs, the claim answers that it is in a turn (supervise.ErrInTurn), the row is
// retried and the worker stays working with no stop; once the turn has ended, the row's retry ends
// the session once, with the session kept, and finishes.
func TestAnIssuesCloseWaitsForTheWorkersTurnToEnd(t *testing.T) {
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
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(planner, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner, From: supervise.AutomaticLaunch()}); err != nil {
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
	machine.Wait()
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
	// suspendRow is the planner's end_session rows left unfinished, and the most attempts one has had.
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
	if rows, attempts := suspendRow(); machine.Claim().State != supervise.StateWorking || rows != 1 || attempts != 1 || len(rt.CallsOf("Stop")) != 0 {
		t.Fatalf("while its turn runs the planner is %s with %d end_session rows run %d times and %d stops, want working, the row run once and waiting, none",
			machine.Claim().State, rows, attempts, len(rt.CallsOf("Stop")))
	}

	endTurn(ctx, t, machine, planner)
	if got := machine.Claim(); got.State == supervise.StateQueued || len(rt.CallsOf("Stop")) != 0 {
		t.Fatalf("at its turn's end the planner is %s with %d stops, want its session not yet ended: no end is held for the turn", got.State, len(rt.CallsOf("Stop")))
	}
	clock = clock.Add(time.Hour)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the waiting end_session: %v", err)
	}
	machine.Wait()
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Session != "ses-plan" || got.SessionFile != "/tmp/plan.jsonl" || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("after the row's retry the planner is %s on %q with %d stops, want its session ended once and kept", got.State, got.Session, len(rt.CallsOf("Stop")))
	}
	if rows, _ := suspendRow(); rows != 0 {
		t.Fatalf("after the retry the planner's end_session rows left = %d, want the row finished", rows)
	}
}

// The tester's own backward move while it is in a turn — running a tool, its phase not completed —
// takes the phase back to implementing with nobody's completion. The implementer's start runs at
// once, as at every other phase change: it waits for no turn to end, and hands the implementer the
// move's task while the tester is still working. The tester's turn is its own — nothing interrupts
// it and nothing stops it — and it keeps its launch, its session and its capability.
func TestABackwardMoveStartsTheImplementerWhileTheTesterIsStillInItsTurn(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	// The issue is at work in testing and at work in implementing after the move back, so it holds
	// its admission slot throughout: the implementer's task is delivered rather than held for one.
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
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: role, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatal(err)
		}
		conn := fake.NewConn()
		sup.deps.Conns.(*fake.Conns).Register(token, conn)
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()}); err != nil {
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
			machine.Wait()
			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start the %s's turn: %v", role, err)
			}
		}
		return machine, conn
	}
	// The implementer finished implementing and is idle; the tester is in its testing turn.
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
		implementer.Wait()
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

// A role that finished its phase stays resident, so its process dying is recovered like any other:
// the same session is relaunched, it is handed nothing, and the issue stays in the phase another role
// works. When its relaunches run out, the claim fails, and the architect is told in a worker-died
// that says the phase is not that role's; the issue is not held, since the phase's own worker is fine.
func TestAFinishedWorkerThatDiesIsRelaunchedAndItsFailureHoldsNothing(t *testing.T) {
	t.Parallel()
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
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	// The terminal hook carries the deployment's limits into the fact, as the boot's attach does
	// (workflowRuntime.attach), so the notice below names each count against its own limit.
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}).claimDurableState)
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(planner, conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner, From: supervise.AutomaticLaunch()}); err != nil {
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

	// The finished planner's process dies while it is idle: the same session is relaunched.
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

	// It dies again, and every relaunch is refused: the claim fails.
	rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")}, fake.SpawnResult{Err: errors.New("the pod did not start")})
	if err := die(); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	failed := machine.Claim()
	if failed.State != supervise.StateFailed {
		t.Fatalf("after its relaunches ran out the planner is %s, want failed", failed.State)
	}
	// The worker-died carries the failure with it: the cause the relaunch of the death recorded,
	// the sentence the supervisor wrote beside it, the counts that failure left against the
	// deployment's limits, and the two the claim itself recorded — why its process was last found
	// gone and why its last start produced no agent (record.NoticeFailure, workflow's
	// noticeFailure, dispatch://INFRA-714 R6). The deaths are not counted here — a parked agent
	// holding no task dies uncounted — which the record says in as many words.
	died := record.Notice{Kind: "worker-died", Role: claim.RolePlanner, Phase: phase.Implementing,
		Reason: "the planner does not work LEGION-208's phase implementing; nothing is held",
		Failure: &record.NoticeFailure{Cause: string(supervise.CauseDied), Detail: failed.Failure,
			LaunchFailures: record.FailureBudget{Count: 2, Limit: 2}, Deaths: record.FailureBudget{Limit: 2},
			PromptFailures: record.FailureBudget{Limit: 2}, PromptRetires: record.FailureBudget{Limit: 2},
			Death: failed.LastDeathCause, StartFailure: failed.LastStartFailure}}
	if failed.LastDeathCause == "" || failed.LastStartFailure == "" {
		t.Fatalf("the failed planner recorded death %q and start failure %q; want both, since the record below is what carries them to the architect",
			failed.LastDeathCause, failed.LastStartFailure)
	}
	var notices []record.OutboxPayload
	testwait.Eventually(t, "the architect to be told of the finished planner's failure", func() bool {
		notices = nil
		rows, err := pool.Query(ctx, "select id, kind, issue, payload from outbox where kind in ('notice', 'controller_notice') order by id")
		if err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var row record.OutboxRow
			if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
				t.Fatalf("scan a notice row: %v", err)
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode notice row %d: %v", row.ID, err)
			}
			notices = append(notices, payload)
		}
		return len(notices) > 0
	})
	if len(notices) != 1 || !reflect.DeepEqual(notices[0], record.OutboxPayload(died)) {
		// The failure record is behind a pointer, so it is printed beside each notice: a diff of
		// two addresses says nothing to the reader of a failing run.
		var got *record.NoticeFailure
		if notice, ok := notices[0].(record.Notice); ok && len(notices) == 1 {
			got = notice.Failure
		}
		t.Fatalf("notices = %+v with failure %+v, want the one worker-died %+v with failure %+v",
			notices, got, died, died.Failure)
	}
	var current phase.Phase
	var held bool
	if err := pool.QueryRow(ctx, "select phase, held_from is not null from issues where key = $1", issue.Key).Scan(&current, &held); err != nil {
		t.Fatal(err)
	}
	if current != phase.Implementing || held {
		t.Fatalf("after the finished planner failed the issue is in %s, held %t; want implementing and not held", current, held)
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

// A tree paused while its pull request is open (root to icebox; a backlog would stop it and return
// the same run, R36 of dispatch://INFRA-3570/spec) and resumed (todo) runs its next
// generation on the same branch and the same open pull request: GitHub allows one open pull
// request per head branch, and nothing records it again. Re-admission keeps the open pull request
// (only a merged or closed one belongs to the earlier generation), so the new generation's
// implementer completion reaches testing on it.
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
		{"icebox", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "icebox", Title: root.Title, Rank: "U"}},
		{"todo", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated", Status: "todo", Title: root.Title, Rank: "U", HandedOver: true}},
		{"gate", intake.GateRegistered{Issue: key, ArtifactID: artifact, Version: 2}},
		{"approve", intake.DispatchArtifact{Key: key, ArtifactID: artifact, Kind: intake.DispatchArtifactApproved, Version: 2, Actor: dispatch.Actor{Kind: "user", ID: "alice"}}},
		{"plan", intake.HandoffComplete{Generation: 2, Issue: key, Role: claim.RolePlanner, Claim: mustClaimToken(t, key, claim.RolePlanner), Summary: "plan", HandoffRecord: "plan-1", HandoffVersion: 1}},
		{"implement", intake.HandoffComplete{Generation: 2, Issue: key, Role: claim.RoleImplementer, Claim: mustClaimToken(t, key, claim.RoleImplementer), Summary: "impl", Commit: "impl-1", HandoffRecord: "implement-1", HandoffVersion: 1}},
	} {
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

// A child a human moves out of the workflow (here icebox, mid-test; a backlog would stop it and keep
// it in the workflow, R36 of dispatch://INFRA-3570/spec) leaves the table: its claims are
// suspended and its phase parked, so its tester's next completion advances nothing and no status
// write lands over the human's icebox.
func TestAChildAHumanMovesOutOfTheWorkflowStopsAndKeepsTheHumansStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	parent := "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "child", Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V", LastDispatchSeq: 1})
	// The tree runs: its lifecycle is open (openTree), which is what says so (record.TreeLive),
	// and each of its two issues holds the admission slot its work holds — the root implementing
	// and the child testing. Without the lifecycle admission would find a root in the workflow
	// that no slot can reach and take the whole tree out of it, which is not what this test moves.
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

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "child-icebox", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "icebox", Title: "child", Parent: parent, Rank: "V"}, engine, admission); err != nil {
		t.Fatal(err)
	}
	var suspends int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where kind = 'supervise' and issue = 'LEGION-209' and payload->>'op' = 'end_session'").Scan(&suspends); err != nil {
		t.Fatal(err)
	}
	if suspends != len(claim.Roles) {
		t.Fatalf("suspend rows for the child in icebox = %d, want one per role (%d)", suspends, len(claim.Roles))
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
		t.Fatalf("the child in icebox stands at phase %s after its tester's completion, want parked in done", childPhase)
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
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-209", Status: "icebox"}}
	runner := &outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	for _, row := range statusRows {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if len(client.statuses) > 0 {
		t.Fatalf("the daemon wrote %v over a child a human moved to icebox", client.statuses)
	}
}

// A backward move between two of one role's phases (the implementer's retro back to implementing)
// hands the running worker the new phase. No suspend may stop that worker once it has the new
// phase: a stopped worker's new task is retired with it, and nothing would ever resume it, since
// the phase waits for that worker's handoff. Here the runtime cannot stop a pane at first, so a
// suspend queued by the move would fail and be retried; the worker finishes its retro turn and
// takes whatever task it is sent; then the runtime recovers and every row runs to its end, and the
// worker is still running with the implementing task.
func TestASameRoleBackwardMoveNeverStopsTheWorkerInItsNewPhase(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Retro, Generation: 1, Status: "retro", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	// An issue in retro holds no admission slot (record.KeepsSlot), and the move back to
	// implementing writes a start that waits for one (workflow.StartOrOwe). This row stands for
	// the grant the admission pass gives that start, which this test does not run: what it proves
	// is the handoff between two phases of one worker, so the implementing task is given its row
	// up front and waits for nothing.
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
	// takeTask is the agent starting a turn on a task it was sent and has not yet taken.
	takeTask := func() {
		t.Helper()
		machine, _ := sup.Machine(token)
		for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if p := machine.Claim().Pending; p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() {
				if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: p.ID}); err != nil {
					t.Fatalf("start the turn: %v", err)
				}
				return
			}
		}
	}
	// boot is a launched process's agent coming up: its shim's hello, its registration, ready.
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

	// The implementer works on its retro.
	retroStart := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Retro, Task: "Continue Workflow. Issue: LEGION-208. Phase: retro."}, clock)
	retroStart.ID = nextOutboxID(t, pool)
	if err := runner.execute(ctx, retroStart); err != nil {
		t.Fatalf("start the implementer's retro: %v", err)
	}
	boot()
	takeTask()
	machine, _ := sup.Machine(token)
	if got := machine.Claim().State; got != supervise.StateWorking {
		t.Fatalf("implementer = %s, want working on its retro", got)
	}

	// It asks to go back to implementing while the runtime cannot stop its pane.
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

	// The runtime recovers, and every row runs to its end.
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

// A stop ends the run it was written for. It is retried until the runtime takes it — a pane that
// will not stop can refuse for minutes — so a retry can land long after the start that replaced
// that run has delivered its task. Acting then suspends the run the start began and retires its
// task, leaving the phase with nobody in it. The claim records the newest start run against it,
// so the stop knows it is superseded whatever the timing was: no ordering, no window.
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
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()}); err != nil {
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

	// The re-entry's stop, refused by the runtime for as long as it likes, and then the start of
	// the run that replaces it.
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

	// The runtime recovers and the stop is retried. It is the old run's, and the old run is over.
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
	if suspends := len(rt.CallsOf("Stop")); suspends != 1 {
		t.Errorf("Stop calls = %d, want the one refused attempt", suspends)
	}

	// The process that survived is the one launched before the re-entry, and it is now serving the
	// new run's task: Spawn once, Resume never. So the completion it reports for that task belongs
	// to the new run, and the one it would have reported for the task it held before does not —
	// which is what the delivery's generation says, and the pane's own environment cannot.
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

// A root a human moves out of the workflow lingers: only the root is parked in done, and every
// claim of every tree member is suspended, the root's own worker and its children's. A child keeps
// its phase, so its running worker is one whose role works the child's phase, and its suspend must
// act all the same: nothing else stops that worker before the linger's tree close, and a completion
// from it would still advance the child inside a tree the human closed. The root's worker is
// suspended with the root in done, a phase no role works. Found by #1347's review, whose test this
// extends.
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
	// ready is a worker of issue running and ready, as it is between two of its turns.
	ready := func(issue string) *supervise.Machine {
		t.Helper()
		token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()}); err != nil {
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
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "icebox"}}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "ev-icebox", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "icebox", Title: root.Title, Rank: "U"}, engine); err != nil {
		t.Fatalf("icebox: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := childWorker.Claim().State; got != supervise.StateQueued {
		t.Errorf("child implementer = %s after its root moved to icebox, want suspended", got)
	}
	if got := rootWorker.Claim().State; got != supervise.StateQueued {
		t.Errorf("root implementer = %s after its root moved to icebox, want suspended", got)
	}
}

// heldImplementer is a claim held after its agent kept dying in a turn of its task: failed, its
// session kept, and the task it was given still pending, marked interrupted.
func heldImplementer(t *testing.T, sup *supervisor, issue record.Issue, kept supervise.Delivery) *supervise.Machine {
	t.Helper()
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed,
		Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", Budgets: supervise.Budgets{Deaths: 3}, Pending: &kept,
	}, "")
	if err != nil {
		t.Fatalf("create the held implementer: %v", err)
	}
	return machine
}

// retryHeldPhase is the start the architect's retry of the held phase writes for the implementer.
func retryHeldPhase(t *testing.T, issue record.Issue) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Task: "Continue Workflow. Reason: retry held phase.", Phase: phase.Implementing, Generation: issue.Generation}, time.Now())
	row.ID = 92
	return row
}

// A claim held after its agent kept dying in a turn of its task keeps that task, and the retry's
// relaunch sends it, behind the sentence saying its turn was interrupted. The architect's retry
// writes a start of its own for the same phase and run: its task would come behind the kept one as
// a second prompt for work already under way, so the row relaunches the claim and delivers nothing.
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

// A held claim can keep a confirmed task only when the write retiring it failed: its turn is over,
// and the relaunch's first decision retires it. The retry's own task then goes in its place, where
// a check made before the relaunch, seeing the task still held, would relaunch the claim with
// nothing to do.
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

// A kept task of another phase or another run is not the retry's work, so the start still hands
// the claim its own task: the delivery waits behind the kept task (the claim refuses a second
// pending one), and the row is retried until it goes.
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

// A failed or retired claim can keep the task of a plan task a later version removed, in the
// phase and run the start of the replacing plan task names: an owner stopped t-pr-b while its
// worker held t-pr-b's resume task, which carries no entry, and a later version gave t-mechanism
// in t-pr-b's place. The start of t-mechanism's step, at a higher entry of that run, is no second
// prompt for the kept work, so the retry relaunches the claim and delivers the start's own task,
// which takes the kept task's place (supervise.Delivery.SupersededByPlanTask). The claim holds
// t-mechanism's start, and nothing of t-pr-b's.
//
// The task-first cases keep the launching-state assertions. The fast-ready cases register and
// report ready inside beforeStartTask, after the retry launches but before Handle receives the
// start's task. In either order only the replacing task may be sent, and its delivery is stored.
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
				Pending: &kept}, "")
			if err != nil {
				t.Fatalf("create the %s implementer: %v", state, err)
			}
			replacing := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
				Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing. Task: t-mechanism.", Phase: phase.Implementing,
				Generation: issue.Generation, Entry: 2, PlanTask: "t-mechanism"}
			// The version that gave t-mechanism in t-pr-b's place started t-mechanism's step: the
			// entry into implementing raised the implementer's entry 2 on that step's run, on this
			// claim, and the start names that task and that entry (workflow's enter, then its
			// startRequest). The outbox holds a start to that exact run (outboxStartStands).
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now()}
				tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: replacing.PlanTask, PlanVersion: 1,
					BlockText: "Build the mechanism.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
				steps := record.NameAgents(nil, nil, nil, []record.PlanStep{{Issue: issue.Key, Generation: issue.Generation,
					Task: replacing.PlanTask, Position: 1, Role: "implementer", Type: "implementation"}})
				return seedRunningPlan(ctx, tx, records, v, tasks, steps,
					map[string]record.RunEntry{replacing.PlanTask: {Entry: replacing.Entry, Task: replacing.Task, Given: replacing.Task}},
					map[string]claim.Token{replacing.PlanTask: token})
			}); err != nil {
				t.Fatalf("give t-mechanism in t-pr-b's place and start its step: %v", err)
			}
			row := mustOutboxRow(t, issue.Key, replacing, time.Now())
			row.ID = 93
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
					machine.Wait()
				}
				prompts := conn.Prompts()
				if len(prompts) != 1 || prompts[0].DeliveryID != "outbox:93" ||
					!strings.HasSuffix(prompts[0].Message, replacing.Task) || strings.Contains(prompts[0].Message, "Task: t-pr-b.") {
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
			machine.Wait()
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

// After a daemon restart the shared implementer claim still has its stored delivery. A's run
// ended and B's stands. A's delivery must not be retried, even if it has the higher entry.
// A named delivery for B still sends B's current text when A has the role's highest entry.
func TestARestartedClaimRetriesOnlyItsOwnStandingPlanTask(t *testing.T) {
	t.Parallel()
	checkRestartedClaimDeliveries(t,
		restartedDeliveryCase{name: "cancelled task has the lower entry", aEntry: 2, bEntry: 3, heldTask: "a"},
		restartedDeliveryCase{name: "cancelled task has the higher entry", aEntry: 3, bEntry: 2, heldTask: "a"},
		restartedDeliveryCase{name: "named live delivery is not the latest of the role", aEntry: 3, bEntry: 2, heldTask: "b"},
	)
}

// An older daemon's delivery names no plan task. On the shared claim neither its zero entry nor
// the claim binds it to one run, and an entry it kept binds it to A's ended run, above B's.
func TestARestartedSharedClaimDoesNotSendAnUnboundLegacyDelivery(t *testing.T) {
	t.Parallel()
	checkRestartedClaimDeliveries(t,
		restartedDeliveryCase{name: "older daemon left the delivery unnamed", aEntry: 3, bEntry: 2},
		restartedDeliveryCase{name: "older daemon left the delivery unnamed at its entry", aEntry: 3, bEntry: 2, unnamedKeepsEntry: true},
	)
}

// An older daemon's delivery that names no plan task still reaches the task it is bound to: on a
// claim that ran the steps of one task only, that task, with or without the entry it kept; on the
// shared claim, the live task whose entry it kept, though cancelled A holds the role's higher
// entry. The restart sends it rather than dropping the claim's own work. The claim of one task is
// the shape such a delivery comes from: an issue of the one default task its seed opened a run of.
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
				Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", GivenEntry: tc.entry}, ""); err != nil {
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
			saved, err := st.EveryClaimOfProject(ctx, "legion")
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
			if err := relaunched(machine); err != nil {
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
	name           string
	aEntry, bEntry int64
	heldTask       string
	// unnamedKeepsEntry keeps A's entry on a delivery that names no plan task.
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
				// This is the migrated shape of a resume delivery from before the task column.
				// Neither the unnamed row nor its zero entry identifies a run.
				held.Entry = 0
			}
			if _, _, err := createPinnedForTest(t, old, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree,
				Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1,
				Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", GivenEntry: held.Entry}, ""); err != nil {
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
			saved, err := st.EveryClaimOfProject(ctx, "legion")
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
			if err := relaunched(machine); err != nil {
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
				// The same claim and connection must send real work. Otherwise zero prompts
				// above could just mean that the restored claim was unable to send anything.
				if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: "outbox:82", Row: 82, Task: bTask,
					PlanTask: "b", Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: issue.Generation,
					Entry: tc.bEntry, ResendEntry: true}); err != nil {
					t.Fatalf("give the shared claim B's own delivery: %v", err)
				}
				machine.Wait()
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

// seedSharedClaimRuns gives both steps the same keyed agent and claim. The entries are independent
// of which run stays open after cancellation.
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
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, cancelled),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskLeft); err != nil {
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
