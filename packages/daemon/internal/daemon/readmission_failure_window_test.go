package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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

// todoMoveRig is one tree on its own database: its records, the supervisor with
// newOutboxSupervisor's limit of two failed launches, the workflow and admission that apply the
// facts of Dispatch, and the outbox runner that runs the rows they queue.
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

func designReport(t *testing.T, key string, generation uint64) intake.DesignCompleted {
	t.Helper()
	return designReportFrom(key, generation, mustClaimToken(t, key, claim.RoleArchitect))
}

func designReportFrom(key string, generation uint64, owner claim.Token) intake.DesignCompleted {
	const summary = "Use the issue plan."
	return intake.DesignCompleted{Issue: key, Generation: generation, Start: record.WorkStart{
		At: time.Now().UTC(), Generation: generation, Claim: owner,
		Session: "ses-" + key + "-architect", Summary: summary, Report: `{"summary":"` + summary + `"}`,
	}}
}

func seedDesignReport(t *testing.T, pool *store.Pool, key string, generation uint64) {
	t.Helper()
	fact := designReport(t, key, generation)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().RecordWorkStart(ctx, tx, key, generation, fact.Start)
	}); err != nil {
		t.Fatalf("record the earlier design report of %s: %v", key, err)
	}
}

func reportDesign(t *testing.T, pool *store.Pool, key string, handlers ...intake.Handler) {
	t.Helper()
	issue := readIssue(t, pool, key)
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	fact := designReportFrom(key, issue.Generation, owner)
	applyFact(t, pool, "api", fmt.Sprintf("design-%s-%d", key, issue.Generation), fact, handlers...)
	if got := readIssue(t, pool, key).WorkStart; got == nil || got.Claim != fact.Start.Claim || got.Generation != fact.Generation {
		t.Fatalf("%s after its architect reported has receipt %+v, want the report from claim %s at generation %d",
			key, got, fact.Start.Claim, fact.Generation)
	}
}

func registerApprovedDesign(t *testing.T, pool *store.Pool, key string, handlers ...intake.Handler) {
	t.Helper()
	applyFact(t, pool, "api", "register-design-"+key, intake.GateRegistered{
		Issue: key, ArtifactID: "approved-design-" + key, Version: 1, ApprovedVersion: 1,
		ApprovedMark: record.EventMark{Seq: 1, At: time.Now().UTC()}, ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"},
	}, handlers...)
}

// failedWithinTheHour creates role's claim on issue and has its two launches refused, which fails
// it with its hour of failed launches full.
func (r *todoMoveRig) failedWithinTheHour(issue string, role claim.Role) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: r.root.Key, Issue: issue, Role: role,
		State: supervise.StateQueued}, "")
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

// moved applies Dispatch's move of key to status, as a person's move in the dashboard reaches the
// daemon, through the workflow, admission and the separate delivery-rank read.
func (r *todoMoveRig) moved(key, parent, status string) {
	r.t.Helper()
	r.seq++
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.seq, Type: "issue.updated", Status: status, Title: "Workflow",
		Rank: "U", Parent: parent, HandedOver: status == "todo"}
	applyFact(r.t, r.pool, "dispatch", "ev-"+key+"-"+status+"-"+time.Now().Format(time.RFC3339Nano), fact, r.engine, r.admission)
}

// readmitRoot is a person's backlog and then todo on the tree's root: admission re-admits it at its
// next generation, Dispatch's rank answers the waiting line's ask (drainFixtureRank), and the
// promotion that answer lets queues its architect's start.
func (r *todoMoveRig) readmitRoot() {
	r.t.Helper()
	r.moved(r.root.Key, "", "backlog")
	r.moved(r.root.Key, "", "todo")
	drainFixtureRank(r.t, r.pool, r.admission, r.runner.dispatch, r.engine, r.admission)
}

// onTheStore has the rig's machines write their claims through the daemon's own claim store, in
// the rig's database, where the workflow reads them (record.Store.RoleRun): the return of a
// re-admitted tree's members starts each role of a member whose claim the store holds (admit's
// startMidPhaseMembers). It opens the root's tree as admission does, and is called before any claim
// is made.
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

