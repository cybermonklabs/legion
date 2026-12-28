package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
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

const taskWithinOfReady = 2 * time.Minute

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
	engine  *workflow.Engine
	logs    *syncBuffer
}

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
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	rig := &readyWorkerRig{t: t, pool: pool, st: st, sup: sup, rt: rt, issue: issue, engine: engine, logs: logs,
		runner: &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
			trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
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

func (r *readyWorkerRig) workTheTask() { r.workTheTaskWithStatus("completed") }

func (r *readyWorkerRig) workTheTaskWithStatus(status string) {
	r.t.Helper()
	ctx := context.Background()
	pending := r.claim().Pending
	if pending == nil {
		r.t.Fatal("the tester holds no task to work")
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: pending.ID, AgentInvoked: true, Status: status},
	} {
		if err := r.machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("work the task: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
	if held := r.claim().Pending; held != nil {
		r.t.Fatalf("after its turn the tester still holds %+v, want the task retired with the turn", held)
	}
	r.report()
}

func (r *readyWorkerRig) report(kinds ...string) {
	r.t.Helper()
	putActivity(r.t, r.st, r.token, r.claim().Generation, kinds...)
}

func putActivity(t *testing.T, st *store.Store, token claim.Token, launch uint64, kinds ...string) {
	t.Helper()
	known, err := st.PutClaimActivity(context.Background(), token, launch, claim.SessionActivity{
		At: time.Now(), BackgroundWork: claim.BackgroundWork{Running: len(kinds) > 0, Kinds: kinds}})
	if err != nil || !known {
		t.Fatalf("report the activity of %s: known=%v, %v", token, known, err)
	}
}

func (r *readyWorkerRig) run() {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
	r.follow()
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

func (r *readyWorkerRig) follow() {
	if machine, found := r.sup.Machine(r.token); found {
		r.machine = machine
	}
}

func (r *readyWorkerRig) claim() supervise.Claim {
	r.follow()
	return r.machine.Claim()
}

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

func (r *readyWorkerRig) relaunched() int { return len(resumesOf(r.rt, r.token)) }

func (r *readyWorkerRig) observe(kind runtime.ObservationKind, displaced bool) {
	r.t.Helper()
	if err := r.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.claim().Locator, Kind: kind, Displaced: displaced, At: time.Now()}}); err != nil {
		r.t.Fatalf("observe the tester's process as %s: %v", kind, err)
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

var comeBacks = map[string]func(*readyWorkerRig){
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

func TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession(t *testing.T) {
	t.Parallel()
	for name, displaced := range taskComeBacks {
		t.Run(name, func(t *testing.T) {
			f := newTaskReadyRig(t)
			f.work("completed")
			f.report()
			done, prompts, starts := f.latest(), f.prompts(), f.starts()

			f.pass("reconcile the reported task while its session is live")
			f.noRepeat("on its live session", done, prompts, starts)

			f.die(displaced)
			f.pass("reconcile the reported task after the come-back")
			f.noRepeat("after the come-back", done, prompts, starts)
		})
	}
}

func TestEveryComeBackDeliversOwedWorkWithinTwoMinutes(t *testing.T) {
	t.Parallel()
	for name, displaced := range taskComeBacks {
		t.Run(name, func(t *testing.T) {
			f := newTaskReadyRig(t)
			f.work("")
			f.die(displaced)
			f.comeBack(readyTaskSession)
			ready, notice := f.m.Claim().LastReady, f.notice()
			if elapsed := notice.DeliveredAt.Sub(ready); ready.IsZero() || elapsed < 0 || elapsed > taskWithinOfReady {
				t.Fatalf("the owed task's recovery notice was acknowledged %s after ready %v, want within %s", elapsed, ready, taskWithinOfReady)
			}
			if task := f.owedTask(readyTaskText); task.TaskLaunch.Launch != 2 || task.DeliveredAt.IsZero() {
				t.Fatalf("after its recovery notice the returned worker holds %+v, want its acknowledged owed task on launch 2", task)
			}
		})
	}
}

func TestAComeBackWithATaskStillPendingGivesNoSecondCopy(t *testing.T) {
	t.Parallel()
	for name, displaced := range taskComeBacks {
		t.Run(name, func(t *testing.T) {
			f := newTaskReadyRig(t)
			delivered, before, starts := f.m.Claim().Pending.ID, f.prompts(), f.starts()

			f.die(displaced)
			f.comeBack(readyTaskSession)
			f.pass("reconcile the come-back again")

			if got := f.starts(); got != starts+1 {
				t.Fatalf("the come-back of a tester that holds its task started %d processes, want one", got-starts)
			}
			held := f.m.Claim().Pending
			var copies []string
			for _, prompt := range f.conn.Prompts()[before:] {
				if strings.Contains(prompt.Message, readyTaskText) {
					copies = append(copies, prompt.DeliveryID)
				}
			}
			if held == nil || !strings.Contains(held.Task, readyTaskText) || len(copies) != 1 || copies[0] != held.ID {
				t.Fatalf("after the come-back the tester holds %+v and its task went out in deliveries %v (first delivery %s), want the one task it holds sent once",
					held, copies, delivered)
			}
		})
	}
}

func TestAReplacementWithAMissingSessionReceivesThePhaseTask(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	f.work("")
	prompts, spawns := f.prompts(), f.spawns()
	f.issue.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	f.die(true)
	f.comeBack("ses-replacement")
	got := f.m.Claim()
	if got.Session != "ses-replacement" || f.spawns() != spawns+1 {
		t.Fatalf("the replacement runs session %q after %d fresh spawns, want one fresh spawn in session ses-replacement", got.Session, f.spawns()-spawns)
	}
	if held := f.launchTask("at its ready", readyTaskText); held.TaskLaunch.Launch != 2 {
		t.Fatalf("the replacement session holds %+v, want its testing task on launch 2", held)
	}
	if got := f.prompts(); got != prompts+1 {
		t.Fatalf("the replacement received %d prompts before and %d after, want its one task", prompts, got)
	}
}

func TestAnInterruptedPhaseTaskIsDeliveredAfterReplacement(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	ctx := context.Background()
	pending := rig.claim().Pending
	if err := rig.machine.Handle(ctx, supervise.StreamTurnStart{Claim: rig.token}); err != nil {
		t.Fatalf("start the task's turn: %v", err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	before := len(rig.conn.Prompts())
	comeBacks["a resume after a pod replacement"](rig)
	rig.run()
	rig.noCompletedPhase()
	if held := rig.claim().Pending; held == nil || held.Task != pending.Task || !held.Interrupted {
		t.Fatalf("after replacement the claim holds %+v, want interrupted task %q", held, pending.Task)
	}
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the interrupted task was not redelivered: %d prompts before and %d after", before, got)
	}
}

func TestAProviderErrorKeepsAndRedeliversThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	ctx := context.Background()
	pending := rig.claim().Pending
	for _, event := range []supervise.Event{
		supervise.StreamTurnStart{Claim: rig.token},
		supervise.StreamTurnEnd{Claim: rig.token},
		supervise.StreamPromptResult{Claim: rig.token, DeliveryID: pending.ID, AgentInvoked: true, Status: "completed", Error: "overloaded_error", HTTPStatus: 529},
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
	before := len(rig.conn.Prompts())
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
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the provider-error task was not redelivered: %d prompts before and %d after", before, got)
	}
}

func TestANewerPhaseEntryIsDeliveredAfterACompletedTask(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	f.work("completed")
	f.report()
	f.pass("settle the reported task")
	f.die(false)
	const newTask = "Test the revised entry."
	f.grant(newTask, 7)
	before := f.prompts()
	f.pass("start the newer attempt's launch")
	newer := f.latest()
	if newer.Attempt != readyTaskAttempts[1] || newer.Launch != 1 || newer.Claim != f.worker || newer.ProcessLocator == nil {
		t.Fatalf("the newer attempt's launch is %+v, want launch 1 of attempt %s started for the same worker %s", newer, readyTaskAttempts[1], f.worker)
	}
	f.ready(readyTaskSession)
	f.pass("reconcile the ready of the newer attempt's process")
	if held := f.owedTask(newTask); *held.TaskLaunch != newer.TaskLaunch || strings.Contains(held.Task, readyTaskText) {
		t.Fatalf("the tester holds %+v, want the newer attempt's task alone", held)
	}
	if got := f.prompts(); got != before+2 {
		t.Fatalf("the resumed session received %d prompts, want its recovery notice and the newer attempt's task", got-before)
	}
}

func TestDaemonBootRestoresTheWorkerWithoutRepeatingItsCompletedTask(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	f.work("completed")
	f.report()
	f.pass("settle the reported task")
	f.die(false)
	done, prompts, starts := f.latest(), f.prompts(), f.starts()
	f.restart()
	if c := f.m.Claim(); c.Session != readyTaskSession {
		t.Fatalf("the boot restored the tester in session %q, want %q", c.Session, readyTaskSession)
	}
	f.pass("reconcile the reported task at the boot")
	f.noRepeat("after the boot", done, prompts, starts)
}

func TestDaemonBootDeliversWorkWhenTheSavedSessionIsMissing(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	f.work("")
	f.die(false)
	f.restart()
	prompts := f.prompts()
	f.issue.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	f.comeBack("ses-boot-replacement")
	held := f.launchTask("at its ready", readyTaskText)
	if session := f.m.Claim().Session; session != "ses-boot-replacement" || held.TaskLaunch.Launch != 2 {
		t.Fatalf("the replacement session %q holds %+v, want its testing task on launch 2", session, held)
	}
	if got := f.prompts(); got != prompts+1 {
		t.Fatalf("the replacement received %d prompts before and %d after boot, want its one task", prompts, got)
	}
}

func TestDaemonBootRecoversACompletionWithNoWorkRevision(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	f.work("completed")
	f.die(false)
	f.restart()
	prompts := f.prompts()
	f.comeBack(readyTaskSession)
	if held := f.owedTask(readyTaskText); held.TaskLaunch.Launch != 2 {
		t.Fatalf("the completion Dispatch holds no report of left %+v, want the testing task on launch 2", held)
	}
	if got := f.prompts(); got != prompts+2 {
		t.Fatalf("the completion Dispatch holds no report of suppressed the task: %d prompts before and %d after, want its recovery notice and its task", prompts, got)
	}
}

func TestAPromptThatRanNoTurnKeepsItsPhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	before := len(rig.conn.Prompts())
	pending := rig.claim().Pending
	if err := rig.machine.Handle(context.Background(), supervise.StreamPromptResult{
		Claim: rig.token, DeliveryID: pending.ID, Status: "completed", Outcome: runtime.OutcomeNoTurnRun,
	}); err != nil {
		t.Fatalf("report the prompt that ran no turn: %v", err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	rig.noCompletedPhase()
	comeBacks["a relaunch after a death"](rig)
	rig.run()
	if held := rig.claim().Pending; held == nil || held.Task != pending.Task {
		t.Fatalf("the claim holds %+v, want the phase task that ran no turn", held)
	}
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the phase task was not delivered after no turn: %d prompts before and %d after", before, got)
	}
}

func TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"aborted", "error", ""} {
		t.Run(status, func(t *testing.T) {
			f := newTaskReadyRig(t)
			f.work(status)
			before := f.prompts()
			f.die(false)
			f.comeBack(readyTaskSession)
			if held := f.owedTask(readyTaskText); held.TaskLaunch.Launch != 2 {
				t.Fatalf("after %q the claim holds %+v, want the task on launch 2", status, held)
			}
			if got := f.prompts(); got != before+2 {
				t.Fatalf("after %q the come-back received %d prompts before and %d after, want its recovery notice and its task", status, before, got)
			}
		})
	}
}

// taskComeBacks name the ways a task worker's process ends before it comes back: true when a pod
// replacement displaced it.
var taskComeBacks = map[string]bool{
	"a relaunch after a death":         false,
	"a resume after a pod replacement": true,
}

const readyTaskText = "Test it."

const readyTaskSession = "ses-tester"

var readyTaskAttempts = []string{custodyTestAttempt, "5d0c8a35-8a3e-4f43-9a4e-1f6b8c0e2d71"}

// taskReadyRig runs one worker's task through the task workflow: Dispatch grants the task,
// launchSelectedTask starts and binds the worker's process, and the work reaches the worker as its
// task launch's delivery. A pass is what the task reconcile runs for the issue: it settles the
// deliveries of reported launches, then reconciles the task's slot.
type taskReadyRig struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	issue    *issueRig
	w        *workflowRuntime
	client   *readyTaskDispatch
	clock    *heldClock
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	worker   claim.Token
	m        *supervise.Machine
	conn     *fake.Conn
}

