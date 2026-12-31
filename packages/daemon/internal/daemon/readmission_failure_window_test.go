package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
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
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type todoMoveRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	sup       *supervisor
	rt        *fake.Runtime
	engine    *workflow.Engine
	admission *admit.Admission
	runner    *outbox
	root      record.Issue
	seq       int64
}

func newTodoMoveRig(t *testing.T, root record.Issue, members ...record.Issue) *todoMoveRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, root)
	for _, member := range members {
		putOutboxIssue(t, pool, records, member)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("put slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key),
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "in_progress"}}, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return &todoMoveRig{t: t, ctx: ctx, pool: pool, records: records, sup: sup, rt: rt, engine: engine, admission: admission,
		runner: runner, root: root, seq: root.LastDispatchSeq}
}

func (r *todoMoveRig) failedWithinTheHour(issue string, role claim.Role) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: r.root.Key, Issue: issue, Role: role,
		State: supervise.StateQueued})
	if err != nil {
		r.t.Fatal(err)
	}
	refused := errors.New("the cluster refused the Sandbox")
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	_ = machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token})
	testwait.Returns(r.t, "the decisions in flight of "+string(token)+"'s machine to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 2 {
		r.t.Fatalf("%s is %s counting the failed launches %v, want failed with its hour full", token, c.State, c.LaunchFailureTimes)
	}
	return token, machine
}

func asTheIssueWorkerReads(t *testing.T, pool *store.Pool, fact intake.DispatchIssue) intake.DispatchIssue {
	t.Helper()
	fact.StatusChanged = true
	if recorded := readIssue(t, pool, fact.Key); recorded != nil && recorded.TaskRootNeedsHistory(fact.Seq) {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
	}
	return fact
}

func (r *todoMoveRig) moved(key, parent, status string) {
	r.t.Helper()
	r.seq++
	fact := asTheIssueWorkerReads(r.t, r.pool, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.seq, Type: "issue.updated",
		Status: status, Title: "Workflow", Rank: "U", Parent: parent, HandedOver: status == "todo"})
	applyFact(r.t, r.pool, "dispatch", "ev-"+key+"-"+status+"-"+time.Now().Format(time.RFC3339Nano), fact, r.engine, r.admission)
}

func (r *todoMoveRig) readmitRoot() {
	r.t.Helper()
	r.moved(r.root.Key, "", "backlog")
	r.moved(r.root.Key, "", "todo")
	drainFixtureRank(r.t, r.pool, r.admission, r.runner.dispatch, r.engine, r.admission)
}

func (r *todoMoveRig) onTheStore() *todoMoveRig {
	r.t.Helper()
	st, err := testpg.OpenStore(r.ctx, r.pool.Config().ConnString())
	if err != nil {
		r.t.Fatalf("open the store: %v", err)
	}
	r.t.Cleanup(st.Close)
	if _, err := st.OpenTreeLifecycle(r.ctx, "legion", r.root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("admit the tree of %s: %v", r.root.Key, err)
	}
	r.sup.deps.Store = st
	return r
}

func (r *todoMoveRig) mirrored(key, parent, status string) {
	r.t.Helper()
	r.seq++
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.seq, Type: "issue.updated", Status: status, Title: key,
		Rank: "W", Parent: parent}
	applyFact(r.t, r.pool, "dispatch", "ev-"+key+"-"+status+"-"+time.Now().Format(time.RFC3339Nano), fact,
		blockers.NewMirror(r.records, "LEGION"), r.engine, r.admission)
}

func (r *todoMoveRig) plannedAndStopped() {
	r.t.Helper()
	key, generation := r.root.Key, r.root.Generation
	architect := mustClaimToken(r.t, key, claim.RoleArchitect)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now()},
			[]record.PlanTask{{Issue: key, Generation: generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}},
			[]record.PlanStep{{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
				{Issue: key, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"}})
	}); err != nil {
		r.t.Fatalf("give %s its plan: %v", key, err)
	}
	r.stopped(key, "a", phase.Admitted)
}

func (r *todoMoveRig) stopped(key, task string, from phase.Phase) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	result, err := intake.ApplyFact(r.ctx, r.pool, "api", "stop-"+key+"-"+time.Now().Format(time.RFC3339Nano),
		intake.TaskStopped{Issue: key, Task: task, By: mustClaimToken(r.t, key, claim.RoleArchitect), Generation: issue.Generation}, r.engine, r.admission)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("stop task %s of %s = %+v, %v", task, key, result.Refusal, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	if got := readIssue(r.t, r.pool, key); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != from || got.Hold.Reason != record.HoldTaskStopped {
		r.t.Fatalf("%s stands %s (hold %+v), want held from %s for its stopped task", key, got.Phase, got.Hold, from)
	}
}

