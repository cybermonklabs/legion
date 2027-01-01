package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type cutShortRosterDispatch struct {
	*secondDeathDispatch
}

func (d cutShortRosterDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err == nil && l.EndedAt != nil && l.ProcessGeneration == 0 && l.ProcessLocator == nil {
		d.retired = append(d.retired, number)
		return report.Retirement{}, nil
	}
	return d.secondDeathDispatch.RetireReportLaunch(ctx, issue, attempt, number)
}

type stoppedWorkerDispatch struct {
	cutShortRosterDispatch
}

func (d stoppedWorkerDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil {
		return report.Retirement{}, err
	}
	c, found, err := d.store.ReadClaim(ctx, l.Claim)
	if err != nil || !found || l.EndedAt == nil || c.Locator != nil {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d of a worker that is not stopped: launch=%+v process=%+v found=%t err=%v", number, l, c.Locator, found, err)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}

type pausedTaskWorker struct {
	t         *testing.T
	st        *store.Store
	rig       *issueRig
	clock     *heldClock
	log       *slog.Logger
	tasks     *taskIssueQueue
	pauses    *projectPause
	work      *workflowRuntime
	placement report.Placement
	snapshot  dispatch.WorkflowSnapshot
	slot      dispatch.WorkflowTaskSlot
}

func newPausedTaskWorker(t *testing.T) *pausedTaskWorker {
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
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	log := slog.New(slog.NewJSONHandler(&testlog.Buffer{}, nil))
	tasks := &taskIssueQueue{roster: make(chan struct{}, 1)}
	pz := &projectPause{store: st, project: "LEGION", now: time.Now, log: log, supervisor: r.sup,
		workflow: &workflowRuntime{pool: st.Pool(), log: log, taskIssues: tasks}}
	if pz.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Effects: pz, Log: log}); err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Paused, r.sup.deps.PausedController = pz.service.Paused, pz.service.ControllerPaused
	r.sup.deps.PauseStands, r.sup.deps.PauseLaunchOwed = pz.pauseStands, pz.launchOwed

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := cutShortRosterDispatch{secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("take the selected task: %v", err)
	}
	team, err := st.TaskTeamRun(ctx, custodyTestIssue)
	if err != nil || team == "" {
		t.Fatalf("the selected task's team = %q, %v", team, err)
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	return &pausedTaskWorker{t: t, st: st, rig: r, clock: clock, log: log, tasks: tasks, pauses: pz, work: w,
		placement: placement, snapshot: snapshot, slot: slot}
}

func (x *pausedTaskWorker) starts() int {
	return len(x.rig.rt.CallsOf("Spawn")) + len(x.rig.rt.CallsOf("Resume"))
}

func (x *pausedTaskWorker) launch() store.SavedTaskLaunch {
	x.t.Helper()
	launch, found, err := x.st.LatestTaskLaunch(x.t.Context(), custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found {
		x.t.Fatalf("read the task's launch: found=%t err=%v", found, err)
	}
	return launch
}

func (x *pausedTaskWorker) machine() *supervise.Machine {
	x.t.Helper()
	m, unpin, found, err := x.rig.sup.MachineOf(x.t.Context(), x.launch().Claim)
	if err != nil || !found {
		x.t.Fatalf("load the task worker's machine: found=%t err=%v", found, err)
	}
	x.t.Cleanup(unpin)
	return m
}

func (x *pausedTaskWorker) pause() (record.OutboxRow, *outbox) {
	x.t.Helper()
	ctx := x.t.Context()
	held, _, err := x.st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		x.t.Fatalf("pause LEGION: %v", err)
	}
	if err := x.pauses.service.Refresh(ctx); err != nil {
		x.t.Fatal(err)
	}
	row := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := x.st.Pool().QueryRow(ctx, `select id, issue, payload from outbox where kind = 'supervise'
		and payload->>'op' = 'pause_stop'`).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		x.t.Fatalf("the premise: read the stop row pause %d wrote for the task worker: %v", held.ID, err)
	}
	return row, &outbox{pool: x.st.Pool(), records: record.NewStore(), supervisor: x.rig.sup, trees: x.st, project: x.rig.project,
		dispatchProject: "LEGION", log: x.log, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		requestRoster: x.tasks.requestRoster}
}