func newTaskReadyRig(t *testing.T) *taskReadyRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = specs{project: r.project, stateDir: t.TempDir(), prompts: composer}
	placement := report.Placement{Workspace: "worktree", PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := &readyTaskDispatch{store: st, placement: placement,
		confirmed: map[claim.TaskLaunch]report.Binding{}, receipts: map[claim.TaskLaunch]*report.Receipt{}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	f := &taskReadyRig{t: t, ctx: ctx, st: st, issue: r, w: w, client: client, clock: clock, conn: fake.NewConn()}
	f.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	f.grant(readyTaskText, 5)
	f.pass("start the first launch")
	first := f.latest()
	if first.Launch != 1 || first.ProcessGeneration == 0 || first.ProcessLocator == nil || f.starts() != 1 {
		t.Fatalf("first launch=%+v starts=%d, want one bound process", first, f.starts())
	}
	f.worker = first.Claim
	m, unpin, found, err := r.sup.MachineOf(ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("load the first launch's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	f.m = m
	f.ready(readyTaskSession)
	f.pass("bind and deliver the first launch's task")
	if held := f.m.Claim().Pending; held == nil || held.TaskLaunch == nil || *held.TaskLaunch != first.TaskLaunch ||
		!strings.Contains(held.Task, readyTaskText) || f.prompts() != 1 {
		t.Fatalf("the started tester holds %+v after %d prompts, want its task launch's task in one prompt", held, f.prompts())
	}
	return f
}

// grant has Dispatch grant a new attempt of the task, with the given instructions, and makes it the
// task's current attempt.
func (f *taskReadyRig) grant(text string, revision int64) {
	f.t.Helper()
	f.slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: revision}
	f.pass("take the task")
	team, err := f.st.TaskTeamRun(f.ctx, custodyTestIssue)
	if err != nil || team == "" || team != f.client.team || len(f.client.granted) != len(f.snapshot.Attempts)+1 {
		f.t.Fatalf("task team = %q, Dispatch team = %q, grants %v, err = %v; want one new grant", team, f.client.team, f.client.granted, err)
	}
	workspace := "worktree"
	attempt := dispatch.WorkflowAttempt{ID: f.client.granted[len(f.client.granted)-1], TaskKey: secondDeathTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull, Text: text}}
	for i := range f.snapshot.Attempts {
		f.snapshot.Attempts[i].Current = false
		attempt.Previous = f.snapshot.Attempts[i].ID
	}
	f.snapshot.Attempts = append(f.snapshot.Attempts, attempt)
	f.slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: attempt.ID, LaunchReady: true, ReadinessRevision: revision + 1}
}