func (r *todoMoveRig) failed(machine *supervise.Machine) {
	r.t.Helper()
	c := machine.Claim()
	if _, err := intake.ApplyFact(r.ctx, r.pool, terminalSource, terminalEventID(c, supervise.StateFailed),
		intake.ClaimFailedOf(c, r.sup.deps.Limits), r.engine, r.admission); err != nil {
		r.t.Fatalf("the failure of %s: %v", c.Token, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
}

func (r *todoMoveRig) shown(key, status string) {
	r.t.Helper()
	r.seq++
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.seq, Type: "issue.updated", Status: status, Title: "Workflow",
		Rank: "U", HandedOver: true, DaemonActor: true}
	if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", "ev-"+key+"-shown-"+status+"-"+time.Now().Format(time.RFC3339Nano), fact, r.engine, r.admission); err != nil {
		r.t.Fatalf("%s shown %s: %v", key, status, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
}

func (r *todoMoveRig) wantHeldFrom(key string, from phase.Phase, generation uint64) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, key); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != from || got.Generation != generation {
		r.t.Fatalf("%s stands %s (hold %+v) at generation %d, want held from %s at generation %d", key, got.Phase, got.Hold, got.Generation, from, generation)
	}
}

func (r *todoMoveRig) startFirstPhase(key string) {
	r.t.Helper()
	startFirstPhaseOf(r.t, r.pool, r.engine, key)
}

func startFirstPhaseOf(t *testing.T, pool *store.Pool, engine *workflow.Engine, key string) {
	t.Helper()
	issue := readIssue(t, pool, key)
	if issue == nil || issue.Phase != phase.Admitted {
		t.Fatalf("%s stands %+v, want it admitted for its first phase", key, issue)
	}
	if err := store.TransactScoped(engine.OpenFact(context.Background()), pool, "the first phase's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first phase of %s: %v", key, err)
	}
}

func (r *todoMoveRig) startRow(issue string, role claim.Role) record.OutboxRow {
	r.t.Helper()
	var id int64
	var encoded []byte
	if err := r.pool.QueryRow(r.ctx, `select id, payload from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload->>'role' = $2 order by id desc limit 1`, issue, string(role)).Scan(&id, &encoded); err != nil {
		r.t.Fatalf("read the start of %s's %s: %v", issue, role, err)
	}
	var payload record.SuperviseRequest
	if err := json.Unmarshal(encoded, &payload); err != nil {
		r.t.Fatalf("decode the start of %s's %s: %v", issue, role, err)
	}
	row := mustOutboxRow(r.t, issue, payload, time.Now())
	row.ID = id
	return row
}

func (r *todoMoveRig) run(row record.OutboxRow, attempt int, machine *supervise.Machine) {
	r.t.Helper()
	row.Attempts = attempt
	err := r.runner.execute(r.ctx, row)
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	r.t.Logf("attempt %d of row %d: spawns=%d state=%s failures=%d err=%v", attempt, row.ID, len(r.rt.CallsOf("Spawn")),
		machine.Claim().State, len(machine.Claim().LaunchFailureTimes), err)
}

func wantHeld(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	if wake := machine.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("%s holds the wake %+v, want its launch held for its failed launches", machine.Claim().Token, wake)
	}
}

func wantLaunchedAfresh(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	c := machine.Claim()
	if c.State != supervise.StateLaunching || c.Locator == nil || len(c.LaunchFailureTimes) != 0 {
		t.Fatalf("%s is %s over %+v counting the failed launches %v, want launching a process with none counted", c.Token, c.State, c.Locator, c.LaunchFailureTimes)
	}
	if wake := machine.View().WakeWaiting; wake != nil && wake.Kind == supervise.WakeLaunchHeld {
		t.Fatalf("%s holds the wake %+v, want no launch held", c.Token, wake)
	}
}

func heldRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Workflow", Phase: phase.Held, Hold: &record.Hold{From: phase.Planning}, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
}