func (x *pausedTaskWorker) requireOneStart(m *supervise.Machine, after string) {
	x.t.Helper()
	before := x.starts()
	for pass := range 2 {
		if err := x.work.launchSelectedTask(x.t.Context(), x.snapshot, x.slot); err != nil {
			x.t.Fatalf("roster pass %d after %s: %v", pass+1, after, err)
		}
		testwait.Returns(x.t, "the task worker's decisions in flight to end", m.Wait)
	}
	if got, c := x.starts()-before, m.Claim(); got != 1 || c.Locator == nil {
		x.t.Fatalf("after %s two roster passes made %d runtime starts and left the task worker %s with process %+v; want exactly one start of a live process",
			after, got, c.State, c.Locator)
	}
}

// TestATaskWorkerWhoseCutShortStartItsOwnRetryEndedAfterTheResumeIsStartedOnceByTheRosterPass: a Dispatch task worker's
// first confirmed start, made by the pass a task roster read runs (launchSelectedTask), is cut short by a pause's stop
// whose end fails once while the pause stands. The project resumes, the stop row tried again finds its pause ended and
// does nothing, and the claim's own retry then ends the start. Only a roster pass starts a task worker's process, and
// the resume's own pass ran while the start was still launching. The retry's end must ask a new roster read, and the
// passes that read runs must start the worker exactly once.
func TestATaskWorkerWhoseCutShortStartItsOwnRetryEndedAfterTheResumeIsStartedOnceByTheRosterPass(t *testing.T) {
	t.Parallel()
	x := newPausedTaskWorker(t)
	ctx, r, clock, tasks, pz, w := t.Context(), x.rig, x.clock, x.tasks, x.pauses, x.work
	planted := errors.New("planted: the store did not answer whether the pause stands")
	var failStands atomic.Bool
	r.sup.deps.PauseStands = func(ctx context.Context, id int64) error {
		if failStands.CompareAndSwap(true, false) {
			return planted
		}
		return pz.pauseStands(ctx, id)
	}

	cutOnce := holdTheFirstStart(r.rt)
	first := make(chan error, 1)
	go func() { first <- w.launchSelectedTask(ctx, x.snapshot, x.slot) }()
	testwait.Receive(t, "the roster pass's start reaching the runtime", cutOnce.entered)
	m := x.machine()

	row, runner := x.pause()
	failStands.Store(true)
	stopped := make(chan error, 1)
	go func() { stopped <- runner.execute(ctx, row) }()
	testwait.Receive(t, "the stop cutting the start short", cutOnce.cut)
	close(cutOnce.release)
	firstErr := testwait.Receive(t, "the cut-short roster pass's answer", first)
	if err := testwait.Receive(t, "the stop row's first answer", stopped); !errors.Is(err, planted) {
		t.Fatalf("the premise: the stop's end answered %v (the roster pass answered %v), want the planted failure", err, firstErr)
	}
	if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the premise: after the failed end the task worker is %s with process %+v, want it launching over no process", c.State, c.Locator)
	}
	if _, _, err := pz.service.Resume(ctx, pauseOperator); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the stop row tried again after the resume answered %v, want it done without acting", err)
	}
	if c := m.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the premise: after the resume and the stop row's second try the task worker is %s, want it still launching for its own retry to end", c.State)
	}
	select {
	case <-tasks.roster:
	default:
	}
	retried := make(chan int, 1)
	go func() { retried <- clock.fireKind(supervise.TimerPause) }()
	if n := testwait.Receive(t, "the claim's own retry of the end", retried); n != 1 {
		t.Fatalf("retries of the end fired = %d, want one", n)
	}
	if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the claim's own retry left the task worker %s with process %+v, want it queued", c.State, c.Locator)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "a new task roster read after the end the claim's own retry made", pauseWakeWaitWhy+
		"; without one no roster pass runs, and nothing starts the queued task worker", tasks.roster)

	x.requireOneStart(m, "the retry's end")
}

type claimEndWriteFailure struct {
	supervise.Store
	err   error
	armed atomic.Bool
}

