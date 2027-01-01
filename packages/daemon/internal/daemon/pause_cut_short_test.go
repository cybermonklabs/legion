package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	cutShortEndFailedLine  = "supervise: the end of the start it cut short failed"
	endCutShortAgainLine   = "supervise: ending again the start an end cut short"
	cutShortOwedLaunchLine = "supervise: the pause ended while its end cut the claim's start short, so the pause owes that start its launch"
)

type cutOnceStart struct {
	calls   atomic.Int32
	entered chan struct{}
	cut     chan struct{}
	release chan struct{}
}

func holdTheFirstStart(rt *fake.Runtime) *cutOnceStart {
	s := &cutOnceStart{entered: make(chan struct{}, 1), cut: make(chan struct{}, 1), release: make(chan struct{})}
	start := func(ctx context.Context) error {
		if s.calls.Add(1) > 1 {
			return nil
		}
		s.entered <- struct{}{}
		<-ctx.Done()
		s.cut <- struct{}{}
		<-s.release
		return ctx.Err()
	}
	rt.OnSpawn, rt.OnResume = start, start
	return s
}

type cutShortRig struct {
	*pauseRig
	sup      *supervisor
	rt       *fake.Runtime
	clock    *heldClock
	handlers []intake.Handler
	tasks    *taskIssueQueue
	worker   supervise.Claim
	machine  *supervise.Machine
	start    *cutOnceStart
}

func newCutShortRig(t *testing.T, task bool, tune func(*cutShortRig)) *cutShortRig {
	t.Helper()
	r := &cutShortRig{pauseRig: newPauseRig(t), clock: &heldClock{at: time.Now().UTC()},
		tasks: &taskIssueQueue{roster: make(chan struct{}, 1)}}
	var err error
	r.pauses.service, err = pause.New(pause.Options{Store: r.st, Records: record.NewStore(),
		Project: r.pauses.project, Effects: r.pauses, Log: r.pauses.log})
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	r.handlers = admit.Handlers(records, "LEGION", engine, admit.New(records, engine, 2, "LEGION", quietLogger()))
	r.pauses.workflow.handlers, r.pauses.workflow.taskIssues = r.handlers, r.tasks
	r.sup, r.rt = r.supervisor()
	onTheClaimsStore(r.sup, r.st, false)
	r.pauses.supervisor = r.sup
	r.sup.deps.PauseStands, r.sup.deps.PauseLaunchOwed = r.pauses.pauseStands, r.pauses.launchOwed
	r.sup.deps.Clock, r.sup.deps.Log = r.clock, r.pauses.log
	if !task {
		r.sup.deps.WakePace = parkedFor(r.clock, time.Hour)
	}
	r.rt.Now, r.rt.InPod = r.clock.Now, true
	openTree(t, r.pool, "legion", pauseIssue)
	queued := r.claim(claim.RoleImplementer, supervise.StateQueued)
	if task {
		r.sup.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == queued.Token, nil }
	}
	if tune != nil {
		tune(r)
	}
	if r.worker, err = r.st.AdmitClaim(r.ctx, queued); err != nil {
		t.Fatalf("admit the implementer's claim: %v", err)
	}
	if r.machine, _, err = createPinnedForTest(t, r.sup, r.ctx, r.worker); err != nil {
		t.Fatalf("create the implementer's machine: %v", err)
	}
	r.start = holdTheFirstStart(r.rt)
	return r
}

func (r *cutShortRig) launches() int {
	n := 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range r.rt.CallsOf(method) {
			if call.Spec.Claim == r.worker.Token {
				n++
			}
		}
	}
	return n
}

func (r *cutShortRig) stepStarts(t *testing.T, runner *outbox) {
	for _, row := range r.starts(claim.RoleImplementer) {
		if err := runner.runRow(r.ctx, record.OutboxRow{ID: row.id, Issue: pauseIssue, Kind: record.OutboxKindSupervise}); err != nil {
			t.Logf("run the implementer's start row %d: %v", row.id, err)
		}
	}
	if wake := r.machine.View().WakeWaiting; wake != nil && supervise.StartsProcess(wake.Kind) {
		if ahead := wake.At.Sub(r.clock.Now()); ahead > 0 {
			r.clock.advance(ahead)
		}
		r.clock.fireAt(wake.At)
	}
}

func (r *cutShortRig) startRunner() *outbox {
	return &outbox{pool: r.pool, records: record.NewStore(), trees: r.st, supervisor: r.sup, project: "legion",
		dispatchProject: "LEGION", now: time.Now, clock: supervise.RealClock{}, log: r.pauses.log}
}

func (r *cutShortRig) relaunches(t *testing.T) bool {
	runner := r.startRunner()
	return testwait.Holds(pauseWakeWait, testwait.Poll, func() bool {
		r.stepStarts(t, runner)
		return r.launches() >= 2
	})
}