func TestAReadmissionsStartAttemptedThreeTimesLaunchesItsClaimOnce(t *testing.T) {
	t.Parallel()
	r := newTodoMoveRig(t, heldRoot())
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RoleArchitect)
	refused := errors.New("the cluster refused the Sandbox again")
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})

	r.readmitRoot()
	row := r.startRow(r.root.Key, claim.RoleArchitect)
	for attempt := range 3 {
		r.run(row, attempt, machine)
	}

	if got := len(r.rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("one re-admission's start launched the architect %d times in all, want 4: the 2 that filled the hour and the 2 of the one launch the re-admission made", got)
	}
	wantHeld(t, machine)

	r.readmitRoot()
	r.run(r.startRow(r.root.Key, claim.RoleArchitect), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 5 {
		t.Fatalf("the later re-admission's start left the architect at %d launches, want 5", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAReadmissionReleasesALaunchAlreadyHeldForItsFailedLaunches(t *testing.T) {
	t.Parallel()
	r := newTodoMoveRig(t, heldRoot())
	token, machine := r.failedWithinTheHour(r.root.Key, claim.RoleArchitect)
	if err := machine.Handle(r.ctx, supervise.RequestRetry{Claim: token}); err != nil {
		t.Fatalf("the workflow's retry of the failed architect: %v", err)
	}
	testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
	wantHeld(t, machine)

	r.readmitRoot()
	r.run(r.startRow(r.root.Key, claim.RoleArchitect), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the architect was launched %d times in all, want 3: the re-admission releases its hold", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAReadmissionResetsTheRootsFirstPhaseWorker(t *testing.T) {
	t.Parallel()
	r := newTodoMoveRig(t, heldRoot())
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)

	r.readmitRoot()
	if reopened := readIssue(t, r.pool, r.root.Key); reopened.Generation != 2 || reopened.Phase != phase.Admitted {
		t.Fatalf("the re-admitted root stands %s at generation %d, want admitted at generation 2", reopened.Phase, reopened.Generation)
	}
	r.startFirstPhase(r.root.Key)
	r.run(r.startRow(r.root.Key, claim.RolePlanner), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the root's planner was launched %d times in all, want 3: the re-admission's first phase resets its hour", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAChildMovedBackToTodoResetsItsClaims(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	done := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key,
		Parent: &parent, Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 5}
	r := newTodoMoveRig(t, root, done)
	_, architect := r.failedWithinTheHour(child, claim.RoleArchitect)
	_, planner := r.failedWithinTheHour(child, claim.RolePlanner)

	confirmOutboxNeverMerged(t, r.pool, child)
	r.moved(child, root.Key, "todo")
	if reentered := readIssue(t, r.pool, child); reentered.Generation != 2 || reentered.Phase != phase.Admitted {
		t.Fatalf("the child moved back to todo stands %s at generation %d, want admitted at generation 2", reentered.Phase, reentered.Generation)
	}
	r.startFirstPhase(child)
	r.run(r.startRow(child, claim.RoleArchitect), 0, architect)
	r.run(r.startRow(child, claim.RolePlanner), 0, planner)

	if got := len(r.rt.CallsOf("Spawn")); got != 6 {
		t.Fatalf("the child's architect and planner were launched %d times in all, want 6: 2 each that filled their hours and 1 each the re-admission made", got)
	}
	wantLaunchedAfresh(t, architect)
	wantLaunchedAfresh(t, planner)
}

func TestAStoppedRootMovedBackToTodoLaunchesItsFirstStepsWorkerEachTime(t *testing.T) {
	t.Parallel()
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)
	r.failed(machine)
	r.stopped(r.root.Key, stepplan.DefaultTask, phase.Planning)
	r.wantHeldFrom(r.root.Key, phase.Planning, 1)
	refused := errors.New("the cluster refused the Sandbox again")
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})

	r.moved(r.root.Key, "", "todo")
	if released := readIssue(t, r.pool, r.root.Key); released.Phase != phase.Planning || released.Hold != nil || released.Generation != 1 {
		t.Fatalf("the root after the todo stands %s (hold %+v) at generation %d, want planning released at generation 1", released.Phase, released.Hold, released.Generation)
	}
	r.run(r.startRow(r.root.Key, claim.RolePlanner), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("the planner was launched %d times in all, want 4: the 2 that filled the hour and the 2 of the launch the todo made at once", got)
	}
	if c := machine.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 2 {
		t.Fatalf("%s is %s counting the failed launches %v, want failed with the hour the todo started over full again", c.Token, c.State, c.LaunchFailureTimes)
	}

	r.shown(r.root.Key, "in_progress")
	r.failed(machine)
	r.stopped(r.root.Key, stepplan.DefaultTask, phase.Planning)
	r.wantHeldFrom(r.root.Key, phase.Planning, 1)
	r.moved(r.root.Key, "", "todo")
	r.run(r.startRow(r.root.Key, claim.RolePlanner), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 5 {
		t.Fatalf("the second todo left the planner at %d launches, want 5", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAStoppedRootMovedBackToTodoUnderOpenChildrenLaunchesItsWorkerAtTheReturn(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)
	r.failed(machine)
	r.stopped(r.root.Key, stepplan.DefaultTask, phase.Planning)
	r.wantHeldFrom(r.root.Key, phase.Planning, 1)
	r.mirrored(child, r.root.Key, "backlog")

	r.moved(r.root.Key, "", "todo")
	if waiting := readIssue(t, r.pool, r.root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil ||
		waiting.ChildrenWait.Start != phase.Planning || waiting.Generation != 1 {
		t.Fatalf("the root after the todo stands %s holding %+v at generation %d, want awaiting_children holding planning at generation 1",
			waiting.Phase, waiting.ChildrenWait, waiting.Generation)
	}
	r.mirrored(child, r.root.Key, "done")
	if back := readIssue(t, r.pool, r.root.Key); back.Phase != phase.Planning {
		t.Fatalf("the root after its last child closed stands %s, want planning, back from awaiting_children", back.Phase)
	}
	r.run(r.startRow(r.root.Key, claim.RolePlanner), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the planner was launched %d times in all, want 3: the 2 that filled the hour and the 1 the return of the todo's start made at once", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAStoppedRootMovedBackToTodoWhoseChildOpensBeforeItsStartRunsLaunchesItAtTheReturn(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)
	r.failed(machine)
	r.stopped(r.root.Key, stepplan.DefaultTask, phase.Planning)
	r.wantHeldFrom(r.root.Key, phase.Planning, 1)

	r.moved(r.root.Key, "", "todo")
	released := r.startRow(r.root.Key, claim.RolePlanner)
	r.mirrored(child, r.root.Key, "backlog")
	if waiting := readIssue(t, r.pool, r.root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil ||
		waiting.ChildrenWait.Start != phase.Planning {
		t.Fatalf("the root after its child opened stands %s holding %+v, want awaiting_children holding planning", waiting.Phase, waiting.ChildrenWait)
	}
	r.mirrored(child, r.root.Key, "done")
	returned := r.startRow(r.root.Key, claim.RolePlanner)
	if returned.ID == released.ID {
		t.Fatalf("the root's return out of awaiting_children queued no start of its planner, want one")
	}
	r.run(returned, 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the planner was launched %d times in all, want 3: the 2 that filled the hour and the 1 the return of the todo's start made at once", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAStoppedTaskOfAHeldRootMovedBackToTodoLaunchesItsFirstStepAtOnce(t *testing.T) {
	t.Parallel()
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Admitted, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	r.plannedAndStopped()
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RoleImplementer)

	r.moved(r.root.Key, "", "todo")
	if waiting := readIssue(t, r.pool, r.root.Key); waiting.Phase != phase.Admitted || waiting.Hold != nil || waiting.Generation != 1 {
		t.Fatalf("the root after the todo stands %s (hold %+v) at generation %d, want admitted with no hold at generation 1",
			waiting.Phase, waiting.Hold, waiting.Generation)
	}
	r.startFirstPhase(r.root.Key)
	r.run(r.startRow(r.root.Key, claim.RoleImplementer), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the implementer was launched %d times in all, want 3: the 2 that filled the hour and the 1 the todo's first step made at once", got)
	}
	wantLaunchedAfresh(t, machine)
}

func TestAReadmissionAClaimTookIsNotTakenAgainAfterAnother(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	done := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key,
		Parent: &parent, Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 5}
	r := newTodoMoveRig(t, root, done).onTheStore()
	_, architect := r.failedWithinTheHour(child, claim.RoleArchitect)
	refused := errors.New("the cluster refused the Sandbox again")

	confirmOutboxNeverMerged(t, r.pool, child)
	r.moved(child, root.Key, "todo")
	childSeq := r.seq
	r.startFirstPhase(child)
	childs := r.startRow(child, claim.RoleArchitect)
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.run(childs, 0, architect)
	if got := len(r.rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("the child's re-admission launched its architect to %d launches in all, want 4", got)
	}

	var rereadChild bool
	r.admission.UseTaskReader(func(key string) {
		rereadChild = rereadChild || key == child
	})
	r.readmitRoot()
	reopened := readIssue(t, r.pool, root.Key)
	readmission := reopened.Readmitted()
	if readmission == nil || readmission.Seq != r.seq {
		t.Fatalf("the root after its todo has re-admission %+v, want sequence %d", readmission, r.seq)
	}
	if !rereadChild {
		t.Fatalf("the root's re-admission did not request a reread of %s", child)
	}
	if latest := r.startRow(child, claim.RoleArchitect); latest.ID != childs.ID {
		t.Fatalf("the root's re-admission queued architect start %d for %s, want only a task reread", latest.ID, child)
	}

	member := readIssue(t, r.pool, child)
	carried := mustOutboxRow(t, child, record.SuperviseRequest{Op: "start", Tree: member.Tree, Role: claim.RoleArchitect,
		Generation: member.ArchitectGeneration(), Readmission: readmission}, time.Now())
	enqueueOutbox(t, r.pool, r.records, carried)
	roots := r.startRow(child, claim.RoleArchitect)
	if roots.ID <= childs.ID {
		t.Fatalf("the carried start is row %d, want a new row after %d", roots.ID, childs.ID)
	}
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.run(roots, 0, architect)
	if got := len(r.rt.CallsOf("Spawn")); got != 6 {
		t.Fatalf("the carried start under the root's re-admission launched the child's architect to %d launches in all, want 6", got)
	}

	r.run(childs, 1, architect)

	if got := len(r.rt.CallsOf("Spawn")); got != 6 {
		t.Fatalf("the child's re-admission's start, attempted again after the root's, launched the architect to %d launches, want 6: it took that re-admission already", got)
	}
	wantHeld(t, architect)
	if took := architect.Claim().Readmissions; took[child] != childSeq || took[root.Key] != readmission.Seq {
		t.Fatalf("the architect took re-admissions %v, want %s at %d and %s at %d", took, child, childSeq, root.Key, readmission.Seq)
	}
}

func TestTheReviveOfAnArchitectRunningWhenItsChildWasMovedBackToTodoResetsNothing(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	engine := rig.handlers[1].(*workflow.Engine)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.apply("release", asTheIssueWorkerReads(t, rig.pool, intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: doorRootArchitect.ID}))
	startFirstPhaseOf(t, rig.pool, engine, doorChild)
	rig.drain()
	architect := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()

	rig.apply("in-progress-shown", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "in_progress", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, DaemonActor: true})
	rig.apply("person-todo", asTheIssueWorkerReads(t, rig.pool, intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: "a-person"}))
	startFirstPhaseOf(t, rig.pool, engine, doorChild)
	child := readIssue(t, rig.pool, doorChild)
	readmitted := child.Readmitted()
	if child.Generation != 2 || readmitted == nil || child.Phase != phase.Planning {
		t.Fatalf("the child moved back to todo stands %s at generation %d re-admitted by %+v, want planning at generation 2 under its re-admission",
			child.Phase, child.Generation, readmitted)
	}
	rig.drain()
	running := architect.Claim()
	if !supervise.SaidReady(running.State) || running.Locator == nil {
		t.Fatalf("the child's architect after the re-admission's start is %s over %+v, want it still running its process", running.State, running.Locator)
	}

	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	_ = architect.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *running.Locator, Kind: runtime.Gone, At: time.Now()}})
	testwait.Returns(t, "the child's architect's machine's decisions in flight to end", architect.Wait)
	if c := architect.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 2 {
		t.Fatalf("the child's architect after its death and the refused relaunch is %s counting the failed launches %v, want failed with its hour full",
			c.State, c.LaunchFailureTimes)
	}
	rig.drain()
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the failure queued %d starts of the child's architect, want one retry", starts)
	}

	called := len(rig.rt.Calls())
	rig.complete("planned", intake.HandoffComplete{Issue: doorChild, Role: claim.RolePlanner, Claim: mustClaimToken(t, doorChild, claim.RolePlanner),
		Generation: child.Generation, Summary: "the plan", HandoffRecord: "plan-1", HandoffVersion: 1})
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Implementing || got.Generation != child.Generation {
		t.Fatalf("the child after its planner's completion stands %s at generation %d, want implementing at generation %d", got.Phase, got.Generation, child.Generation)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's move into implementing left %d starts of its failed architect, want the retry already queued", starts)
	}
	rig.drain()

	if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
		t.Fatalf("the retry launched the child's architect %+v, want nothing while its two failed launches still fill the window", launches)
	}
	if c := architect.Claim(); c.State != supervise.StateFailed || c.Session != running.Session || len(c.LaunchFailureTimes) != 2 ||
		!c.Readmissions.Took(supervise.Readmission{Issue: readmitted.Issue, Seq: readmitted.Seq}) {
		t.Fatalf("the child's architect is %s on session %q, counts the failed launches %v and took the re-admissions %v, want failed on %q with the 2 failures since the move and %+v taken",
			c.State, c.Session, c.LaunchFailureTimes, c.Readmissions, running.Session, *readmitted)
	}
}