func (s *claimEndWriteFailure) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if c.State == supervise.StateQueued && s.armed.CompareAndSwap(true, false) {
		return false, s.err
	}
	return s.Store.PutClaim(ctx, c)
}

// TestATaskWorkerHandedItsTaskWhileAPauseStopsItIsStartedOnceWhenTheWriteOfItsEndFails: a Dispatch task worker is ready
// for its task when a pause's stop reaches it, so the stop owes it no start. The project resumes while the runtime still
// stops the process, and the roster pass which the resume asks hands the task to the worker that is ending. The store
// then does not take the write of the end. The worker is queued with a task and no process, the resume's pass has ended
// with no error, and only a roster pass starts a task worker. So the stop must ask a new roster read, and the passes
// which that read runs must start the worker exactly once.
func TestATaskWorkerHandedItsTaskWhileAPauseStopsItIsStartedOnceWhenTheWriteOfItsEndFails(t *testing.T) {
	t.Parallel()
	x := newPausedTaskWorker(t)
	ctx, r := t.Context(), x.rig
	x.work.dispatch = stoppedWorkerDispatch{x.work.dispatch.(cutShortRosterDispatch)}
	writes := &claimEndWriteFailure{Store: x.st, err: &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}}
	r.sup.deps.Store = writes
	if err := x.work.launchSelectedTask(ctx, x.snapshot, x.slot); err != nil {
		t.Fatalf("start the task worker: %v", err)
	}
	m, worker := x.machine(), x.launch().Claim
	r.conns.Register(worker, fake.NewConn())
	r.sayReady(worker, m)
	testwait.Returns(t, "the task worker's registration to settle", m.Wait)
	if c := m.Claim(); c.State != supervise.StateReady || c.Pending != nil || x.launch().Session != "" {
		t.Fatalf("the premise: the task worker is %s with task %+v and its launch is bound to session %q, want it ready and not given its task",
			c.State, c.Pending, x.launch().Session)
	}
	x.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &x.placement}}

	stopping, stop := make(chan struct{}, 4), make(chan struct{})
	letStop := sync.OnceFunc(func() { close(stop) })
	t.Cleanup(letStop)
	r.rt.HoldStop(func(runtime.Locator) {
		stopping <- struct{}{}
		<-stop
	})
	row, runner := x.pause()
	stopped := make(chan error, 1)
	go func() { stopped <- runner.execute(ctx, row) }()
	testwait.Receive(t, "the pause's stop reaching the runtime", stopping)
	if _, _, err := x.pauses.service.Resume(ctx, pauseOperator); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	testwait.Receive(t, "the roster read the resume asks", x.tasks.roster)
	handed := make(chan error, 1)
	go func() { handed <- x.work.launchSelectedTask(ctx, x.snapshot, x.slot) }()
	testwait.WithinPolling(t, pauseWakeWait, testwait.Poll, "the resume's roster pass to bind the task to the session that is ending",
		func() bool { return x.launch().Session != "" })
	writes.armed.Store(true)
	letStop()
	stopErr := testwait.Receive(t, "the stop row's first answer", stopped)
	if !errors.Is(stopErr, writes.err) {
		t.Fatalf("the premise: the stop answered %v, want the failed write of the worker's end", stopErr)
	}
	if err := testwait.Receive(t, "the end of the resume's roster pass", handed); err != nil {
		t.Fatalf("the premise: the resume's roster pass answered %v, want no error, so that nothing repeats it", err)
	}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the stop row tried again after the resume answered %v, want it done", err)
	}
	testwait.Returns(t, "the task worker's decisions in flight to end", m.Wait)
	c := m.Claim()
	if c.State != supervise.StateQueued || c.Locator != nil || c.Pending == nil || c.Pending.TaskLaunch == nil {
		t.Fatalf("the premise: the task worker is %s with process %+v and task %+v, want it queued with its task and no process",
			c.State, c.Locator, c.Pending)
	}
	select {
	case <-x.tasks.roster:
	default:
		t.Fatalf("task worker %s holds launch %d of its task and runs no process, and nothing asks the task roster read that would start it: the resume's own read is used, and the stop row is done after its first answer %q",
			worker, c.Pending.TaskLaunch.Launch, stopErr)
	}
	x.requireOneStart(m, "the stop's end")
}
