package daemon

// These tests drive a worker's return through its supervisor, the ready fact, and the outbox.
// They distinguish an already completed task from work that still needs delivery.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The task owed to a worker is published within the ready-to-task bound of INFRA-714 A9.
const taskWithinOfReady = 2 * time.Minute

// readyWorkerRig is a tester at work in its issue's testing phase, as the daemon leaves one: the
// start row that moved the issue into testing created and launched its claim, its agent said it
// was ready, and that row's task was delivered to it. Its supervisor fires the ready fact the
// daemon fires (workflowRuntime.terminal) and keeps its claims where the workflow reads them, in
// Postgres, so readyWorkerTask sees the claim and its pending task as the daemon's does. It reads
// the session's activity report from that store as the daemon does (supervise.Deps.ClaimActivity),
// which is what a relaunch records the work it ended from.
type readyWorkerRig struct {
	t       *testing.T
	pool    *store.Pool
	st      *store.Store
	sup     *supervisor
	rt      *fake.Runtime
	runner  *outbox
	machine *supervise.Machine
	conn    *fake.Conn
	token   claim.Token
	issue   record.Issue
	// engine is the workflow engine the ready's fact is applied through, which composes the task
	// the phase holder is given again (resumeTaskOf).
	engine *workflow.Engine
	// logs is the engine's log, where a ready that queues no task names the rule that decided so.
	logs *syncBuffer
}

// newReadyWorkerRig starts the tester of a testing issue and publishes it the start's task.
func newReadyWorkerRig(t *testing.T) *readyWorkerRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	putOutboxIssue(t, pool, records, issue)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree: %v", err)
	}
	var run record.Run
	var agent planwords.AgentID
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		var err error
		run, err = recordtest.SeedEntry(ctx, tx, records, issue.Key, claim.RoleTester, record.RunEntry{Entry: 1, Task: "Test it."}, time.Time{})
		if err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issue.Key, run.Ref.Generation())
		if err != nil {
			return err
		}
		step, _ := record.StepAt(stored.Steps[run.Ref.Task().String()], run.Ref.Place().TaskPlace())
		agent = step.PlanAgent().ID()
		return nil
	}); err != nil {
		t.Fatalf("give the running tree its admission slot: %v", err)
	}
	token := run.Claim
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.ClaimActivity = st.ClaimActivity
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	logs := &syncBuffer{}
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories}, jsonLogger(logs), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	rig := &readyWorkerRig{t: t, pool: pool, st: st, sup: sup, rt: rt, issue: issue, engine: engine, logs: logs,
		runner: &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
			trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
			// The outbox reads the clock to lease rows; a minute on runs every row the ready
			// queued in the same pass. The two times the bound is read from are the supervisor's.
			now: func() time.Time { return time.Now().Add(time.Minute) },
			acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			}},
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
		},
	}
	rig.token = token
	rig.conn = fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
	// The start that moved the issue into testing: it creates the claim, launches it and hands it
	// the phase's task, which waits for the agent to be ready.
	if err := rig.runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: claim.RoleTester, Claim: run.Claim, Generation: issue.Generation, Entry: 1, Phase: phase.Testing, Task: "Test it.",
		PlanTask: run.Ref.Task().String(), Agent: agent}, time.Now())); err != nil {
		t.Fatalf("start the tester: %v", err)
	}
	machine, found := sup.Machine(rig.token)
	if !found {
		t.Fatalf("the start left no claim for the tester of %s", issue.Key)
	}
	rig.machine = machine
	rig.boot()
	if held := rig.claim().Pending; held == nil || held.Task != "Test it." {
		t.Fatalf("the started tester holds %+v, want the start's task", held)
	}
	return rig
}

// boot drives the launch through hello, registration and ready on the kept session.
func (r *readyWorkerRig) boot() { r.bootSession("ses-tester") }

