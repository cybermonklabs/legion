package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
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

// moved applies a person's Dispatch status event as the daemon's task path hands it to the workflow. For a
// handed-over root that has run, that path first reads the root's Dispatch history since its last recorded event
// and finds no close it did not see (task_reconcile.go applyLifecycle), and the workflow takes a park or a todo of
// such a root only with that read (Engine.TaskRootStatusWaitsForHistory).
func (r *todoMoveRig) moved(key, parent, status string) {
	r.t.Helper()
	r.seq++
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.seq, Type: "issue.updated", Status: status, Title: "Workflow",
		Rank: "U", Parent: parent, HandedOver: status == "todo"}
	if recorded := readIssue(r.t, r.pool, key); parent == "" && recorded != nil && recorded.TaskRootNeedsHistory(fact.Seq) {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
	}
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

func (r *todoMoveRig) startFirstPhase(key string) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	if issue == nil || issue.Phase != phase.Admitted {
		r.t.Fatalf("%s stands %+v, want it admitted for its first phase", key, issue)
	}
	if err := store.TransactScoped(r.engine.OpenFact(r.ctx), r.pool, "the first phase's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return r.engine.SettleFact(ctx, tx)
	}); err != nil {
		r.t.Fatalf("start the first phase of %s: %v", key, err)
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

// A person's backlog stops the root and a person's todo resumes it (spec R36, spec.md:293-295). Both go
// through the task workflow's lifecycle path, and the root's worker comes by task launch on the attempt
// Dispatch makes after the todo. Each todo starts the worker's failed-launch hour over: the hour its
// launches filled before the stop holds nothing back, so the todo's attempt launches it at once.
func TestAStoppedRootMovedBackToTodoLaunchesItsFirstStepsWorkerEachTime(t *testing.T) {
	t.Parallel()
	r := newTodoTaskRig(t)
	r.failedWithinTheHour()
	r.stopByPerson()
	refused := errors.New("the cluster refused the Sandbox again")
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})

	r.todoByPerson()
	r.take()
	r.launch()
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("the worker was launched %d times in all, want 4: the 2 that filled the hour and the 2 of the attempt the todo made", got)
	}
	if c := r.worker().Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 2 {
		t.Fatalf("%s is %s counting the failed launches %v, want failed with the hour the todo started over full again", c.Token, c.State, c.LaunchFailureTimes)
	}

	r.stopByPerson()
	r.todoByPerson()
	r.take()
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 5 {
		t.Fatalf("the second todo left the worker at %d launches, want 5", got)
	}
	wantLaunchedAfresh(t, r.worker())
}

// Dispatch holds a root's task while the root has an open child. A todo on the stopped root under an
// open child takes nothing; when the last child closes, Dispatch makes the task ready and the worker
// launches at once, its failed-launch hour started over by the todo.
func TestAStoppedRootMovedBackToTodoUnderOpenChildrenLaunchesItsWorkerAtTheReturn(t *testing.T) {
	t.Parallel()
	r := newTodoTaskRig(t)
	r.failedWithinTheHour()
	r.stopByPerson()

	r.todoByPerson()
	r.notReady("the todo under an open child")
	r.take()
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the worker was launched %d times in all, want 3: the 2 that filled the hour and the 1 at the return from the open child", got)
	}
	wantLaunchedAfresh(t, r.worker())
}

// The todo's attempt is taken, and a child opens before it launches: Dispatch takes back the attempt's
// launch readiness, and the attempt launches nothing. When the child closes, the attempt launches the
// worker at once.
func TestAStoppedRootMovedBackToTodoWhoseChildOpensBeforeItsStartRunsLaunchesItAtTheReturn(t *testing.T) {
	t.Parallel()
	r := newTodoTaskRig(t)
	r.failedWithinTheHour()
	r.stopByPerson()

	r.todoByPerson()
	r.take()
	r.notLaunchReady("the child that opened before the todo's attempt launched")
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the worker was launched %d times in all, want 3: the 2 that filled the hour and the 1 at the return from the open child", got)
	}
	wantLaunchedAfresh(t, r.worker())
}