// pass runs the task reconcile's steps for the issue, with the launches Dispatch confirmed and
// retired written into the current attempt.
func (f *taskReadyRig) pass(stage string) {
	f.t.Helper()
	if n := len(f.snapshot.Attempts); n != 0 {
		a := &f.snapshot.Attempts[n-1]
		a.Launches = nil
		for number := uint64(1); ; number++ {
			key := claim.TaskLaunch{Issue: custodyTestIssue, Task: secondDeathTask, Attempt: a.ID, Launch: number}
			if _, confirmed := f.client.confirmed[key]; !confirmed {
				break
			}
			a.Launches = append(a.Launches, dispatch.WorkflowLaunch{Number: number, Placement: &f.client.placement,
				Retired: slices.Contains(f.client.retired, key)})
		}
	}
	if err := f.w.settleTaskDeliveries(f.ctx, f.snapshot); err != nil {
		f.t.Fatalf("%s: settle the task deliveries: %v", stage, err)
	}
	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); err != nil {
		f.t.Fatalf("%s: %v", stage, err)
	}
	if f.m != nil {
		testwait.Returns(f.t, "the tester's machine's decisions in flight to end", f.m.Wait)
	}
}

func (f *taskReadyRig) latest() store.SavedTaskLaunch {
	f.t.Helper()
	l, found, err := f.st.LatestTaskLaunch(f.ctx, custodyTestIssue, secondDeathTask, f.slot.Attempt)
	if err != nil || !found {
		f.t.Fatalf("read the task's latest launch of attempt %s: found=%t err=%v", f.slot.Attempt, found, err)
	}
	return l
}