// mirrored applies Dispatch's event of key under parent at status as the daemon applies one, through
// its copy of Dispatch's issues first (blockers.Mirror), then the workflow and admission, whose pass
// reads the copy this very event wrote.
func (r *todoMoveRig) mirrored(key, parent, status string) {
	r.t.Helper()
	r.seq++
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.seq, Type: "issue.updated", Status: status, Title: key,
		Rank: "W", Parent: parent}
	applyFact(r.t, r.pool, "dispatch", "ev-"+key+"-"+status+"-"+time.Now().Format(time.RFC3339Nano), fact,
		blockers.NewMirror(r.records, "LEGION"), r.engine, r.admission)
}

// plannedAndStopped gives the root a plan of one task, a, whose steps are the implementer's and the
// reviewer's, as its architect gives one, waiting at no act, and has the architect stop the task
// there (stop_task), before its first step went out. It fails unless the root then stands held from
// admitted for the stopped task.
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
	result, err := intake.ApplyFact(r.ctx, r.pool, "api", "stop-"+key, intake.TaskStopped{Issue: key, Task: "a", By: architect, Generation: generation},
		r.engine, r.admission)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("stop task a of %s = %+v, %v", key, result.Refusal, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	if got := readIssue(r.t, r.pool, key); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Admitted || got.Hold.Reason != record.HoldTaskStopped {
		r.t.Fatalf("%s stands %s (hold %+v), want held from admitted for its stopped task", key, got.Phase, got.Hold)
	}
}

// failed applies the failure of machine's claim as the daemon applies a claim's terminal state
// (workflowRuntime.applyTerminal), through the workflow and admission. The failure does not hold
// the issue (worker_lost). The supervisor holds the launch at its one-hour launch failure limit.
func (r *todoMoveRig) failed(machine *supervise.Machine) {
	r.t.Helper()
	c := machine.Claim()
	if _, err := intake.ApplyFact(r.ctx, r.pool, terminalSource, terminalEventID(c, supervise.StateFailed),
		intake.ClaimFailedOf(c, r.sup.deps.Limits), r.engine, r.admission); err != nil {
		r.t.Fatalf("the failure of %s: %v", c.Token, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
}

// shown applies Dispatch's event of the daemon's own write of key's status, as the outbox's write
// of a status the workflow queued comes back to the daemon.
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

// wantHeldFrom fails unless key stands held from from at generation.
func (r *todoMoveRig) wantHeldFrom(key string, from phase.Phase, generation uint64) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, key); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != from || got.Generation != generation {
		r.t.Fatalf("%s stands %s (hold %+v) at generation %d, want held from %s at generation %d", key, got.Phase, got.Hold, got.Generation, from, generation)
	}
}

// heldAsAnEarlierReleaseLeft uses recordtest.SeedAt to give the move back to todo a stored failure
// hold to release. A failed phase worker does not create this hold (worker_lost).
func (r *todoMoveRig) heldAsAnEarlierReleaseLeft(key string) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Issue(ctx, tx, key)
		if err != nil || stored == nil {
			return errors.Join(err, errors.New("no issue "+key))
		}
		stored.Hold = &record.Hold{From: stored.Phase}
		_, err = recordtest.SeedAt(ctx, tx, records, *stored, phase.Held)
		return err
	}); err != nil {
		r.t.Fatalf("hold %s as an earlier release's failed claim held it: %v", key, err)
	}
}

// startFirstPhase starts issue's first phase as the waiting line's promotion does
// (workflow.Engine.StartFirstPhase), under the project barrier held exclusive.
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

// startRow is the newest start row queued on issue for role, as the outbox's lane reads it.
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

// run is the outbox's attempt of row, its attempt'th, whatever it answers: a launch the runtime
// refused fails the attempt, which the outbox meets by attempting the row again.
func (r *todoMoveRig) run(row record.OutboxRow, attempt int, machine *supervise.Machine) {
	r.t.Helper()
	row.Attempts = attempt
	err := r.runner.execute(r.ctx, row)
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	r.t.Logf("attempt %d of row %d: spawns=%d state=%s failures=%d err=%v", attempt, row.ID, len(r.rt.CallsOf("Spawn")),
		machine.Claim().State, len(machine.Claim().LaunchFailureTimes), err)
}

// wantHeld fails unless machine's launch waits out the hour of its failed launches.
func wantHeld(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	if wake := machine.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("%s holds the wake %+v, want its launch held for its failed launches", machine.Claim().Token, wake)
	}
}

// wantLaunchedAfresh fails unless machine runs a process its hour of failed launches no longer
// holds.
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

