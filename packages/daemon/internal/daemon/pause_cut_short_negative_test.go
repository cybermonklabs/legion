package daemon

import (
	"context"
	"errors"
	"log/slog"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

type cutShortNegativeRig struct {
	*cutShortRig
	planted    error
	failStands *atomic.Bool
	held       store.Pause
	stopRunner *outbox
	stopRow    record.OutboxRow
}

func newCutShortNegativeRig(t *testing.T) *cutShortNegativeRig {
	t.Helper()
	n := &cutShortNegativeRig{planted: errors.New("planted: the store did not answer whether the pause stands"), failStands: &atomic.Bool{}}
	n.cutShortRig = newCutShortRig(t, false, func(r *cutShortRig) {
		r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(r.st), r.st.LiftClaimStop
		r.sup.deps.PauseStands = func(ctx context.Context, pauseID int64) error {
			if n.failStands.CompareAndSwap(true, false) {
				return n.planted
			}
			return r.pauses.pauseStands(ctx, pauseID)
		}
	})
	return n
}

func (n *cutShortNegativeRig) cutThePacingStartShort(t *testing.T, endFails bool) {
	t.Helper()
	r := n.cutShortRig
	if err := r.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.worker.Token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("ask the implementer's launch: %v", err)
	}
	parked := r.machine.View()
	if parked.State != supervise.StateLaunching || parked.Locator != nil || parked.WakeWaiting == nil ||
		parked.WakeWaiting.Kind != supervise.WakeLaunch || r.launches() != 0 {
		t.Fatalf("the premise: the implementer is %s recording %+v with wake %+v after %d launches, want it launching with no process while the pacing holds its start",
			parked.State, parked.Locator, parked.WakeWaiting, r.launches())
	}
	turn := parked.WakeWaiting.At
	r.clock.advance(turn.Sub(r.clock.Now()))
	fired := make(chan int, 1)
	go func() { fired <- r.clock.fireAt(turn) }()
	testwait.Receive(t, "the pacing's start reaching the runtime", r.start.entered)

	n.held = r.pauseLegion()
	if stops := r.stops(n.held.ID, claim.RoleImplementer); len(stops) != 1 || stops[0] != (pauseStopRecord{}) {
		t.Fatalf("the premise: pause %d holds the implementer's stops %+v, want one open stop of the launching implementer", n.held.ID, stops)
	}
	n.stopRunner = (&workflowRuntime{pool: r.pool, records: record.NewStore(), projectID: "legion", dispatchProject: "LEGION",
		log: r.pauses.log, handlers: r.handlers, taskIssues: r.tasks}).newOutbox(nil, r.sup, r.st, nil, false)
	n.stopRow = mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleImplementer, Generation: 1, Pause: n.held.ID, Reason: "project LEGION is paused"}, time.Now())
	n.failStands.Store(endFails)
	stopped := make(chan error, 1)
	go func() { stopped <- n.stopRunner.execute(r.ctx, n.stopRow) }()
	testwait.Receive(t, "the stop cutting the pacing's start short", r.start.cut)
	close(r.start.release)
	if got := testwait.Receive(t, "the pacing's turn to end", fired); got != 1 {
		t.Fatalf("timers fired at the implementer's pacing turn = %d, want one", got)
	}
	stopErr := testwait.Receive(t, "the stop row's first answer", stopped)
	c := r.machine.Claim()
	if endFails {
		if !errors.Is(stopErr, n.planted) || n.failStands.Load() || c.State != supervise.StateLaunching || c.Locator != nil ||
			r.clock.liveOfKind(supervise.TimerPause) != 1 {
			t.Fatalf("the premise: the stop's end of the start it cut short answered %v, the planted failure taken %t, and left the implementer %s with process %+v and %d retries of its end armed; want the end failed on the planted error with the claim still launching over no process and its own retry armed\nlog:\n%s",
				stopErr, !n.failStands.Load(), c.State, c.Locator, r.clock.liveOfKind(supervise.TimerPause), r.logs.String())
		}
		if got := len(loggedMessages(t, r.logs.String(), cutShortEndFailedLine)); got != 1 {
			t.Fatalf("the premise: lines %q = %d, want one\nlog:\n%s", cutShortEndFailedLine, got, r.logs.String())
		}
		return
	}
	stops, rows := r.stops(n.held.ID, claim.RoleImplementer), r.starts(claim.RoleImplementer)
	if stopErr != nil || c.State != supervise.StateQueued || c.Locator != nil || len(rows) != 0 ||
		len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the premise: the stop's end of the start it cut short answered %v and left the implementer %s with process %+v, its stops of pause %d %+v and its start rows %+v; want it ended and queued while the pause stands, with one stop ended stopped that records the launch the pause owes and no start row\nlog:\n%s",
			stopErr, c.State, c.Locator, n.held.ID, stops, rows, r.logs.String())
	}
}