const todoTask = "build"

// todoTaskRig runs a handed-over root's first task through the task workflow. A person's backlog and
// todo are moves on a Dispatch board that the lifecycle path (taskIssueQueue.applyLifecycle) reads, and
// the task's worker comes by task launch (workflowRuntime.launchSelectedTask) on the attempts Dispatch
// grants.
type todoTaskRig struct {
	t          *testing.T
	ctx        context.Context
	root       string
	st         *store.Store
	rt         *fake.Runtime
	sup        *supervisor
	board      *lifecycleBoard
	w          *workflowRuntime
	queue      *taskIssueQueue
	snapshot   dispatch.WorkflowSnapshot
	definition dispatch.WorkflowTask
	attempt    dispatch.WorkflowAttempt
	revision   int64
}

func newTodoTaskRig(t *testing.T) *todoTaskRig {
	t.Helper()
	ctx := t.Context()
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, root)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("put slot: %v", err)
	}
	st := outboxTreeStore(t, pool, root.Key)
	issues := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	issues.rt.Now = clock.Now
	issues.sup.store, issues.sup.deps.Store = st, st
	issues.sup.deps.Clock, issues.sup.deps.TaskClaim, issues.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	issues.sup.deps.Specs = specs{project: issues.project, stateDir: t.TempDir(), prompts: composer}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	workspace := "worktree"
	board := newLifecycleBoard("LEGION")
	board.placement = report.Placement{Workspace: workspace, PlaceKey: root.Key + "/" + todoTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: issues.project,
		outbox: &outbox{supervisor: issues.sup}, records: records, log: quietLogger(), now: time.Now}
	return &todoTaskRig{t: t, ctx: ctx, root: root.Key, st: st, rt: issues.rt, sup: issues.sup, board: board, w: w,
		queue: &taskIssueQueue{work: w, lifecycleHandlers: admit.Handlers(records, "LEGION", engine, admission)},
		snapshot: dispatch.WorkflowSnapshot{Issue: root.Key, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
			PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}},
		definition: dispatch.WorkflowTask{ID: todoTask, Role: "implementer", Agent: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}
}

// worker is the claim the root's task launches on every attempt: the task's agent on the root.
func (r *todoTaskRig) worker() *supervise.Machine {
	r.t.Helper()
	token, err := claim.AgentToken(r.w.projectID, r.root, claim.Agent(r.definition.Agent))
	if err != nil {
		r.t.Fatal(err)
	}
	machine, unpin, found, err := r.sup.MachineOf(r.ctx, token)
	if err != nil || !found {
		r.t.Fatalf("%s has no worker claim %s: %v", r.root, token, err)
	}
	r.t.Cleanup(unpin)
	return machine
}

// take is the roster pass over the root's task when Dispatch makes it ready: the daemon takes it, and
// Dispatch grants a new attempt.
func (r *todoTaskRig) take() {
	r.t.Helper()
	r.revision++
	granted := len(r.board.granted())
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: todoTask, Ready: true, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("take the root's ready task: %v", err)
	}
	grants := r.board.granted()
	if len(grants) != granted+1 {
		r.t.Fatalf("the roster pass over the root's ready task took %d new attempts, want 1", len(grants)-granted)
	}
	team, err := r.st.TaskTeamRun(r.ctx, r.root)
	if err != nil || team == "" {
		r.t.Fatalf("the root's task team = %q, %v", team, err)
	}
	r.attempt = dispatch.WorkflowAttempt{ID: grants[granted], TaskKey: todoTask, TeamRun: team, Current: true, Definition: r.definition}
	r.snapshot.Attempts = []dispatch.WorkflowAttempt{r.attempt}
}