func (f *taskReadyRig) persisted() supervise.Claim {
	f.t.Helper()
	c, found, err := f.st.ReadClaim(f.ctx, f.worker)
	if err != nil || !found {
		f.t.Fatalf("read the durable claim: found=%t err=%v", found, err)
	}
	return c
}

func (f *taskReadyRig) spawns() int { return len(f.issue.rt.CallsOf("Spawn")) }

func (f *taskReadyRig) starts() int { return f.spawns() + len(f.issue.rt.CallsOf("Resume")) }

func (f *taskReadyRig) prompts() int { return len(f.conn.Prompts()) }

func (f *taskReadyRig) handle(event supervise.Event) {
	f.t.Helper()
	if err := f.m.Handle(f.ctx, event); err != nil {
		f.t.Fatalf("handle %T: %v", event, err)
	}
	testwait.Returns(f.t, "the tester's machine's decisions in flight to end", f.m.Wait)
}

// ready has the worker's started process register in the session and say it is ready.
func (f *taskReadyRig) ready(session string) {
	f.t.Helper()
	f.issue.conns.Register(f.worker, f.conn)
	c := f.m.Claim()
	f.handle(supervise.RequestRegister{Claim: f.worker, Generation: c.Generation, Session: session,
		SessionFile: "/sessions/tester.jsonl", PluginContract: api.DaemonAPIVersion()})
	f.handle(supervise.RequestReady{Claim: f.worker, Generation: c.Generation, Session: session})
}