func (n *cutShortNegativeRig) stop(t *testing.T, by supervise.Asker) {
	t.Helper()
	r := n.cutShortRig
	if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.worker.Token, By: by, Asked: true}); err != nil {
		t.Fatalf("the stop asked by %s of the implementer while pause %d stands: %v", by, n.held.ID, err)
	}
	c := r.machine.Claim()
	stored, found, err := r.st.ReadClaim(r.ctx, r.worker.Token)
	if c.State != supervise.StateQueued || c.Locator != nil || !c.StopHolds() || err != nil || !found || !stored.StopHolds() {
		t.Fatalf("the stop asked by %s left the implementer %s with process %+v and its stop holding %t, stored with its stop holding %t (found %t, %v); want it queued over no process with the stop's mark in memory and in the store",
			by, c.State, c.Locator, c.StopHolds(), stored.StopHolds(), found, err)
	}
}

func (n *cutShortNegativeRig) resumeAndRetry(t *testing.T) (store.Pause, int) {
	t.Helper()
	r := n.cutShortRig
	ended := r.resume()
	if err := n.stopRunner.execute(r.ctx, n.stopRow); err != nil {
		t.Fatalf("the stop row tried again after the resume answered %v, want it done without acting", err)
	}
	select {
	case <-r.tasks.roster:
	default:
	}
	retries := make(chan int, 1)
	go func() { retries <- r.clock.fireKind(supervise.TimerPause) }()
	fired := testwait.Receive(t, "the claim's own retries of the end", retries)
	testwait.Returns(t, "the implementer's decisions in flight to end", r.machine.Wait)
	return ended, fired
}

// TestAStartAPauseStopCutShortStartsNoMoreWhenAPersonOrTheControllerStopsItsClaimBeforeTheResume: the wake pacing
// starts a worker, and a pause's stop cuts that start short. Before the resume, a person (legion claims stop) or the
// controller stops the claim, and after the resume, the stop row tried again and the claim's own retry of the end
// start nothing: the worker launches no more, and no pause or wake timer is left armed. When the stop's end of the
// cut-short start failed once, the order in which the end that owes the launch lands after the resume, the asked
// stop's own end drops the claim's held end, so its retry ends nothing again and records no launch owed: those cases
// catch an asked stop that leaves the held end armed. When the end landed while the pause stood and recorded the
// launch the pause owes, the stop's mark makes the resume leave that launch. Each control runs the same order with no
// stop and sees exactly one launch more.
func TestAStartAPauseStopCutShortStartsNoMoreWhenAPersonOrTheControllerStopsItsClaimBeforeTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		by       supervise.Asker
		endFails bool
		stop     bool
	}{
		{name: "a person's stop after the end of the cut-short start failed", by: supervise.AskedByOperator, endFails: true, stop: true},
		{name: "the controller's stop after the end of the cut-short start failed", by: supervise.AskedByController, endFails: true, stop: true},
		{name: "a person's stop after the end of the cut-short start recorded the launch the pause owes", by: supervise.AskedByOperator, stop: true},
		{name: "the controller's stop after the end of the cut-short start recorded the launch the pause owes", by: supervise.AskedByController, stop: true},
		{name: "control: no stop after the end of the cut-short start failed", endFails: true},
		{name: "control: no stop after the end of the cut-short start recorded the launch the pause owes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cutShortStoppedBeforeTheResume(t, tc.by, tc.endFails, tc.stop)
		})
	}
}