func TestAFailedChildArchitectHasOneRetryAcrossEarlierStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		retries bool
		task    string
	}{
		{name: "the original row finishes"},
		{name: "the original row backs off", retries: true},
		{name: "the original row still owes its task", retries: true, task: "Check the child's open test cases."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
			child := root
			child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
			rig := newTodoMoveRig(t, root, child).onTheStore()
			outboxTreeStore(t, rig.pool, child.Key)
			planner := mustClaimToken(t, child.Key, claim.RolePlanner)
			locator, err := rig.rt.Spawn(rig.ctx, runtime.SpawnSpec{
				Claim: planner, Tree: child.Key, Issue: child.Key, Role: claim.RolePlanner, Generation: 1, TaskScope: true,
			})
			if err != nil {
				t.Fatalf("launch the child task's planner: %v", err)
			}
			turn := time.Now().UTC().Truncate(time.Microsecond)
			worker, _, err := createPinnedForTest(t, rig.sup, rig.ctx, supervise.Claim{
				Token: planner, Project: "legion", Tree: child.Key, Issue: child.Key, Role: claim.RolePlanner,
				State: supervise.StateWorking, Generation: 1, Session: "ses-child-planner", Locator: &locator, LastTurnStart: turn,
			})
			if err != nil {
				t.Fatalf("record the planner working in its own tree: %v", err)
			}
			clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
			rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
			rig.sup.deps.Limits.LaunchFailures = 2
			firstRefusal := clock.Now().Add(-2 * time.Minute)
			due := firstRefusal.Add(time.Hour)
			start := record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect, Generation: child.Generation, Task: tc.task}
			original := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, child.Key, start, time.Now().Add(-time.Minute)))
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2, LastStartRow: original.ID,
				Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: clock.Now(),
				Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			factID := terminalEventID(failed, failed.State)
			fact := intake.ClaimFailedOf(failed, rig.sup.deps.Limits)
			applyFact(t, rig.pool, terminalSource, factID, fact, rig.engine)
			var replacement int64
			if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and (payload->>'retryFailedLaunch')::bigint = $2`,
				child.Key, int64(failed.Generation)).Scan(&replacement); err != nil {
				t.Fatalf("find the start for the failed launch: %v", err)
			}
			drain := func() {
				t.Helper()
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatal("the child's lifecycle lane did not drain")
				}
			}
			drain()
			if got := machine.Claim().Generation; got != failed.Generation {
				t.Fatalf("the retry started generation %d while the original row was leased, want failed generation %d", got, failed.Generation)
			}
			if tc.retries {
				err = rig.runner.retry(rig.ctx, original, errors.New("the launcher refused the process"))
			} else {
				err = rig.runner.finish(rig.ctx, original, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			clock.advance(due.Sub(clock.Now()) - time.Millisecond)
			drain()
			if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("the architect before its launch window expires = %+v, want the same failed launch and no process", got)
			}
			var nextAt time.Time
			if err := rig.pool.QueryRow(rig.ctx, `select next_at from outbox where id = $1`, replacement).Scan(&nextAt); err != nil || !nextAt.Equal(due) {
				t.Fatalf("the saved retry schedules row %d at %s before release, want %s: %v", replacement, nextAt, due, err)
			}
			clock.advance(due.Sub(clock.Now()))
			drain()
			got := machine.Claim()
			if got.Generation != failed.Generation+1 || got.Locator == nil || got.State != supervise.StateLaunching {
				t.Fatalf("the claim after the retry deadline = %+v, want a process in generation %d", got, failed.Generation+1)
			}
			if got.LastStartRow != replacement {
				t.Fatalf("row %d launched the replacement; want only the retry row %d to launch it", got.LastStartRow, replacement)
			}
			applyFact(t, rig.pool, terminalSource, factID, fact, rig.engine)
			var lastDue *time.Time
			if err := rig.pool.QueryRow(rig.ctx, `select max(next_at) from outbox
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, child.Key).Scan(&lastDue); err != nil {
				t.Fatalf("read when the remaining start is due: %v", err)
			}
			if lastDue != nil {
				clock.advance(max(0, lastDue.Sub(clock.Now())))
				drain()
			}
			pending := machine.Claim().Pending
			if tc.task != "" && (pending == nil || pending.Task != tc.task || pending.Generation != child.Generation) {
				t.Fatalf("the recovered architect holds %+v, want the original task on workflow generation %d", pending, child.Generation)
			}
			if got := launchesSince(rig.rt, failed.Token, 0); len(got) != 1 || got[0].Method != "Spawn" {
				t.Fatalf("the original start and its successor launched the architect %+v, want one spawn", got)
			}
			got = worker.Claim()
			openTurn, open := got.OpenTurn()
			if got.State != supervise.StateWorking || got.Locator == nil || got.Locator.Incarnation != locator.Incarnation ||
				got.Generation != 1 || got.Session != "ses-child-planner" || !open || !openTurn.Equal(turn) {
				t.Fatalf("the planner after its architect's retry = %+v, want the same session and process still in its turn", got)
			}
			for _, call := range rig.rt.CallsOf("Stop") {
				if call.Locator.Claim == planner {
					t.Fatalf("the architect's retry stopped the planner's process: %+v", call)
				}
			}
			if got := launchesSince(rig.rt, planner, 1); len(got) != 0 {
				t.Fatalf("the architect's retry relaunched the planner: %+v", got)
			}
			if left := startRowsOf(t, rig.pool, child.Key); len(left) != 0 {
				t.Fatalf("start rows after the replacement = %v, want none", left)
			}
		})
	}
}