// work runs the turn of the task the worker holds, ending with the given result.
func (f *taskReadyRig) work(status string) {
	f.t.Helper()
	pending := f.m.Claim().Pending
	if pending == nil {
		f.t.Fatal("the tester holds no task to work")
	}
	f.handle(supervise.StreamTurnStart{Claim: f.worker, DeliveryID: pending.ID})
	f.handle(supervise.StreamTurnEnd{Claim: f.worker})
	f.handle(supervise.StreamPromptResult{Claim: f.worker, DeliveryID: pending.ID, AgentInvoked: true, Status: status})
}

// report has Dispatch accept the worker's report of its current launch, as `dispatch report` does.
func (f *taskReadyRig) report() {
	f.t.Helper()
	l := f.latest()
	if l.Session == "" {
		f.t.Fatalf("launch %+v recorded no session to report from", l)
	}
	receipt := &report.Receipt{ID: "receipt-" + l.Attempt, Issue: l.Issue, Run: l.Attempt, Launch: l.Launch, Session: l.Session,
		Status: report.Accepted, Facts: report.Facts{Summary: "Tested."}}
	f.snapshot.Attempts[len(f.snapshot.Attempts)-1].Report = receipt
	f.client.receipts[l.TaskLaunch] = receipt
}

// die ends the worker's process; displaced says a pod replacement ended it.
func (f *taskReadyRig) die(displaced bool) {
	f.t.Helper()
	c := f.m.Claim()
	if c.Locator == nil {
		f.t.Fatalf("the tester runs no process to end: %+v", c)
	}
	f.clock.advance(time.Second)
	f.issue.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	f.handle(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone,
		Displaced: displaced, At: f.clock.Now()}})
	if ended := f.persisted(); ended.ProcessEndedAt().IsZero() || ended.ProcessEnded.Generation != c.Generation {
		f.t.Fatalf("after its death the tester is %s with end %+v, want the end of its process at launch %d", ended.State, ended.ProcessEnded, c.Generation)
	}
}

// comeBack runs the pass that starts the worker's next launch, the ready of its process in the
// session, and the pass that delivers the launch's task.
func (f *taskReadyRig) comeBack(session string) {
	f.t.Helper()
	before, starts := f.latest(), f.starts()
	f.pass("start the come-back's launch")
	if l := f.latest(); l.Launch != before.Launch+1 || l.Claim != f.worker || l.ProcessLocator == nil || f.starts() <= starts {
		f.t.Fatalf("the come-back's launch is %+v after %d starts, want launch %d started for %s", l, f.starts()-starts, before.Launch+1, f.worker)
	}
	f.ready(session)
	f.pass("reconcile the come-back's ready")
}

// notice fails unless the come-back's ready was given the recovery notice of its owed task, and
// returns it.
func (f *taskReadyRig) notice() supervise.Delivery {
	f.t.Helper()
	held := f.m.Claim().Pending
	if held == nil || !held.Relaunch() || held.TaskLaunch != nil || held.DeliveredAt.IsZero() {
		f.t.Fatalf("the come-back holds %+v, want the delivered recovery notice of its owed task", held)
	}
	return *held
}

// owedTask works the come-back's recovery notice and runs the pass that delivers the task of the
// come-back's launch, and returns that task.
func (f *taskReadyRig) owedTask(text string) supervise.Delivery {
	f.t.Helper()
	f.notice()
	f.work("completed")
	f.pass("deliver the come-back's task after its recovery notice")
	return f.launchTask("after its recovery notice", text)
}