func cutShortStoppedBeforeTheResume(t *testing.T, by supervise.Asker, endFails, stop bool) {
	n := newCutShortNegativeRig(t)
	r := n.cutShortRig
	n.cutThePacingStartShort(t, endFails)
	if stop {
		n.stop(t, by)
	}
	ended, retries := n.resumeAndRetry(t)
	rows, stops := r.starts(claim.RoleImplementer), r.stops(n.held.ID, claim.RoleImplementer)

	if !stop {
		if c := r.machine.Claim(); endFails && retries != 1 || c.State != supervise.StateQueued || c.Locator != nil {
			t.Fatalf("control: after pause %d's resume %d retries of the end fired and left the implementer %s with process %+v; want it ended and queued\nlog:\n%s",
				ended.ID, retries, c.State, c.Locator, r.logs.String())
		}
		if !r.relaunches(t) {
			view := r.machine.View()
			t.Fatalf("control: within %s (%s) of pause %d's resume the implementer launched %d time(s), want a second launch; it is %s with process %+v, wake %+v and start rows %+v\nlog:\n%s",
				pauseWakeWait, pauseWakeWaitWhy, ended.ID, r.launches(), view.State, view.Locator, view.WakeWaiting, r.starts(claim.RoleImplementer), r.logs.String())
		}
		r.requireOneRelaunch(t, n.held.ID)
		return
	}

	want := pauseStopRecord{end: store.PauseStopCancelled}
	if !endFails {
		want = pauseStopRecord{end: store.PauseStopStopped, owed: true}
	}
	if len(rows) != 0 || len(stops) != 1 || stops[0] != want {
		t.Fatalf("after the stop asked by %s and pause %d's resume, the implementer's start rows are %+v and its stops of the pause %+v; want no start row and the one stop %+v\nlog:\n%s",
			by, ended.ID, rows, stops, want, r.logs.String())
	}
	if r.relaunches(t) {
		view := r.machine.View()
		t.Fatalf("the implementer the stop asked by %s left queued launched %d time(s) after pause %d's resume, want only the start the pause cut short; it is %s with process %+v\nlog:\n%s",
			by, r.launches(), ended.ID, view.State, view.Locator, r.logs.String())
	}
	c := r.machine.Claim()
	stored, found, err := r.st.ReadClaim(r.ctx, r.worker.Token)
	if got := r.launches(); got != 1 || c.State != supervise.StateQueued || c.Locator != nil || !c.StopHolds() ||
		err != nil || !found || !stored.StopHolds() {
		t.Fatalf("within %s of pause %d's resume (%d retries of the end fired) the implementer launched %d time(s) and is %s with process %+v, its stop holding %t and stored with it holding %t (found %t, %v); want the one cut-short start, queued over no process with the stop's mark kept\nlog:\n%s",
			pauseWakeWait, ended.ID, retries, got, c.State, c.Locator, c.StopHolds(), stored.StopHolds(), found, err, r.logs.String())
	}
	for _, line := range []string{cutShortOwedLaunchLine, endCutShortAgainLine} {
		if got := len(loggedMessages(t, r.logs.String(), line)); got != 0 {
			t.Fatalf("lines %q = %d after the stop asked by %s, want none\nlog:\n%s", line, got, by, r.logs.String())
		}
	}
	for _, kind := range []supervise.TimerKind{supervise.TimerPause, supervise.TimerWake, supervise.TimerRelaunch} {
		if live := r.clock.liveOfKind(kind); live != 0 {
			t.Fatalf("after the stop asked by %s the implementer holds %d live %s timer(s), want none\nlog:\n%s", by, live, kind, r.logs.String())
		}
	}
	if waiting := r.machine.View().WakeWaiting; waiting != nil {
		t.Fatalf("after the stop asked by %s the implementer holds the paced wake %+v, want none\nlog:\n%s", by, waiting, r.logs.String())
	}
}