func TestAStartThatCarriesWorkRelaunchesAFailedChildArchitectThatHasNoRetryQueued(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
	rig := newTodoMoveRig(t, root, child).onTheStore()
	outboxTreeStore(t, rig.pool, child.Key)
	clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
	rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
	rig.sup.deps.Limits.LaunchFailures = 2
	firstRefusal := clock.Now().Add(-2 * time.Hour)
	failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
		Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
		Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: firstRefusal.Add(time.Minute),
		Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
	machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
	if err != nil {
		t.Fatal(err)
	}
	const task = "Your wait ended. Read the ask and continue the work."
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child.Key,
		record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect, Generation: child.Generation, Task: task}, clock.Now()))
	if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
		t.Fatal("the child's lifecycle lane did not drain")
	}

	got := machine.Claim()
	if got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 || got.Locator == nil || got.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the failed architect after the start = %+v, want a process in generation %d with fresh budgets", got, failed.Generation+1)
	}
	if launches := launchesSince(rig.rt, failed.Token, 0); len(launches) != 1 {
		t.Fatalf("the start launched the architect %+v, want one launch", launches)
	}
	if got.Pending == nil || got.Pending.Task != task {
		t.Fatalf("the relaunched architect holds %+v, want the start's work", got.Pending)
	}
	if left := startRowsOf(t, rig.pool, child.Key); len(left) != 0 {
		t.Fatalf("start rows after the relaunch = %v, want none", left)
	}
}