// launchTask fails unless the worker holds the acknowledged task of the current launch, with the
// given instructions, and returns it.
func (f *taskReadyRig) launchTask(stage, text string) supervise.Delivery {
	f.t.Helper()
	l, held := f.latest(), f.m.Claim().Pending
	if held == nil || held.TaskLaunch == nil || *held.TaskLaunch != l.TaskLaunch || !strings.Contains(held.Task, text) || held.DeliveredAt.IsZero() {
		f.t.Fatalf("%s the come-back holds %+v, want the acknowledged task of its launch %+v", stage, held, l.TaskLaunch)
	}
	return *held
}

// noRepeat fails unless the worker holds no task and nothing started, prompted or launched since
// its reported launch done.
func (f *taskReadyRig) noRepeat(stage string, done store.SavedTaskLaunch, prompts, starts int) {
	f.t.Helper()
	if l := f.latest(); l.TaskLaunch != done.TaskLaunch || f.starts() != starts {
		f.t.Fatalf("%s the reported task has launch %+v after %d starts, want its reported launch %+v and no start", stage, l, f.starts()-starts, done.TaskLaunch)
	}
	if held := f.m.Claim().Pending; held != nil {
		f.t.Fatalf("%s the tester holds %+v, want no repeated task", stage, held)
	}
	if got := f.prompts(); got != prompts {
		f.t.Fatalf("%s the same session received %d prompts, want %d without a repeated task", stage, got, prompts)
	}
}

// restart stops the supervisor and restores the worker's claim from PostgreSQL in a new one, as a
// daemon boot does.
func (f *taskReadyRig) restart() {
	f.t.Helper()
	old := f.issue.sup
	saved := f.persisted()
	old.stop()
	life, cancel := context.WithCancel(f.ctx)
	f.t.Cleanup(cancel)
	restored := newSupervisor(life, f.st, old.project, old.dispatchProject, old.stateDir, old.log)
	restored.deps = old.deps
	conns := fake.NewConns()
	restored.deps.Store, restored.deps.Conns = f.st, conns
	f.t.Cleanup(restored.stop)
	if _, err := restored.restore(f.ctx, []supervise.Claim{saved}); err != nil {
		f.t.Fatalf("restore the tester from PostgreSQL: %v", err)
	}
	f.issue.sup, f.issue.conns, f.w.outbox.supervisor = restored, conns, restored
	m, unpin, found, err := restored.MachineOf(f.ctx, f.worker)
	if err != nil || !found || m == f.m {
		f.t.Fatalf("the restored supervisor has no new machine for the tester: found=%t err=%v", found, err)
	}
	f.t.Cleanup(unpin)
	f.m = m
}

// readyTaskDispatch is the task workflow's Dispatch for one task: it grants an attempt for each
// take, confirms each launch reservation the store holds, and returns a launch's receipt when its
// worker reported. It confirms a reported launch too, so the daemon's own refusal to give a
// reported task again is what a test of it reads.
type readyTaskDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store     *store.Store
	placement report.Placement
	team      string
	granted   []string
	confirmed map[claim.TaskLaunch]report.Binding
	retired   []claim.TaskLaunch
	receipts  map[claim.TaskLaunch]*report.Receipt
}

func (d *readyTaskDispatch) TakeTask(_ context.Context, issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
	if issue != custodyTestIssue || task != secondDeathTask || input.RequestID == "" || input.TeamRun == "" ||
		len(d.granted) == len(readyTaskAttempts) {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected task take: issue=%s task=%s input=%+v granted=%v", issue, task, input, d.granted)
	}
	d.team = input.TeamRun
	attempt := readyTaskAttempts[len(d.granted)]
	d.granted = append(d.granted, attempt)
	return dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: d.team}, nil
}

func (d *readyTaskDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	if binding.TeamRun != d.team || binding.BindingID == "" {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %+v: binding=%+v", key, binding)
	}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.BindingID != binding.BindingID || l.EndedAt != nil {
		return report.Confirmation{}, fmt.Errorf("launch %+v confirmation has no matching active reservation: launch=%+v err=%v", key, l, err)
	}
	d.confirmed[key] = binding
	return report.Confirmation{Placement: &d.placement}, nil
}

func (d *readyTaskDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.EndedAt == nil || l.BindingID != d.confirmed[key].BindingID {
		return report.Retirement{}, fmt.Errorf("retirement of launch %+v has no matching durable end: launch=%+v err=%v", key, l, err)
	}
	d.retired = append(d.retired, key)
	return report.Retirement{Receipt: d.receipts[key]}, nil
}