func (r *cutShortRig) requireOneRelaunch(t *testing.T, pause int64) {
	t.Helper()
	runner := r.startRunner()
	for range 3 {
		r.stepStarts(t, runner)
		testwait.Returns(t, "the implementer's decisions in flight to end", r.machine.Wait)
	}
	if n, left := r.launches(), r.starts(claim.RoleImplementer); n != 2 || len(left) != 0 {
		t.Fatalf("after its relaunch settled the implementer launched %d time(s) with start rows %+v left, want exactly two launches and none left", n, left)
	}
	if stops := r.stops(pause, claim.RoleImplementer); owedStops(stops) != 1 {
		t.Fatalf("the implementer's stops of pause %d are %+v, want exactly one recording the launch owed", pause, stops)
	}
}

func owedStops(stops []pauseStopRecord) int {
	n := 0
	for _, s := range stops {
		if s.owed {
			n++
		}
	}
	return n
}

// TestAStartThePacingMadeLaunchesAgainAfterAPauseStopCutsItShortAndTheResumeLandsMeanwhile: the wake pacing's turn
// starts a worker that has recorded no process yet. No outbox row stands behind that start, so nothing retries it
// the way the outbox retries a start row. The pause's stop cuts the start short, and the project is resumed before
// the stop's end is decided. The end leaves the worker queued; the worker must then launch exactly once more.
func TestAStartThePacingMadeLaunchesAgainAfterAPauseStopCutsItShortAndTheResumeLandsMeanwhile(t *testing.T) {
	t.Parallel()
	r := newCutShortRig(t, false, nil)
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
	if ev, ok := r.machine.Deciding().(supervise.Timer); !ok || ev.Kind != supervise.TimerWake {
		t.Fatalf("the start in flight came from %T (%v), want the wake pacing's turn", r.machine.Deciding(), r.machine.Deciding())
	}
	if rows := r.starts(claim.RoleImplementer); len(rows) != 0 {
		t.Fatalf("the premise: the outbox holds start rows %+v for the implementer, want none behind the pacing's start", rows)
	}

	held := r.pauseLegion()
	passes, logs := &factCollector{}, &testlog.Buffer{}
	stopRunner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: r.sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now,
		handlers:      append([]intake.Handler{passes}, r.handlers...),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	stopped := make(chan error, 1)
	go func() {
		stopped <- stopRunner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
			Role: claim.RoleImplementer, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now()))
	}()
	testwait.Receive(t, "the stop cutting the pacing's start short", r.start.cut)
	ended := r.resume()
	close(r.start.release)
	if n := testwait.Receive(t, "the pacing's turn to end", fired); n != 1 {
		t.Fatalf("timers fired at the implementer's pacing turn = %d, want one", n)
	}
	stopErr := testwait.Receive(t, "the stop row's answer", stopped)
	if c := r.machine.Claim(); stopErr != nil || c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the stop that cut the pacing's start short, with the resume landed meanwhile, answered %v and left the implementer %s with process %+v; want it ended and queued",
			stopErr, c.State, c.Locator)
	}

	if !r.relaunches(t) {
		var resumedFor []int64
		for _, fact := range passes.facts {
			if resume, ok := fact.(intake.ProjectResumed); ok {
				resumedFor = append(resumedFor, resume.Pause)
			}
		}
		view := r.machine.View()
		t.Fatalf("within %s (%s) of the stop's answer the implementer launched %d time(s), want a second launch after the start pause %d cut short; it is %s with process %+v, wake %+v and start rows %+v; the late resume's pass ran for pauses %v\nstop row log:\n%s\nlog:\n%s",
			pauseWakeWait, pauseWakeWaitWhy, r.launches(), ended.ID, view.State, view.Locator, view.WakeWaiting, r.starts(claim.RoleImplementer),
			resumedFor, logs.String(), r.logs.String())
	}
	r.requireOneRelaunch(t, held.ID)
}

// TestAStartAPauseStopCutShortStartsAgainWhenItsEndFailsOnceAndTheClaimsOwnRetryEndsItAfterTheResume: a pause's stop
// cuts a worker's start short, and the end of that start fails once while the pause stands, so the claim arms its own
// retry of the end (supervise's cutShortEndFailed). The project is resumed before that retry. The stop row, tried
// again, finds its pause ended and does nothing, so the outbox's late resume (resumeAfterALateEnd) never runs. The claim's
// retry then ends the start after the resume. That end must itself leave the worker one start: the launch the pause
// owes, recorded once, which starts a worker whose process the daemon starts exactly once more, and for a Dispatch task
// worker, whose process the roster alone starts, a new read of the task roster, asked only once the retry's decision
// has published the claim queued. The control's retry ends the start while the pause still stands, so the resume
// itself starts the worker once.
func TestAStartAPauseStopCutShortStartsAgainWhenItsEndFailsOnceAndTheClaimsOwnRetryEndsItAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		task              bool
		retryBeforeResume bool
	}{
		{name: "a worker the wake pacing starts"},
		{name: "a Dispatch task worker the task roster starts", task: true},
		{name: "control: a worker whose own retry ends the start while the pause still stands", retryBeforeResume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			startCutShortWhoseEndFailsOnceStartsAgain(t, tc.task, tc.retryBeforeResume)
		})
	}
}