// The re-admission's start of the root's architect is attempted three times
// within the hour, as the outbox attempts a row whose launch the runtime refused. The first attempt
// starts the hour over and launches the architect, whose two launches are refused again; the next
// two name the same re-admission and start nothing over, so the architect waits out the hour of
// those two. A later re-admission of the root starts the hour over again and launches it.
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

// The re-admission's start meets the root's architect where the workflow's own retry holds it,
// its launch waiting out the hour of its failed launches: the park's suspend of the old generation
// is one the re-admission's start fences off, so the claim never reaches suspended. The start is a
// person's retry, and launches it at once.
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

// The re-admission resets the root to admitted, so no return of mid-phase members starts its own
// phase worker: its first phase does, once the line gives the root its turn. That start is the
// re-admission's too, and launches the planner whose hour the old generation filled at once.
func TestAReadmissionResetsTheRootsFirstPhaseWorker(t *testing.T) {
	t.Parallel()
	r := newTodoMoveRig(t, heldRoot())
	seedDesignReport(t, r.pool, r.root.Key, r.root.Generation)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)

	r.readmitRoot()
	if reopened := readIssue(t, r.pool, r.root.Key); reopened.Generation != 2 || reopened.Phase != phase.Admitted || reopened.WorkStart != nil {
		t.Fatalf("the re-admitted root stands %s at generation %d with receipt %+v, want admitted at generation 2 without a receipt",
			reopened.Phase, reopened.Generation, reopened.WorkStart)
	}
	registerApprovedDesign(t, r.pool, r.root.Key, r.engine, r.admission)
	reportDesign(t, r.pool, r.root.Key, r.engine, r.admission)
	r.run(r.startRow(r.root.Key, claim.RolePlanner), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the root's planner was launched %d times in all, want 3: the re-admission's first phase resets its hour", got)
	}
	wantLaunchedAfresh(t, machine)
}

// The architect restarts to collect the new generation's design report; the planner restarts
// after the report. Neither launch waits out the failure budget of the previous generation.
//
// The child closed with no merge in its record, so its todo would wait for its merge read (D17 of
// the done-by-checks plan) and stand closed: a person's confirmation that its work never merged is
// what lets that todo take today's re-entry, the re-admission this test is about.
func TestAChildMovedBackToTodoResetsItsClaims(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	done := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key,
		Parent: &parent, Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 5}
	r := newTodoMoveRig(t, root, done)
	seedDesignReport(t, r.pool, root.Key, root.Generation)
	putOutboxGate(t, r.pool, r.records, record.DesignGate{
		Issue: root.Key, ArtifactID: "root-design", LatestVersion: 1, ApprovedVersion: new(1),
	})
	seedDesignReport(t, r.pool, child, done.Generation)
	_, architect := r.failedWithinTheHour(child, claim.RoleArchitect)
	_, planner := r.failedWithinTheHour(child, claim.RolePlanner)

	confirmOutboxNeverMerged(t, r.pool, child)
	r.moved(child, root.Key, "todo")
	if reentered := readIssue(t, r.pool, child); reentered.Generation != 2 || reentered.Phase != phase.Admitted || reentered.WorkStart != nil {
		t.Fatalf("the child moved back to todo stands %s at generation %d with receipt %+v, want admitted at generation 2 without a receipt",
			reentered.Phase, reentered.Generation, reentered.WorkStart)
	}
	r.run(r.startRow(child, claim.RoleArchitect), 0, architect)
	wantLaunchedAfresh(t, architect)
	reportDesign(t, r.pool, child, r.engine, r.admission)
	if got := readIssue(t, r.pool, child); got.Phase != phase.Planning {
		t.Fatalf("the child after its new design report stands %s, want planning", got.Phase)
	}
	r.run(r.startRow(child, claim.RolePlanner), 0, planner)

	if got := len(r.rt.CallsOf("Spawn")); got != 6 {
		t.Fatalf("the child's architect and planner were launched %d times in all, want 6: 2 each that filled their hours and 1 each the re-admission made", got)
	}
	wantLaunchedAfresh(t, planner)
}