func TestAStartThatCarriesWorkRelaunchesAFailedChildArchitectWithTaskLaunchHistory(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name   string
		seeded bool
	}{{name: "no task launch"}, {name: "an ended task launch", seeded: true}} {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
			child := root
			child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
			rig := newTodoMoveRig(t, root, child).onTheStore()
			outboxTreeStore(t, rig.pool, child.Key)
			clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
			rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
			rig.sup.deps.Limits.LaunchFailures = 2
			rig.sup.deps.TaskClaim = func(ctx context.Context, token claim.Token) (bool, error) {
				return store.TaskClaimHeld(ctx, rig.pool, token)
			}
			holds := openOutboxStore(t, rig.pool)
			rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
				return childArchitectRetryHolds(ctx, holds, c, generation)
			}
			firstRefusal := clock.Now().Add(-2 * time.Hour)
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: "the launcher refused the process", FailureCause: supervise.CauseLaunchRefused, FailedAt: firstRefusal.Add(time.Minute),
				Budgets: supervise.Budgets{LaunchFailures: 2}, LaunchFailureTimes: []time.Time{firstRefusal, firstRefusal.Add(time.Minute)}}
			if history.seeded {
				if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, child.Key); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, ended_at)
						select $1, 'owner', gen_random_uuid(), 1, $2, team_run, now() from task_issue_custody where issue = $1`, child.Key, string(failed.Token))
					return err
				}); err != nil {
					t.Fatalf("seed the ended task launch: %v", err)
				}
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			const task = "Your wait ended. Read the ask and continue the work."
			enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child.Key,
				record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect, Generation: child.Generation, Task: task}, clock.Now()))
			if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
				t.Fatal("the child's lifecycle lane did not drain")
			}
			got := machine.Claim()
			if got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 || got.Locator == nil {
				t.Fatalf("the failed architect after the start = %+v, want a process in generation %d", got, failed.Generation+1)
			}
			if launches := launchesSince(rig.rt, failed.Token, 0); len(launches) != 1 {
				t.Fatalf("the start launched the architect %+v, want one launch", launches)
			}
			if got.Pending == nil || got.Pending.Task != task {
				t.Fatalf("the relaunched architect holds %+v, want the start's work", got.Pending)
			}
		})
	}
}

func TestAFailedChildArchitectWhoseFailureChargedNoLaunchFailureIsRetriedAfterAnIncreasingDelay(t *testing.T) {
	t.Parallel()
	const tooLarge = "launch refused, charged no launch failure: the architect's system prompt is too large"
	const provider = "a provider error that cannot clear ended the turn: invalid_api_key"
	for _, tc := range []struct {
		name      string
		cause     supervise.FailureCause
		failure   string
		retriedAt []time.Duration
		wantDelay time.Duration
	}{
		{name: "a system prompt too large to launch, no retry before it", cause: supervise.CauseLaunchRefused,
			failure: tooLarge, wantDelay: 2 * time.Second},
		{name: "a permanent provider error, one retry in the hour before it", cause: supervise.CauseProviderError,
			failure: provider, retriedAt: []time.Duration{-time.Minute}, wantDelay: 4 * time.Second},
		{name: "a permanent provider error, three retries in the hour before it", cause: supervise.CauseProviderError,
			failure: provider, retriedAt: []time.Duration{-50 * time.Minute, -10 * time.Minute, -time.Second}, wantDelay: 16 * time.Second},
		{name: "a system prompt too large to launch, seven retries in the hour before it", cause: supervise.CauseLaunchRefused,
			failure: tooLarge, retriedAt: []time.Duration{-7 * time.Minute, -6 * time.Minute, -5 * time.Minute, -4 * time.Minute,
				-3 * time.Minute, -2 * time.Minute, -time.Minute}, wantDelay: 64 * time.Second},
		{name: "a permanent provider error, its retries more than an hour before it", cause: supervise.CauseProviderError,
			failure: provider, retriedAt: []time.Duration{-2 * time.Hour, -time.Hour}, wantDelay: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
			child := root
			child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
			rig := newTodoMoveRig(t, root, child).onTheStore()
			outboxTreeStore(t, rig.pool, child.Key)
			clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
			rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
			rig.sup.deps.Timeouts.LaunchBackoff = 2 * time.Second
			failedAt := clock.Now()
			failed := supervise.Claim{Token: mustClaimToken(t, child.Key, claim.RoleArchitect), Project: "legion", Tree: root.Key,
				Issue: child.Key, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
				Failure: tc.failure, FailureCause: tc.cause, FailedAt: failedAt}
			for _, ago := range tc.retriedAt {
				failed.ChildArchitectRetryTimes = append(failed.ChildArchitectRetryTimes, failedAt.Add(ago))
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State),
				intake.ClaimFailedOf(failed, rig.sup.deps.Limits), rig.engine)
			if starts := startRowsOf(t, rig.pool, child.Key); len(starts) != 1 {
				t.Fatalf("the failure queued the starts %v, want one retry", starts)
			}
			drain := func(at time.Time) {
				t.Helper()
				clock.advance(at.Sub(clock.Now()))
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatalf("the child's lifecycle lane did not drain at %s", at)
				}
			}
			drain(failedAt.Add(tc.wantDelay - time.Microsecond))
			if got := machine.Claim(); got.State != supervise.StateFailed || len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("%s after its failure the architect is %s with launches %+v, want still failed and no launch until %s",
					tc.wantDelay-time.Microsecond, got.State, launchesSince(rig.rt, failed.Token, 0), tc.wantDelay)
			}
			drain(failedAt.Add(tc.wantDelay))
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("%s after its failure the architect is %+v with launches %+v, want one launch in generation %d",
					tc.wantDelay, got, launchesSince(rig.rt, failed.Token, 0), failed.Generation+1)
			}
			retriedAt := failedAt.Add(tc.wantDelay)
			var wantRetries []time.Time
			for _, at := range failed.ChildArchitectRetryTimes {
				if retriedAt.Sub(at) < time.Hour {
					wantRetries = append(wantRetries, at)
				}
			}
			wantRetries = append(wantRetries, retriedAt)
			if got := machine.Claim().ChildArchitectRetryTimes; !slices.EqualFunc(got, wantRetries, time.Time.Equal) {
				t.Fatalf("the retried architect records the retries %v, want %v: those of the last hour and this one", got, wantRetries)
			}
		})
	}
}