// launch is the roster pass over the attempt taken last, once Dispatch holds it ready to launch.
func (r *todoTaskRig) launch() {
	r.t.Helper()
	r.revision++
	err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: todoTask, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID, LaunchReady: true, ReadinessRevision: r.revision})
	r.t.Logf("launch of attempt %s returned %v", r.attempt.ID, err)
	machine := r.worker()
	testwait.Returns(r.t, "the worker's decisions in flight to end", machine.Wait)
	c := machine.Claim()
	r.t.Logf("launch of attempt %s: spawns=%d state=%s failures=%d err=%v", r.attempt.ID, len(r.rt.CallsOf("Spawn")), c.State,
		len(c.LaunchFailureTimes), err)
}

// notReady is the roster pass over the root's task while Dispatch holds it: it takes nothing.
func (r *todoTaskRig) notReady(while string) {
	r.t.Helper()
	r.revision++
	spawns, granted := len(r.rt.CallsOf("Spawn")), len(r.board.granted())
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: todoTask, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("the roster pass over the root's held task after %s: %v", while, err)
	}
	if len(r.rt.CallsOf("Spawn")) != spawns || len(r.board.granted()) != granted {
		r.t.Fatalf("after %s, the roster pass over the root's held task took or launched it", while)
	}
}

// notLaunchReady is the roster pass over the attempt taken last while Dispatch holds its launch: it
// launches nothing.
func (r *todoTaskRig) notLaunchReady(while string) {
	r.t.Helper()
	r.revision++
	spawns := len(r.rt.CallsOf("Spawn"))
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: todoTask, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("the roster pass over the held attempt after %s: %v", while, err)
	}
	if got := len(r.rt.CallsOf("Spawn")); got != spawns {
		r.t.Fatalf("after %s, the held attempt launched the worker", while)
	}
}

// failedWithinTheHour launches the first attempt's worker twice and has the cluster refuse both: the
// worker fails with its failed-launch hour full.
func (r *todoTaskRig) failedWithinTheHour() {
	r.t.Helper()
	refused := errors.New("the cluster refused the Sandbox")
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.take()
	r.launch()
	r.launch()
	if c := r.worker().Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 2 || len(r.rt.CallsOf("Spawn")) != 2 {
		r.t.Fatalf("%s is %s counting the failed launches %v after %d launches, want failed with its hour full after 2",
			c.Token, c.State, c.LaunchFailureTimes, len(r.rt.CallsOf("Spawn")))
	}
}

// stopByPerson is a person's backlog of the root. The lifecycle path stops it; the roster pass then
// releases its task custody (taskgraph.Decide gives a stopped issue's own slot Release) and launches
// nothing for it, even when Dispatch makes its task ready.
func (r *todoTaskRig) stopByPerson() {
	r.t.Helper()
	applyPersonMove(r.t, r.queue, r.board, r.root, "backlog")
	if by, err := r.st.IssueStopSource(r.ctx, r.root); err != nil || by != r.root {
		r.t.Fatalf("a person's backlog left %s stopped by %q, want %q: %v", r.root, by, r.root, err)
	}
	if err := r.w.releaseSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: todoTask, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID}); err != nil {
		r.t.Fatalf("release the stopped root's task: %v", err)
	}
	if released := r.board.releasedAttempts(); !slices.Contains(released, r.attempt.ID) {
		r.t.Fatalf("Dispatch released the attempts %v, want %s of the stopped root among them", released, r.attempt.ID)
	}
	r.snapshot.Attempts = nil
	r.revision++
	spawns, granted := len(r.rt.CallsOf("Spawn")), len(r.board.granted())
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: todoTask, Ready: true, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("the roster pass over the stopped root's ready task: %v", err)
	}
	if len(r.rt.CallsOf("Spawn")) != spawns || len(r.board.granted()) != granted {
		r.t.Fatalf("the stopped root took or launched its ready task")
	}
}

// todoByPerson is a person's todo of the stopped root, which the lifecycle path resumes.
func (r *todoTaskRig) todoByPerson() {
	r.t.Helper()
	applyPersonMove(r.t, r.queue, r.board, r.root, "todo")
	if by, err := r.st.IssueStopSource(r.ctx, r.root); err != nil || by != "" {
		r.t.Fatalf("a person's todo left %s stopped by %q, want it resumed: %v", r.root, by, err)
	}
}