func startCutShortWhoseEndFailsOnceStartsAgain(t *testing.T, task, retryBeforeResume bool) {
	planted := errors.New("planted: the store did not answer whether the pause stands")
	var failStands, holding atomic.Bool
	recorded, release := make(chan struct{}, 1), make(chan struct{})
	r := newCutShortRig(t, task, func(r *cutShortRig) {
		r.sup.deps.PauseStands = func(ctx context.Context, pauseID int64) error {
			if failStands.CompareAndSwap(true, false) {
				return planted
			}
			return r.pauses.pauseStands(ctx, pauseID)
		}
		r.sup.deps.PauseLaunchOwed = func(ctx context.Context, c supervise.Claim, pauseID int64, write func(context.Context) error) error {
			err := r.pauses.launchOwed(ctx, c, pauseID, write)
			if holding.CompareAndSwap(true, false) {
				recorded <- struct{}{}
				<-release
			}
			return err
		}
	})

	started := make(chan error, 1)
	if task {
		go func() { started <- r.machine.StartTaskProcess(r.ctx, "", nil) }()
		var early error
		answered := false
		reached := testwait.Holds(pauseWakeWait, testwait.Poll, func() bool {
			select {
			case <-r.start.entered:
				return true
			case early = <-started:
				answered = true
				return true
			default:
				return false
			}
		})
		if !reached || answered {
			t.Fatalf("the premise: within %s the task roster's start of the implementer reached the runtime %t, and it answered %v before reaching it (answered %t); want the start in flight in the runtime\nlog:\n%s",
				pauseWakeWait, reached && !answered, early, answered, r.logs.String())
		}
	} else {
		if err := r.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.worker.Token}); err != nil && !wait.OnlyRoutine(err) {
			t.Fatalf("ask the implementer's launch: %v", err)
		}
		parked := r.machine.View()
		if parked.State != supervise.StateLaunching || parked.WakeWaiting == nil || parked.WakeWaiting.Kind != supervise.WakeLaunch {
			t.Fatalf("the premise: the implementer is %s with wake %+v, want it launching while the pacing holds its start",
				parked.State, parked.WakeWaiting)
		}
		turn := parked.WakeWaiting.At
		r.clock.advance(turn.Sub(r.clock.Now()))
		go func() {
			if n := r.clock.fireAt(turn); n != 1 {
				started <- fmt.Errorf("timers fired at the pacing's turn = %d, want one", n)
				return
			}
			started <- nil
		}()
		testwait.Receive(t, "the pacing's start reaching the runtime", r.start.entered)
	}

	held := r.pauseLegion()
	stopRunner := (&workflowRuntime{pool: r.pool, records: record.NewStore(), projectID: "legion", dispatchProject: "LEGION",
		log: r.pauses.log, handlers: r.handlers, taskIssues: r.tasks}).newOutbox(nil, r.sup, r.st, nil, false)
	stopRow := mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleImplementer, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())
	failStands.Store(true)
	stopped := make(chan error, 1)
	go func() { stopped <- stopRunner.execute(r.ctx, stopRow) }()
	testwait.Receive(t, "the stop cutting the start short", r.start.cut)
	close(r.start.release)
	startErr := testwait.Receive(t, "the cut-short start's answer", started)
	stopErr := testwait.Receive(t, "the stop row's first answer", stopped)
	if !task && startErr != nil {
		t.Fatalf("the premise: %v", startErr)
	}
	if c := r.machine.Claim(); !errors.Is(stopErr, planted) || failStands.Load() || c.State != supervise.StateLaunching ||
		c.Locator != nil || r.clock.liveOfKind(supervise.TimerPause) != 1 {
		t.Fatalf("the premise: the stop's end of the start it cut short (start answered %v) answered %v, the planted failure taken %t, and left the implementer %s with process %+v and %d retries of its end armed; want the end failed on the planted error with the claim still launching over no process and its own retry armed\nlog:\n%s",
			startErr, stopErr, !failStands.Load(), c.State, c.Locator, r.clock.liveOfKind(supervise.TimerPause), r.logs.String())
	}
	if wake := r.machine.View().WakeWaiting; wake != nil {
		t.Fatalf("the premise: after the failed end the implementer waits on wake %+v, want none: the timer armed is the claim's own retry of the end, not a gate that holds a launch", wake)
	}
	if got := len(loggedMessages(t, r.logs.String(), cutShortEndFailedLine)); got != 1 {
		t.Fatalf("the premise: lines %q = %d, want one\nlog:\n%s", cutShortEndFailedLine, got, r.logs.String())
	}

	retry := func(hold bool) {
		t.Helper()
		holding.Store(hold)
		retried := make(chan int, 1)
		go func() { retried <- r.clock.fireKind(supervise.TimerPause) }()
		var fired int
		select {
		case <-recorded:
			if testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return len(r.tasks.roster) > 0 }) {
				close(release)
				t.Fatalf("the task roster was asked for a new read while the retry's decision, which recorded the launch the pause owes, still ran and had not published the claim queued")
			}
			close(release)
			fired = testwait.Receive(t, "the claim's own retry of the end", retried)
		case fired = <-retried:
			holding.Store(false)
		case <-time.After(pauseWakeWait):
			t.Fatalf("within %s (%s) the claim's own retry of the end neither answered nor recorded a launch", pauseWakeWait, pauseWakeWaitWhy)
		}
		if fired != 1 {
			t.Fatalf("retries of the end fired = %d, want one", fired)
		}
		if c := r.machine.Claim(); c.State != supervise.StateQueued || c.Locator != nil {
			t.Fatalf("the claim's own retry left the implementer %s with process %+v; want it ended and queued\nlog:\n%s",
				c.State, c.Locator, r.logs.String())
		}
		if got := len(loggedMessages(t, r.logs.String(), endCutShortAgainLine)); got != 1 {
			t.Fatalf("lines %q = %d, want one: the end came from the claim's own retry\nlog:\n%s", endCutShortAgainLine, got, r.logs.String())
		}
	}

	var ended store.Pause
	if retryBeforeResume {
		retry(false)
		if rows := r.starts(claim.RoleImplementer); len(rows) != 0 {
			t.Fatalf("while pause %d still stands the outbox holds start rows %+v for the implementer, want none", held.ID, rows)
		}
		ended = r.resume()
	} else {
		ended = r.resume()
		if err := stopRunner.execute(r.ctx, stopRow); err != nil {
			t.Fatalf("the stop row tried again after the resume answered %v, want it done without acting", err)
		}
		if c := r.machine.Claim(); c.State != supervise.StateLaunching {
			t.Fatalf("the premise: after the resume and the stop row's second try the implementer is %s, want it still launching for its own retry to end", c.State)
		}
		select {
		case <-r.tasks.roster:
		default:
		}
		retry(task)
	}
	stops, rows := r.stops(held.ID, claim.RoleImplementer), r.starts(claim.RoleImplementer)
	owedLines := len(loggedMessages(t, r.logs.String(), cutShortOwedLaunchLine))
	wantLines := 1
	if retryBeforeResume {
		wantLines = 0
	}

	if task {
		asked := testwait.Holds(pauseWakeWait, testwait.Poll, func() bool {
			select {
			case <-r.tasks.roster:
				return true
			default:
				return false
			}
		})
		if !asked {
			t.Fatalf("within %s (%s) of the end its own retry made after pause %d's resume, nothing asked the task roster for a new read, so nothing starts the queued Dispatch task worker: the resume's own read found it still launching\nlog:\n%s",
				pauseWakeWait, pauseWakeWaitWhy, ended.ID, r.logs.String())
		}
		if c := r.machine.Published(); c.State != supervise.StateQueued {
			t.Fatalf("when the task roster was asked for a new read the implementer's published claim is %s, want queued", c.State)
		}
	} else {
		if !r.relaunches(t) {
			view := r.machine.View()
			t.Fatalf("within %s (%s) of the end its own retry made around pause %d's resume, the implementer launched %d time(s), want a second launch; it is %s with process %+v, wake %+v and start rows %+v\nlog:\n%s",
				pauseWakeWait, pauseWakeWaitWhy, ended.ID, r.launches(), view.State, view.Locator, view.WakeWaiting, r.starts(claim.RoleImplementer), r.logs.String())
		}
		r.requireOneRelaunch(t, held.ID)
	}
	if owedStops(stops) != 1 || len(rows) != 1 {
		t.Fatalf("the implementer's stops of pause %d are %+v and its start rows %+v once the end landed; want exactly one stop recording the launch owed and one start row",
			held.ID, stops, rows)
	}
	if owedLines != wantLines {
		t.Fatalf("lines %q = %d, want %d\nlog:\n%s", cutShortOwedLaunchLine, owedLines, wantLines, r.logs.String())
	}
}