func (r *readyWorkerRig) bootSession(session string) {
	r.t.Helper()
	ctx := context.Background()
	r.follow()
	generation := r.claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: generation},
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: session, SessionFile: "/tmp/tester.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: session},
	} {
		if err := r.machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("boot the tester: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

// workTheTask is the tester's agent taking the delivered task from its card and working it in the
// turn that take opens, to a last answer that stopped as a reply stops: the turn's end retires the
// task with its completion (supervise's endTaskTurn). The tester is then the phase holder the issue
// waits on, idle with nothing pending, where CI, a review or an operator's resume leaves one.
func (r *readyWorkerRig) workTheTask() {
	r.t.Helper()
	r.endTheTasksTurn("stop")
	if held := r.claim().Pending; held != nil {
		r.t.Fatalf("after its turn the tester still holds %+v, want the task retired with the turn", held)
	}
}

// endTheTasksTurn is the tester's agent taking the delivered task from its card and ending the
// turn that take opens on a last answer that stopped on stopReason, or on no answer of a model at
// all where stopReason is "". Only a reply's stop proves the task worked: an abort retires it with
// no completion, and an error or a turn with no answer keeps it owed (supervise's endTaskTurn,
// turnLeftTaskUnworked). The session then reports that nothing of its own runs, as Oh My Pi's does
// at every turn's end, so a come-back ends no work of it.
func (r *readyWorkerRig) endTheTasksTurn(stopReason string) {
	r.t.Helper()
	ctx := context.Background()
	r.takeTheTask()
	var events []supervise.Event
	if stopReason != "" {
		answer := workedAnswered(r.token, r.claim().Generation)
		answer.StopReason = stopReason
		events = append(events, answer)
	}
	for _, ev := range append(events, supervise.StreamTurnEnd{Claim: r.token}) {
		if err := r.machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("end the task's turn: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
	r.report()
}

// takeTheTask is the tester's agent taking the task its claim holds from the task's card, once its
// publish has been answered, and starting the run that reads it: the turn the take opens runs on.
func (r *readyWorkerRig) takeTheTask() {
	r.t.Helper()
	ctx := context.Background()
	testwait.Eventually(r.t, "the tester's task to be published", func() bool {
		p := r.claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	pending := r.claim().Pending
	for _, ev := range []supervise.Event{
		supervise.StreamCardTaken{Claim: r.token, EventID: tasksOf(r.sup).eventOf(pending.ID)},
		supervise.StreamTurnStart{Claim: r.token},
	} {
		if err := r.machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("take the task: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

// published is every task published to the tester's claim, refused or not, in order, across
// every launch and restart of it (rigTasks.heldThrough).
func (r *readyWorkerRig) published() []rigTask { return tasksOf(r.sup).to(r.token) }

// report is the tester's session reporting what of its own runs (putActivity): the kinds named,
// or nothing running when it names none.
func (r *readyWorkerRig) report(kinds ...string) {
	r.t.Helper()
	putActivity(r.t, r.st, r.token, r.claim().Generation, kinds...)
}

// putActivity is token's session reporting what of its own runs, through the store's own write
// onto launch, the launch it runs now (the activity route's PutClaimActivity): background work of
// the kinds named, or nothing running when it names none.
func putActivity(t *testing.T, st *store.Store, token claim.Token, launch uint64, kinds ...string) {
	t.Helper()
	known, err := st.PutClaimActivity(context.Background(), token, launch, claim.SessionActivity{
		At: time.Now(), BackgroundWork: claim.BackgroundWork{Running: len(kinds) > 0, Kinds: kinds}})
	if err != nil || !known {
		t.Fatalf("report the activity of %s: known=%v, %v", token, known, err)
	}
}

// run runs the outbox once and waits for every machine it drove.
func (r *readyWorkerRig) run() {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
	r.follow()
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

// follow takes the claim's machine the supervisor holds now: a stop retires the claim and the
// supervisor evicts its machine, and a retry builds another (Supervisor.MachineOf).
func (r *readyWorkerRig) follow() {
	if machine, found := r.sup.Machine(r.token); found {
		r.machine = machine
	}
}

func (r *readyWorkerRig) claim() supervise.Claim {
	r.follow()
	return r.machine.Claim()
}

// noCompletedPhase reads the durable record, rather than just the pending task.
func (r *readyWorkerRig) noCompletedPhase() {
	r.t.Helper()
	stored, found, err := r.st.ReadClaim(context.Background(), r.token)
	if err != nil || !found {
		r.t.Fatalf("read the tester's claim: found %v, error %v", found, err)
	}
	if stored.CompletedPhase.Session != "" || r.claim().CompletedPhase.Session != "" {
		r.t.Fatalf("the tester has completion records in store %+v and memory %+v, want neither",
			stored.CompletedPhase, r.claim().CompletedPhase)
	}
}

// gaveNoTask fails unless the ready of the claim's current launch logged that it queued the worker
// no task for reason (workflow.ReadyNoTaskLine).
func (r *readyWorkerRig) gaveNoTask(reason string) {
	r.t.Helper()
	launch := r.claim().Generation
	lines := linesOf(r.t, r.logs, workflow.ReadyNoTaskLine)
	for _, line := range lines {
		if line["reason"] == reason && line["launch"] == float64(launch) {
			return
		}
	}
	r.t.Fatalf("the ready of launch %d logged no line %q with reason %q; its lines of that message: %v",
		launch, workflow.ReadyNoTaskLine, reason, lines)
}

// relaunched is how many times the runtime was asked to resume the claim's session, which every
// come-back here does once: the process the come-back ended is replaced by one on the session the
// claim keeps.
func (r *readyWorkerRig) relaunched() int { return len(resumesOf(r.rt, r.token)) }

// observe hands the machine what the runtime now says about the claim's process.
func (r *readyWorkerRig) observe(kind runtime.ObservationKind, displaced bool) {
	r.t.Helper()
	if err := r.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.claim().Locator, Kind: kind, Displaced: displaced, At: time.Now()}}); err != nil {
		r.t.Fatalf("observe the tester's process as %s: %v", kind, err)
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

// comeBacks are the ways a phase holder's claim comes back to ready, each ending in the relaunched
// process booting its agent.
var comeBacks = map[string]func(*readyWorkerRig){
	"an operator's suspend and resume": func(r *readyWorkerRig) {
		r.t.Helper()
		ctx := context.Background()
		operatorSuspend(r.t, r.sup, r.token)
		if err := r.machine.Handle(ctx, supervise.RequestResume{Claim: r.token, By: supervise.SuspendedByOperator}); err != nil {
			r.t.Fatalf("the operator's resume: %v", err)
		}
		testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
		r.boot()
	},
	"a relaunch after a death": func(r *readyWorkerRig) {
		r.t.Helper()
		r.observe(runtime.Gone, false)
		r.boot()
	},
	"a resume after a pod replacement": func(r *readyWorkerRig) {
		r.t.Helper()
		r.observe(runtime.Gone, true)
		r.boot()
	},
}

// A worker that completed its task keeps working on the same session after a come-back without
// receiving the already completed phase task again.
func TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession(t *testing.T) {
	t.Parallel()
	for name, comeBack := range comeBacks {
		t.Run(name, func(t *testing.T) {
			rig := newReadyWorkerRig(t)
			rig.workTheTask()
			if rows := outboxRows(t, rig.pool); rows != 0 {
				t.Fatalf("the tester that worked its task was queued %d outbox rows, want none before it comes back", rows)
			}
			published := len(rig.published())

			comeBack(rig)

			if relaunched := rig.relaunched(); relaunched != 1 {
				t.Fatalf("the come-back relaunched the session %d times, want one", relaunched)
			}
			rig.run()
			if held := rig.claim().Pending; held != nil {
				t.Fatalf("after the come-back the tester holds %+v, want no repeated task", held)
			}
			if got := len(rig.published()); got != published {
				t.Fatalf("the same session was published %d tasks, want %d without a repeated task", got, published)
			}
			// The worker waits for its plugin's resume reminder, and its ready says why it was
			// given nothing.
			rig.gaveNoTask(workflow.ReadyNoTaskCompleted)
		})
	}
}

// A turn whose end proves no successful settlement leaves the phase task owed on every return
// path: an abort retires the task the turn took with no completion, so the come-back's ready gives
// it the phase task again.
func TestEveryComeBackDeliversOwedWorkWithinTwoMinutes(t *testing.T) {
	t.Parallel()
	for name, comeBack := range comeBacks {
		t.Run(name, func(t *testing.T) {
			rig := newReadyWorkerRig(t)
			rig.endTheTasksTurn("aborted")
			comeBack(rig)
			rig.run()
			got := rig.claim()
			if got.Pending == nil || got.Pending.DeliveredAt.IsZero() || got.LastReady.IsZero() {
				t.Fatalf("the returned worker has ready %v and pending %+v, want its owed task published", got.LastReady, got.Pending)
			}
			if elapsed := got.Pending.DeliveredAt.Sub(got.LastReady); elapsed < 0 || elapsed > taskWithinOfReady {
				t.Fatalf("the task was published %s after ready, want within %s", elapsed, taskWithinOfReady)
			}
		})
	}
}

// A phase holder that comes back still holding its task is given no second copy: the task it holds
// is the work under way, and a second task for it would be a second turn of the same work. The
// one it holds is published again on the same delivery, which is the relaunch's own resend, not a
// task of its own.
func TestAComeBackWithATaskStillPendingGivesNoSecondCopy(t *testing.T) {
	t.Parallel()
	for name, comeBack := range comeBacks {
		t.Run(name, func(t *testing.T) {
			rig := newReadyWorkerRig(t)
			delivered := rig.claim().Pending.ID
			if rows := outboxRows(t, rig.pool); rows != 0 {
				t.Fatalf("the first ready of a tester that holds its task left %d outbox rows, want none", rows)
			}

			comeBack(rig)

			if rows, relaunched := outboxRows(t, rig.pool), rig.relaunched(); rows != 0 || relaunched != 1 {
				t.Fatalf("the come-back of a tester that holds its task relaunched the session %d times and left %d outbox rows, want one relaunch and no row",
					relaunched, rows)
			}
			if held := rig.claim().Pending; held == nil || held.ID != delivered || held.Task != "Test it." {
				t.Fatalf("after the come-back the tester holds %+v, want the one task it held, %s", held, delivered)
			}
			for i, sent := range rig.published() {
				if sent.DeliveryID != delivered {
					t.Fatalf("publish %d carried delivery %s, want every publish to carry the one task the tester holds, %s", i+1, sent.DeliveryID, delivered)
				}
			}
			rig.gaveNoTask(workflow.ReadyNoTaskHoldsWork)
		})
	}
}

func TestAReplacementWithAMissingSessionReceivesThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	rig.workTheTask()
	published := len(rig.published())
	rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	rig.observe(runtime.Gone, true)
	rig.bootSession("ses-replacement")
	rig.run()
	if held := rig.claim().Pending; held == nil || held.Phase != phase.Testing {
		t.Fatalf("the replacement session holds %+v, want its testing task", held)
	}
	if got := len(rig.published()); got <= published {
		t.Fatalf("the replacement was published no task: %d publishes before and %d after", published, got)
	}
}

func TestAnInterruptedPhaseTaskIsDeliveredAfterReplacement(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	pending := rig.claim().Pending
	rig.takeTheTask()
	before := len(rig.published())
	comeBacks["a resume after a pod replacement"](rig)
	rig.run()
	rig.noCompletedPhase()
	if held := rig.claim().Pending; held == nil || held.Task != pending.Task || !held.Interrupted {
		t.Fatalf("after replacement the claim holds %+v, want interrupted task %q", held, pending.Task)
	}
	if got := len(rig.published()); got <= before {
		t.Fatalf("the interrupted task was not published again: %d publishes before and %d after", before, got)
	}
}

func TestAProviderErrorKeepsAndRedeliversThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	ctx := context.Background()
	pending := rig.claim().Pending
	rig.takeTheTask()
	failed := workedAnswered(rig.token, rig.claim().Generation)
	failed.StopReason = "error"
	for _, event := range []supervise.Event{
		// An earlier answer of the run that stopped as a reply cannot turn the run's failure into
		// completion: its last answer stopped on the provider's error.
		workedAnswered(rig.token, rig.claim().Generation),
		failed,
		supervise.StreamTurnEnd{Claim: rig.token},
	} {
		if err := rig.machine.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	rig.noCompletedPhase()
	held := rig.claim().Pending
	if held == nil || held.Task != pending.Task || held.ProviderErrorRetries != 1 {
		t.Fatalf("after the provider error the claim holds %+v, want the phase task waiting for retry", held)
	}
	before := len(rig.published())
	clock := rig.sup.deps.Clock.(*hourClock)
	now := clock.Now()
	var due time.Time
	clock.mu.Lock()
	for _, timer := range clock.timers {
		if !timer.stopped && timer.due.After(now.Add(20*time.Second)) && timer.due.Before(now.Add(40*time.Second)) {
			due = timer.due
			break
		}
	}
	clock.mu.Unlock()
	if due.IsZero() {
		t.Fatal("the provider error armed no retry timer")
	}
	clock.passTheHold(due)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	if got := len(rig.published()); got <= before {
		t.Fatalf("the provider-error task was not published again: %d publishes before and %d after", before, got)
	}
}

func TestANewerPhaseEntryIsDeliveredAfterACompletedTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	rig.workTheTask()
	const newTask = "Test the revised entry."
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), rig.issue.Key, claim.RoleTester, record.RunEntry{Entry: 2, Task: newTask}, time.Time{})
		return err
	}); err != nil {
		t.Fatalf("raise the tester's entry: %v", err)
	}
	before := len(rig.published())
	comeBacks["a relaunch after a death"](rig)
	rig.run()
	rig.noCompletedPhase()
	if held := rig.claim().Pending; held == nil || !strings.Contains(held.Task, newTask) || held.Entry != 2 {
		t.Fatalf("the tester holds %+v, want the newer entry's task", held)
	}
	if got := len(rig.published()); got <= before {
		t.Fatalf("the newer entry was not published: %d publishes before and %d after", before, got)
	}
}

func bootAfterCompletedTask(t *testing.T, missing, legacy bool) (*readyWorkerRig, int) {
	t.Helper()
	rig := newReadyWorkerRig(t)
	rig.workTheTask()
	ctx := context.Background()
	if err := rig.machine.Handle(ctx, supervise.RequestSuspend{Claim: rig.token, By: supervise.SuspendedByDaemon, NeverHold: true}); err != nil {
		t.Fatalf("suspend the tester: %v", err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	if legacy {
		var hasRevision bool
		if err := rig.pool.QueryRow(ctx, `select exists (
			select 1 from information_schema.columns
			where table_schema = current_schema() and table_name = 'claims' and column_name = 'completed_phase_revision'
		)`).Scan(&hasRevision); err != nil {
			t.Fatalf("read the completion revision column: %v", err)
		}
		if hasRevision {
			tag, err := rig.pool.Exec(ctx, `update claims set completed_phase_revision = 0 where token = $1`, string(rig.token))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("make the completion legacy: rows %d, error %v", tag.RowsAffected(), err)
			}
		}
	}
	saved, found, err := rig.st.ReadClaim(ctx, rig.token)
	if err != nil || !found || saved.State != supervise.StateSuspended {
		t.Fatalf("stored claim = %+v, found %v, err %v; want the suspended tester", saved, found, err)
	}
	rig.sup.stop()
	// The restarted daemon publishes to the same listener, which holds what the first one stored.
	tasks := tasksOf(rig.sup)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Tasks = tasks
	tasks.heldThrough(sup)
	sup.deps.Runtime = rig.rt
	sup.deps.Store = rig.st
	sup.deps.ClaimActivity = rig.st.ClaimActivity
	records := record.NewStore()
	sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: records}).stepStands
	sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
	sup.OnDurableState((&workflowRuntime{pool: rig.pool, records: records, handlers: []intake.Handler{rig.engine}, log: quietLogger()}).terminal)
	if _, err := sup.restore(ctx, []supervise.Claim{saved}); err != nil {
		t.Fatalf("restore the tester: %v", err)
	}
	rig.sup = sup
	rig.runner.supervisor = sup
	rig.machine, found = sup.Machine(rig.token)
	if !found {
		t.Fatal("the restored supervisor has no tester")
	}
	if missing {
		rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	}
	before := len(rig.published())
	if _, err := intake.ApplyFact(ctx, rig.pool, "daemon", "resume-proof-boot", intake.DaemonBooted{Boot: 1}, rig.engine); err != nil {
		t.Fatalf("apply the daemon boot: %v", err)
	}
	rig.run()
	if missing {
		rig.bootSession("ses-boot-replacement")
	} else {
		rig.boot()
	}
	rig.run()
	return rig, before
}

func TestDaemonBootRestoresTheWorkerWithoutRepeatingItsCompletedTask(t *testing.T) {
	t.Parallel()
	rig, before := bootAfterCompletedTask(t, false, false)
	if held := rig.claim().Pending; held != nil {
		t.Fatalf("the restored tester holds %+v, want no repeated task", held)
	}
	if got := len(rig.published()); got != before {
		t.Fatalf("daemon boot published %d tasks, want %d without a repeated task", got, before)
	}
}

func TestDaemonBootDeliversWorkWhenTheSavedSessionIsMissing(t *testing.T) {
	t.Parallel()
	rig, before := bootAfterCompletedTask(t, true, false)
	if held := rig.claim().Pending; held == nil || held.Phase != phase.Testing {
		t.Fatalf("the replacement session holds %+v, want its testing task", held)
	}
	if got := len(rig.published()); got <= before {
		t.Fatalf("the replacement was published no task after boot: %d publishes before and %d after", before, got)
	}
}

// A completion from a release that recorded no work revision is not evidence that the current
// assignment survived later invalidation. Boot restores the same session and gives it the task.
func TestDaemonBootRecoversACompletionWithNoWorkRevision(t *testing.T) {
	t.Parallel()
	rig, before := bootAfterCompletedTask(t, false, true)
	if held := rig.claim().Pending; held == nil || held.Phase != phase.Testing {
		t.Fatalf("the legacy completion left %+v, want the testing task", held)
	}
	if got := len(rig.published()); got <= before {
		t.Fatalf("the legacy completion suppressed the task: %d publishes before and %d after", before, got)
	}
}

// A turn that took the task and ran no request to the provider — Oh My Pi ended its run before the
// first request, as a cost cap or a missing route ends one, so no model answered — keeps its phase
// task: its agent never read the task (supervise's turnLeftTaskUnworked).
func TestAPromptThatRanNoTurnKeepsItsPhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	before := len(rig.published())
	pending := rig.claim().Pending
	rig.endTheTasksTurn("")
	rig.noCompletedPhase()
	comeBacks["a relaunch after a death"](rig)
	rig.run()
	if held := rig.claim().Pending; held == nil || held.Task != pending.Task {
		t.Fatalf("the claim holds %+v, want the phase task its turn never read", held)
	}
	if got := len(rig.published()); got <= before {
		t.Fatalf("the phase task was not published again after a turn with no answer: %d publishes before and %d after", before, got)
	}
}

// A turn whose end proves no successful settlement does not suppress the next phase task: an
// abort retires the task with no completion, and a provider's error or a turn with no answer
// keeps it owed.
func TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask(t *testing.T) {
	t.Parallel()
	for _, stopReason := range []string{"aborted", "error", ""} {
		t.Run(stopReason, func(t *testing.T) {
			rig := newReadyWorkerRig(t)
			rig.endTheTasksTurn(stopReason)
			rig.noCompletedPhase()
			before := len(rig.published())
			comeBacks["a relaunch after a death"](rig)
			rig.run()
			if held := rig.claim().Pending; held == nil || held.Phase != phase.Testing {
				t.Fatalf("after %q the claim holds %+v, want the phase task", stopReason, held)
			}
			if got := len(rig.published()); got <= before {
				t.Fatalf("after %q the phase task was not published: %d publishes before and %d after", stopReason, before, got)
			}
		})
	}
}

func TestTheDaemonDoesNotRepeatACompletedTaskOnResume(t *testing.T) {
	t.Parallel()
	rig := newStepRecordsRig(t, 1)
	rig.plan()
	rig.implement()
	tester := rig.worker(claim.RoleTester)
	tester.take()
	tester.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the tester's completed task to retire", func() bool {
		held, found, err := rig.st.ReadClaim(context.Background(), tester.token)
		return err == nil && found && held.Pending == nil && held.State == supervise.StateIdle
	})
	previous := lastLaunch(t, rig.rt, tester.token)
	route := "/legion/v1/operator/claims/" + string(tester.token)
	if status, body := rig.d.request(http.MethodPost, route+"/suspend", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("suspend the tester = %d %s", status, body)
	}
	tester.waitState(supervise.StateSuspended)
	if status, body := rig.d.request(http.MethodPost, route+"/resume", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("resume the tester = %d %s", status, body)
	}
	var launch runtime.SpawnSpec
	testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the tester's new launch", func() bool {
		launch = lastLaunch(t, rig.rt, tester.token)
		return launch.Generation > previous.Generation
	})
	tester.attach(launch)
	eventID := fmt.Sprintf("supervise:%s:%d:%s", tester.token, launch.Generation, supervise.StateReady)
	testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the new ready fact and its outbox work", func() bool {
		var applied bool
		err := rig.st.Pool().QueryRow(context.Background(), "select exists (select 1 from processed_events where source = $1 and event_id = $2)", "supervise", eventID).Scan(&applied)
		return err == nil && applied && rig.unfinishedRows(record.OutboxKindSupervise) == 0
	})
	held, found, err := rig.st.ReadClaim(context.Background(), tester.token)
	if err != nil || !found || held.Pending != nil {
		t.Fatalf("the resumed tester holds %+v, found %v, err %v; want no repeated task", held.Pending, found, err)
	}
	const control = "An explicit task after resume."
	if status, body := rig.d.request(http.MethodPost, route+"/deliver", api.DeliverRequest{Task: control}, true); status != http.StatusOK {
		t.Fatalf("deliver the explicit control = %d %s", status, body)
	}
	if task := tester.receive(); task.Message != control {
		t.Fatalf("the tester was published %+v, want the explicit control %q", task, control)
	}
}