// applyPersonMove has a person move the root to status on the board, and applies the move through the
// task workflow's lifecycle path, as the task receiver does with the move's notification. The path reads
// the move's event, and the history between the root's last applied revision and the move, from Dispatch.
func applyPersonMove(t *testing.T, queue *taskIssueQueue, board *lifecycleBoard, key, status string) {
	t.Helper()
	issue := readIssue(t, queue.work.pool, key)
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	snapshot, hint := board.move(t, *issue, status)
	if _, err := queue.applyLifecycle(t.Context(), snapshot, hint); err != nil {
		t.Fatalf("apply a person's move of %s to %s: %v", key, status, err)
	}
}

// lifecycleBoard is the Dispatch that a person moves roots on. Each move commits an issue.updated event
// at the root's next revision, as Dispatch does. The board serves the reads of the lifecycle path: the
// event, the issue history and the issue row. For a root's task it grants, confirms and releases attempts.
type lifecycleBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	project   string
	placement report.Placement
	mu        sync.Mutex
	issues    map[string]*lifecycleBoardIssue
	event     int64
	grants    []string
	released  []string
}

type lifecycleBoardIssue struct {
	status string
	// base is the revision the daemon applied before the first event the board holds.
	base   int64
	events []json.RawMessage
}

func (h *lifecycleBoardIssue) last() int64 { return h.base + int64(len(h.events)) }

func newLifecycleBoard(project string) *lifecycleBoard {
	return &lifecycleBoard{project: project, issues: make(map[string]*lifecycleBoardIssue), event: 300}
}

// move commits a person's move of the root to status, after the revision the daemon applied last. It
// returns what Dispatch tells the daemon: the root's workflow snapshot and the move's lifecycle hint.
func (b *lifecycleBoard) move(t *testing.T, issue record.Issue, status string) (dispatch.WorkflowSnapshot, intake.IssueHint) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[issue.Key]
	if held == nil {
		held = &lifecycleBoardIssue{}
		b.issues[issue.Key] = held
	}
	if held.last() != issue.LastDispatchSeq {
		held.base, held.events = issue.LastDispatchSeq, nil
	}
	seq := held.last() + 1
	b.event++
	raw, err := json.Marshal(map[string]any{"id": b.event, "issue_key": issue.Key, "seq": seq, "type": "issue.updated", "notify": true,
		"created_at": time.Now().UTC(), "actor": map[string]string{"kind": "user", "id": "sami"},
		"payload": map[string]any{"key": issue.Key, "title": issue.Title, "status": status, "rank": issue.Rank,
			"labels": []string{"legion"}, "resolved_repo": issue.Repo, "changed": []string{"status"}}})
	if err != nil {
		t.Fatal(err)
	}
	held.events, held.status = append(held.events, raw), status
	return dispatch.WorkflowSnapshot{Issue: issue.Key, Project: b.project, Revision: seq, Open: true, Labeled: true, Status: status,
			Admission: dispatch.WorkflowAdmission{Eligible: true}},
		intake.IssueHint{Issue: issue.Key, Kind: "issue.updated", Event: b.event, Revision: seq, Lifecycle: true}
}

func (b *lifecycleBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if held := b.issues[key]; held != nil {
		for _, raw := range held.events {
			var event struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				return nil, false, err
			}
			if event.ID == id {
				return raw, true, nil
			}
		}
	}
	return nil, false, nil
}

func (b *lifecycleBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	if held == nil || after < held.base {
		return dispatch.EventPage{}, fmt.Errorf("the board holds no history of %s after revision %d", key, after)
	}
	if after >= held.last() {
		return dispatch.EventPage{Last: held.last()}, nil
	}
	return dispatch.EventPage{Events: slices.Clone(held.events[after-held.base:]), Last: held.last()}, nil
}