// TestATaskWorkerWhoseCutShortStartWasStoppedBeforeTheResumeIsStartedByNoRosterPass: a Dispatch task worker's
// confirmed start, made by a task roster pass, is cut short by a pause's stop whose end fails once while the pause
// stands. Before the resume, a person or the controller stops the claim. The resume, the stop row tried again and the
// claim's own retry of the end leave the claim queued with the stop's mark, and the roster passes that follow start no
// process. The lift case lifts the stop's mark before those passes, as a new task does, and they start the worker
// exactly once: the zero comes from the mark, which the task start gate of launchSelectedTask reads, and not from the
// end the stop made. The control runs the same order with no stop, and the roster passes start the worker exactly
// once.
func TestATaskWorkerWhoseCutShortStartWasStoppedBeforeTheResumeIsStartedByNoRosterPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		by   supervise.Asker
		stop bool
		lift bool
	}{
		{name: "a person's stop", by: supervise.AskedByOperator, stop: true},
		{name: "the controller's stop", by: supervise.AskedByController, stop: true},
		{name: "lift: a person's stop lifted before the roster passes", by: supervise.AskedByOperator, stop: true, lift: true},
		{name: "control: no stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rosterPassAfterAStopBeforeTheResume(t, tc.by, tc.stop, tc.lift)
		})
	}
}

func rosterPassAfterAStopBeforeTheResume(t *testing.T, by supervise.Asker, stop, lift bool) {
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
	r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(st), st.LiftClaimStop
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	logs := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	tasks := &taskIssueQueue{roster: make(chan struct{}, 1)}
	pz := &projectPause{store: st, project: "LEGION", now: time.Now, log: log, supervisor: r.sup,
		workflow: &workflowRuntime{pool: st.Pool(), log: log, taskIssues: tasks}}
	if pz.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Effects: pz, Log: log}); err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Paused, r.sup.deps.PausedController = pz.service.Paused, pz.service.ControllerPaused
	planted := errors.New("planted: the store did not answer whether the pause stands")
	var failStands atomic.Bool
	r.sup.deps.PauseStands = func(ctx context.Context, id int64) error {
		if failStands.CompareAndSwap(true, false) {
			return planted
		}
		return pz.pauseStands(ctx, id)
	}
	r.sup.deps.PauseLaunchOwed = pz.launchOwed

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

	cutOnce := holdTheFirstStart(r.rt)
	starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
	first := make(chan error, 1)
	go func() { first <- w.launchSelectedTask(ctx, snapshot, slot) }()
	testwait.Receive(t, "the roster pass's start reaching the runtime", cutOnce.entered)
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found {
		t.Fatalf("read the task's launch: found=%t err=%v", found, err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the task worker's machine: found=%t err=%v", found, err)
	}
	defer unpin()

	held, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	if err := pz.service.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	row := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := st.Pool().QueryRow(ctx, `select id, issue, payload from outbox where kind = 'supervise'
		and payload->>'op' = 'pause_stop'`).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		t.Fatalf("the premise: read the stop row pause %d wrote for the task worker: %v", held.ID, err)
	}
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), supervisor: r.sup, trees: st, project: r.project,
		dispatchProject: "LEGION", log: log, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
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

	if stop {
		if err := m.Handle(ctx, supervise.RequestStop{Claim: launch.Claim, By: by, Asked: true}); err != nil {
			t.Fatalf("the stop asked by %s of the task worker while pause %d stands: %v", by, held.ID, err)
		}
		c := m.Claim()
		stored, found, err := st.ReadClaim(ctx, launch.Claim)
		if c.State != supervise.StateQueued || c.Locator != nil || !c.StopHolds() || err != nil || !found || !stored.StopHolds() {
			t.Fatalf("the stop asked by %s left the task worker %s with process %+v and its stop holding %t, stored with its stop holding %t (found %t, %v); want it queued over no process with the stop's mark in memory and in the store",
				by, c.State, c.Locator, c.StopHolds(), stored.StopHolds(), found, err)
		}
	}
	if _, _, err := pz.service.Resume(ctx, pauseOperator); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the stop row tried again after the resume answered %v, want it done without acting", err)
	}
	want := supervise.StateLaunching
	if stop {
		want = supervise.StateQueued
	}
	if c := m.Claim(); c.State != want {
		t.Fatalf("the premise: after the resume and the stop row's second try the task worker is %s, want %s", c.State, want)
	}
	select {
	case <-tasks.roster:
	default:
	}
	retried := make(chan int, 1)
	go func() { retried <- clock.fireKind(supervise.TimerPause) }()
	retries := testwait.Receive(t, "the claim's own retries of the end", retried)
	testwait.Returns(t, "the task worker's decisions in flight to end", m.Wait)
	if !stop {
		if c := m.Claim(); retries != 1 || c.State != supervise.StateQueued || c.Locator != nil {
			t.Fatalf("control: %d retries of the end fired and left the task worker %s with process %+v, want one that leaves it queued", retries, c.State, c.Locator)
		}
		testwait.ReceiveWithin(t, pauseWakeWait, "a new task roster read after the end the claim's own retry made", pauseWakeWaitWhy+
			"; without one no roster pass runs, and nothing starts the queued task worker", tasks.roster)
	}

	if lift {
		if c := m.Claim(); !c.StopHolds() {
			t.Fatalf("the premise: before the lift the task worker's stop holds %t, want the stop asked by %s still held", c.StopHolds(), by)
		}
		if err := m.LiftStop(ctx); err != nil {
			t.Fatalf("lift the stop asked by %s of the task worker: %v", by, err)
		}
		stored, found, err := st.ReadClaim(ctx, launch.Claim)
		if c := m.Claim(); c.StopHolds() || err != nil || !found || stored.StopHolds() {
			t.Fatalf("after the lift the task worker's stop holds %t, stored holding %t (found %t, %v); want it lifted in memory and in the store",
				c.StopHolds(), stored.StopHolds(), found, err)
		}
	}
	before := starts()
	for pass := range 2 {
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("roster pass %d after the resume: %v", pass+1, err)
		}
		testwait.Returns(t, "the task worker's decisions in flight to end", m.Wait)
	}
	got, c := starts()-before, m.Claim()
	if !stop || lift {
		if got != 1 || c.Locator == nil {
			t.Fatalf("after the retry's end (stop %t, lifted %t) two roster passes made %d runtime starts and left the task worker %s with process %+v; want exactly one start of a live process\nlog:\n%s",
				stop, lift, got, c.State, c.Locator, logs.String())
		}
		return
	}
	if got != 0 || c.State != supervise.StateQueued || c.Locator != nil || !c.StopHolds() {
		t.Fatalf("after the stop asked by %s, pause %d's resume and %d retries of the end, two roster passes made %d runtime starts and left the task worker %s with process %+v and its stop holding %t; want no start, the worker queued over no process with the stop's mark kept\nlog:\n%s",
			by, held.ID, retries, got, c.State, c.Locator, c.StopHolds(), logs.String())
	}
}