// A person's move back to todo of a held root whose tree does not linger releases the hold in the
// root's own generation (workflow's releaseHeldRoot): the held phase's worker is started again, and
// no new generation opens. Re-admission launches the planner at once even though it reached its
// one-hour launch failure limit. After the launches fail again, the test seeds another failure
// hold (heldAsAnEarlierReleaseLeft). A second move back to todo in the same generation and hour
// launches the planner at once again.
func TestAHeldRootMovedBackToTodoLaunchesItsHeldWorkerEachTime(t *testing.T) {
	t.Parallel()
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)
	r.failed(machine)
	r.heldAsAnEarlierReleaseLeft(r.root.Key)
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
	r.heldAsAnEarlierReleaseLeft(r.root.Key)
	r.wantHeldFrom(r.root.Key, phase.Planning, 1)
	r.moved(r.root.Key, "", "todo")
	r.run(r.startRow(r.root.Key, claim.RolePlanner), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 5 {
		t.Fatalf("the second todo left the planner at %d launches, want 5", got)
	}
	wantLaunchedAfresh(t, machine)
}

// A held root moved back to todo while an open Dispatch child holds the phase its hold is from goes
// to awaiting_children holding that phase's start, and starts no worker (workflow's retryPhase,
// awaitChildren). Once no child is open, admission's pass takes it back (ReturnFromChildren) on a
// later fact, and that start is the todo's own: the planner whose failed launches held the root is
// launched at once, without waiting out the hour.
func TestAHeldRootMovedBackToTodoUnderOpenChildrenLaunchesItsWorkerAtTheReturn(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)
	r.failed(machine)
	r.heldAsAnEarlierReleaseLeft(r.root.Key)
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

// A held root moved back to todo with no open child releases its hold and queues its held phase's
// start, and a Dispatch child that opens under it before the outbox runs that start has admission's
// pass hold the start for the child (workflow's StopForChildren). The return out of
// awaiting_children, once the child closes, writes the start in its place, and that start is the
// todo's own: the planner whose failed launches held the root is launched at once.
func TestAHeldRootMovedBackToTodoWhoseChildOpensBeforeItsStartRunsLaunchesItAtTheReturn(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Planning, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RolePlanner)
	r.failed(machine)
	r.heldAsAnEarlierReleaseLeft(r.root.Key)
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

// A held root whose task was stopped before its first step went out, moved back to todo, waits for
// that step again at admitted (workflow's waitForFirstStep): nothing starts with the todo, and
// admission starts the step on a later fact (StartFirstPhase). That start is the todo's own: the
// implementer of the first step, whose launches failed within the hour, is launched at once.
func TestAStoppedTaskOfAHeldRootMovedBackToTodoLaunchesItsFirstStepAtOnce(t *testing.T) {
	t.Parallel()
	root := heldRoot()
	root.Phase, root.Hold, root.HandedOver, root.DispatchStatus = phase.Admitted, nil, true, "in_progress"
	r := newTodoMoveRig(t, root)
	seedDesignReport(t, r.pool, r.root.Key, r.root.Generation)
	before := readIssue(t, r.pool, r.root.Key).WorkStart
	r.plannedAndStopped()
	_, machine := r.failedWithinTheHour(r.root.Key, claim.RoleImplementer)

	r.moved(r.root.Key, "", "todo")
	if waiting := readIssue(t, r.pool, r.root.Key); waiting.Phase != phase.Admitted || waiting.Hold != nil || waiting.Generation != 1 {
		t.Fatalf("the root after the todo stands %s (hold %+v) at generation %d, want admitted with no hold at generation 1",
			waiting.Phase, waiting.Hold, waiting.Generation)
	}
	if after := readIssue(t, r.pool, r.root.Key).WorkStart; after == nil || *after != *before {
		t.Fatalf("the root after todo holds receipt %+v, want its original design receipt %+v", after, before)
	}
	r.startFirstPhase(r.root.Key)
	r.run(r.startRow(r.root.Key, claim.RoleImplementer), 0, machine)

	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the implementer was launched %d times in all, want 3: the 2 that filled the hour and the 1 the todo's first step made at once", got)
	}
	wantLaunchedAfresh(t, machine)
}

// A claim takes each re-admission once, however many come between: the
// child's architect takes the child's re-admission C from the child's first phase, and then its
// root's re-admission R from the return of the tree's members, the launches of each refused within
// the hour. The outbox then attempts C's start again, as it attempts a row whose launch was refused,
// and that start resets nothing: the claim waits out the hour of the failures since R.
//
// The child closed with no merge in its record, so a person's confirmation that its work never
// merged (D17 of the done-by-checks plan) is what lets its todo take today's re-entry, C, where
// the todo would otherwise wait for its merge read.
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