func (b *lifecycleBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	if held == nil {
		return dispatch.Issue{}, fmt.Errorf("the board holds no issue %s", key)
	}
	return dispatch.Issue{Key: key, Project: b.project, Status: held.status, Labels: []string{"legion"}, HandedOver: true, LastSeq: held.last()}, nil
}

// ListChildren answers that the moved roots have no children.
func (b *lifecycleBoard) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *lifecycleBoard) TakeTask(_ context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if take.RequestID == "" || take.TeamRun == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected take of %s task %s: %+v", issue, task, take)
	}
	attempt := fmt.Sprintf("a73401a7-e801-46bd-b838-%012d", len(b.grants)+1)
	b.grants = append(b.grants, attempt)
	return dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun}, nil
}

func (b *lifecycleBoard) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if binding.BindingID == "" || binding.TeamRun == "" {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of %s attempt %s launch %d: %+v", issue, attempt, number, binding)
	}
	placement := b.placement
	return report.Confirmation{Placement: &placement}, nil
}

func (b *lifecycleBoard) CloseTaskRelease(_ context.Context, _, task string, closed dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released = append(b.released, closed.Attempt)
	at := time.Now()
	return dispatch.TaskRelease{Task: task, ReleaseID: closed.ReleaseID, ClosedAt: &at}, nil
}

func (b *lifecycleBoard) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

func (b *lifecycleBoard) granted() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.grants)
}

func (b *lifecycleBoard) releasedAttempts() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.released)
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
	r.startFirstPhase(child)
	childs := r.startRow(child, claim.RoleArchitect)
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.run(childs, 0, architect)
	if got := len(r.rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("the child's re-admission launched its architect to %d launches in all, want 4", got)
	}

	r.readmitRoot()
	roots := r.startRow(child, claim.RoleArchitect)
	if roots.ID == childs.ID {
		t.Fatalf("the root's re-admission queued no start of %s's architect, want the return of the tree's members to start it", child)
	}
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.run(roots, 0, architect)
	if got := len(r.rt.CallsOf("Spawn")); got != 6 {
		t.Fatalf("the root's re-admission launched the child's architect to %d launches in all, want 6", got)
	}

	r.run(childs, 1, architect)

	if got := len(r.rt.CallsOf("Spawn")); got != 6 {
		t.Fatalf("the child's re-admission's start, attempted again after the root's, launched the architect to %d launches, want 6: it took that re-admission already", got)
	}
	wantHeld(t, architect)
}

func TestTheReviveOfAnArchitectRunningWhenItsChildWasMovedBackToTodoResetsNothing(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.written("release", childAt("todo", 2))
	rig.drain()
	architect := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()

	rig.apply("in-progress-shown", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "in_progress", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, DaemonActor: true})
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true})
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

	called := len(rig.rt.Calls())
	rig.complete("planned", intake.HandoffComplete{Issue: doorChild, Role: claim.RolePlanner, Claim: mustClaimToken(t, doorChild, claim.RolePlanner),
		Generation: child.Generation, Summary: "the plan", HandoffRecord: "plan-1", HandoffVersion: 1})
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Implementing || got.Generation != child.Generation {
		t.Fatalf("the child after its planner's completion stands %s at generation %d, want implementing at generation %d", got.Phase, got.Generation, child.Generation)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's move into implementing queued %d starts of its failed architect, want the revive's one", starts)
	}
	rig.drain()

	if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
		t.Fatalf("the revive launched the child's architect %+v, want nothing: the re-admission it names reset the hour once, before the failures that fill it", launches)
	}
	wantHeld(t, architect)
	if c := architect.Claim(); len(c.LaunchFailureTimes) != 2 || !c.Readmissions.Took(supervise.Readmission{Issue: readmitted.Issue, Seq: readmitted.Seq}) {
		t.Fatalf("the child's architect counts the failed launches %v and took the re-admissions %v, want the 2 since the move and %+v taken",
			c.LaunchFailureTimes, c.Readmissions, *readmitted)
	}
}