// TestAStartAPauseStopCutShortStartsAgainOnceWhenAProjectReleaseOrARemovalOfThePauseIsTriedBeforeTheResume: the
// daemon has no deletion of a project or of a pause. Its one project-wide removal is the project release (legion
// project release), and the database keeps a pause that holds a stop. A pause's stop cuts the wake pacing's start
// short and the end of that start fails once while the pause stands. A project release asked then is refused at its
// read of the pause and in its own transaction, and acts on no pod and no claim; a delete of the pause's row is
// refused by the stops' foreign key. After the resume the claim's own retry ends the start, and the worker launches
// exactly once more. The control reads that the release is no longer refused once the project resumed.
func TestAStartAPauseStopCutShortStartsAgainOnceWhenAProjectReleaseOrARemovalOfThePauseIsTriedBeforeTheResume(t *testing.T) {
	t.Parallel()
	n := newCutShortNegativeRig(t)
	r := n.cutShortRig
	n.cutThePacingStartShort(t, true)

	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: pauseIssue, Tree: pauseIssue, PodUID: "uid-208", ConfiguredImage: true}}}
	mark := &projectRelease{}
	releaser := testReleaser(r.ctx, mark, releasingStore{r.st}, r.sup, pods)
	for _, try := range []struct {
		name   string
		reads  projectReleaseStore
		dryRun bool
	}{
		{name: "the release's read of the pause", reads: releasingStore{r.st}},
		{name: "a dry run's read of the pause", reads: releasingStore{r.st}, dryRun: true},
		{name: "the release's own transaction", reads: pausePreCheckSkipped{releasingStore{r.st}}},
	} {
		releaser.store = try.reads
		_, started, err := releaser.Start(r.ctx, time.Second, try.dryRun)
		var refused *store.ProjectPausedError
		if !errors.As(err, &refused) || started || refused.Pause.ID != n.held.ID {
			t.Fatalf("a project release refused at %s, while pause %d stands, answered started %t, %v (%+v); want the pause's refusal naming pause %d",
				try.name, n.held.ID, started, err, refused, n.held.ID)
		}
	}
	pods.mu.Lock()
	touched := pods.storeLists + pods.lists + len(pods.deleted) + len(pods.removed) + len(pods.released)
	pods.mu.Unlock()
	release, recorded, err := r.st.ReadProjectRelease(r.ctx, "legion")
	c := r.machine.Claim()
	if mark.held() || touched != 0 || err != nil || recorded || c.State != supervise.StateLaunching || c.Locator != nil ||
		c.ProjectReleaseStopped || r.clock.liveOfKind(supervise.TimerPause) != 1 {
		t.Fatalf("the refused releases set the mark %t, made %d acts of the runtime's pods, left the record %+v (found %t, %v) and the implementer %s with process %+v, the release mark %t and %d retries of its end armed; want nothing changed",
			mark.held(), touched, release, recorded, err, c.State, c.Locator, c.ProjectReleaseStopped, r.clock.liveOfKind(supervise.TimerPause))
	}
	_, err = r.pool.Exec(r.ctx, `delete from project_pauses where id = $1`, n.held.ID)
	var refusedDelete *pgconn.PgError
	if !errors.As(err, &refusedDelete) || refusedDelete.Code != "23503" || refusedDelete.ConstraintName != "project_pause_stops_pause_id_project_fkey" {
		var table, constraint string
		if refusedDelete != nil {
			table, constraint = refusedDelete.TableName, refusedDelete.ConstraintName
		}
		t.Fatalf("a delete of pause %d's row while it holds the implementer's stop answered %v (table %q, constraint %q), want the refusal of the stops' foreign key project_pause_stops_pause_id_project_fkey (SQLSTATE 23503)",
			n.held.ID, err, table, constraint)
	}
	if open := r.count(`select count(*) from project_pauses where id = $1 and ended_at is null`, n.held.ID); open != 1 {
		t.Fatalf("pause %d stands in %d rows after the refused delete, want one", n.held.ID, open)
	}

	ended, retries := n.resumeAndRetry(t)
	if c := r.machine.Claim(); retries != 1 || c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("after pause %d's resume %d retries of the end fired and left the implementer %s with process %+v; want one that leaves it ended and queued\nlog:\n%s",
			ended.ID, retries, c.State, c.Locator, r.logs.String())
	}
	if got := len(loggedMessages(t, r.logs.String(), endCutShortAgainLine)); got != 1 {
		t.Fatalf("lines %q = %d, want one: the end came from the claim's own retry\nlog:\n%s", endCutShortAgainLine, got, r.logs.String())
	}
	if !r.relaunches(t) {
		view := r.machine.View()
		t.Fatalf("within %s (%s) of pause %d's resume the implementer launched %d time(s), want a second launch; it is %s with process %+v, wake %+v and start rows %+v\nlog:\n%s",
			pauseWakeWait, pauseWakeWaitWhy, ended.ID, r.launches(), view.State, view.Locator, view.WakeWaiting, r.starts(claim.RoleImplementer), r.logs.String())
	}
	r.requireOneRelaunch(t, n.held.ID)
	if got := len(loggedMessages(t, r.logs.String(), cutShortOwedLaunchLine)); got != 1 {
		t.Fatalf("lines %q = %d, want one\nlog:\n%s", cutShortOwedLaunchLine, got, r.logs.String())
	}
	if err := r.st.PauseRefusesProjectRelease(r.ctx, "LEGION"); err != nil {
		t.Fatalf("control: once pause %d was resumed the release's read of the pause answered %v, want no refusal", ended.ID, err)
	}
}