// Readmission resets the architect's launch window once. If the architect fails after that
// reset, the later revive on the move into implementing must keep the failures in the window.
func TestTheReviveOfAnArchitectRunningWhenItsChildWasMovedBackToTodoResetsNothing(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.written("release", childAt("todo", 2))
	rig.drain()
	architect := rig.boot(doorChild, claim.RoleArchitect, "ses-"+doorChild+"-architect")
	startWorkTurn := func(machine *supervise.Machine, generation uint64) {
		t.Helper()
		current := machine.Claim()
		if current.Pending == nil || current.Pending.Generation != generation {
			t.Fatalf("%s holds task %+v, want a task for generation %d", current.Token, current.Pending, generation)
		}
		handleAll(t, machine, supervise.StreamTurnStart{Claim: current.Token, DeliveryID: current.Pending.ID})
	}
	reportFromTurn := func(generation uint64) {
		t.Helper()
		startWorkTurn(architect, generation)
		reportDesign(t, rig.pool, doorChild, rig.handlers...)
		endTurn(rig.ctx, t, architect, token)
		architect.Wait()
		if held := architect.Claim().Pending; held != nil {
			t.Fatalf("the design turn ended but the architect still holds task %+v", held)
		}
	}
	reportFromTurn(1)
	rig.drain()
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	plannerToken := planner.Claim().Token
	startWorkTurn(planner, 1)
	endTurn(rig.ctx, t, planner, plannerToken)
	planner.Wait()
	rig.drain()

	// The daemon's own in_progress reaches Dispatch, and a person then moves the child back to todo.
	rig.apply("in-progress-shown", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "in_progress", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, DaemonActor: true})
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true})
	child := readIssue(t, rig.pool, doorChild)
	readmitted := child.Readmitted()
	if child.Generation != 2 || readmitted == nil || child.Phase != phase.Admitted || child.WorkStart != nil {
		t.Fatalf("the child moved back to todo stands %s at generation %d re-admitted by %+v with receipt %+v, want admitted at generation 2 without a receipt",
			child.Phase, child.Generation, readmitted, child.WorkStart)
	}
	rig.drain()
	running := architect.Claim()
	if !supervise.SaidReady(running.State) || running.Locator == nil {
		t.Fatalf("the child's architect after the re-admission's start is %s over %+v, want it still running its process", running.State, running.Locator)
	}
	retry := supervise.Readmission{Issue: readmitted.Issue, Seq: readmitted.Seq}
	if starts := rig.architectStarts(doorChild); starts != 0 || !running.Readmissions.Took(retry) {
		t.Fatalf("after readmission the architect has %d queued starts and took %+v, want its start finished and %+v taken",
			starts, running.Readmissions, retry)
	}
	reportFromTurn(child.Generation)
	child = readIssue(t, rig.pool, doorChild)
	if child.Phase != phase.Planning {
		t.Fatalf("the child after its new design report stands %s, want planning", child.Phase)
	}
	rig.drain()

	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	_ = architect.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *running.Locator, Kind: runtime.Gone, At: time.Now()}})
	testwait.Returns(t, "the child's architect's machine's decisions in flight to end", architect.Wait)
	if c := architect.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 2 {
		t.Fatalf("the child's architect after its death and the refused relaunch is %s counting the failed launches %v, want failed with its hour full",
			c.State, c.LaunchFailureTimes)
	}
	rig.drain()

	startWorkTurn(planner, child.Generation)
	called := len(rig.rt.Calls())
	rig.complete("planned", intake.HandoffComplete{Issue: doorChild, Role: claim.RolePlanner, Claim: plannerToken,
		Generation: child.Generation, Summary: "the plan", HandoffRecord: "plan-1", HandoffVersion: 1})
	endTurn(rig.ctx, t, planner, plannerToken)
	planner.Wait()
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
	if c := architect.Claim(); len(c.LaunchFailureTimes) != 2 || !c.Readmissions.Took(retry) || c.LastStartRow <= running.LastStartRow {
		t.Fatalf("the architect counts failures %v, took readmissions %+v, and last started at row %d; want two failures, %+v taken, and a revive after row %d",
			c.LaunchFailureTimes, c.Readmissions, c.LastStartRow, retry, running.LastStartRow)
	}
}
