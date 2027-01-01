package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// admittingPods is the fake pod runtime with agents whose launchers take admission orders: a pod runtime that
// puts an issue to sleep with its agents kept.
type admittingPods struct {
	*fake.Runtime
	launchers *quiettest.Launchers
}

func (a admittingPods) AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error) {
	return a.launchers.AgentAdmission(ctx, token, podUID, generation, op)
}

// quietPods is the daemon's quiet decision over the fake pod runtime, with the daemon's own-job read as its hold.
type quietPods struct {
	t         *testing.T
	sleeper   *fake.Runtime
	launchers *quiettest.Launchers
	timers    *quiettest.ManualTimers
	own       *ownJobPods
	d         *quiet.Decider
}

// startQuietPods starts the decision as the daemon does, from the config that quietConfig gives for rt; sleeper
// and launchers, when set, stand in for the runtime's.
func startQuietPods(t *testing.T, rt runtime.Runtime, own *ownJobPods, sleeper *fake.Runtime, launchers *quiettest.Launchers) *quietPods {
	t.Helper()
	cfg, ok := quietConfig(rt, own, quietLogger())
	if !ok {
		t.Fatalf("the daemon runs no quiet decision for %T", rt)
	}
	q := &quietPods{t: t, sleeper: sleeper, launchers: launchers, timers: &quiettest.ManualTimers{}, own: own}
	// The launchers are played, and so are their connections: no fence reads them.
	cfg.Sleeper, cfg.Admit, cfg.Timers, cfg.Fence = sleeper, launchers, q.timers, nil
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	q.d = startQuiet(life, cfg, own, &taskwayRuns{})
	waitReady(t, q.d)
	return q
}

// waitReady waits for the boot read of the decision, which startQuiet runs beside the daemon's start.
func waitReady(t *testing.T, d *quiet.Decider) {
	t.Helper()
	testwait.Receive(t, "the quiet decision's boot read", d.Ready())
}

func newQuietPods(t *testing.T) *quietPods {
	t.Helper()
	sleeper, launchers := fake.NewRuntime(), &quiettest.Launchers{}
	return startQuietPods(t, admittingPods{Runtime: sleeper, launchers: launchers}, &ownJobPods{}, sleeper, launchers)
}

func (q *quietPods) quietReport(issue string) {
	q.t.Helper()
	token, err := claim.AgentToken("legion", issue, "tester")
	if err != nil {
		q.t.Fatal(err)
	}
	q.sleeper.ScriptIssuePod(issue, "pod-"+issue)
	q.d.Told(quiet.Report{Agent: quiet.Agent{Token: token, PodUID: "pod-" + issue, Generation: 3}, Admits: true})
	q.d.Wait()
}

func (q *quietPods) pass(d time.Duration) {
	q.timers.Advance(d)
	q.d.Wait()
}

func (q *quietPods) wantAsleep(issue string, asleep bool, when string) {
	q.t.Helper()
	got, known := q.sleeper.IssueAsleep(issue)
	if !known {
		q.t.Fatalf("%s: the fake runtime has no pod of %s, so whether it sleeps is UNKNOWN", when, issue)
	}
	if got != asleep {
		q.t.Fatalf("%s: the pod of %s sleeps = %t, want %t (runtime calls %q)", when, issue, got, asleep, q.sleeper.Methods())
	}
}

// v-own-job-wait, the pod half: a pod whose agent has an open declared wait for its own job does not sleep
// through the quiet period or after it, as the daemon's one read of own-job waits says. A wait on CI (own_job
// false), one whose own_job is not known and one that ended let it sleep. Once the read finds the wait ended, the
// quiet period starts, and the pod sleeps at its end.
//
// Controls (run first): a read that ignores own_job holds the pod of the wait on CI and of the wait whose own_job
// is not known; a read that tells the decision of no change leaves the pod awake after the wait ended.
func TestAPodWhoseAgentWaitsForItsOwnJobDoesNotSleep(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for _, tc := range []struct {
		name   string
		wait   func(report.TaskWait) report.TaskWait // nil: the task reconcile has not read the issue
		sleeps bool
	}{
		{"an issue the task reconcile has not read", nil, false},
		{"a wait for the agent's own job", func(w report.TaskWait) report.TaskWait { return w }, false},
		{"a wait on CI (own_job false)", func(w report.TaskWait) report.TaskWait { w.OwnJob = &no; return w }, true},
		{"a wait whose own_job is not known", func(w report.TaskWait) report.TaskWait { w.OwnJob = nil; return w }, true},
		{"a wait that ended", func(w report.TaskWait) report.TaskWait { w.Current = false; return w }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := newQuietPods(t)
			launch := ownJobLaunch("LEGION-501")
			if tc.wait != nil {
				q.own.read(waitsOn(launch, tc.wait(openWaitOf(launch, &yes))), []store.SavedTaskLaunch{launch})
			}
			q.quietReport(launch.Issue)
			q.pass(quiet.Period)
			q.pass(quiet.Period)
			q.wantAsleep(launch.Issue, tc.sleeps, "through the quiet period and after it with "+tc.name)
			if tc.sleeps {
				return
			}
			if calls := q.sleeper.CallsOf("RecordIssueSleep"); len(calls) != 0 {
				t.Fatalf("the decision started %d transitions while the agent waits for its own job, want none", len(calls))
			}
			ended := openWaitOf(launch, &yes)
			ended.Current = false
			q.own.read(waitsOn(launch, ended), []store.SavedTaskLaunch{launch})
			q.pass(quiet.Period - time.Second)
			q.wantAsleep(launch.Issue, false, "a second before the quiet period after the wait ended")
			q.pass(time.Second)
			q.wantAsleep(launch.Issue, true, "the quiet period after the wait ended")
		})
	}
}

// v-own-job-wait, the actor half as the daemon wires it: the quiet decision of the actor runtime that the daemon
// builds is held by the runtime's SuspendHold, which reads the daemon's own-job read. No transition starts while
// an agent waits for its own job; once the read finds the wait ended, the actor sleeps after the quiet period.
// The actor runtime's own refusal of a suspend under the hold, on atefake, is in package actors.
func TestTheDaemonHoldsAnActorFromTheQuietSuspendByItsOwnJobRead(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13372, WorkerStopTimeout: 45 * time.Second,
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
	}
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{project: "legion", ownJobPods: &ownJobPods{}}
	rt, err := prepareActors(cfg, overrides{}, reads, quietLogger(), p).runtime(substrate.New(nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if built, ok := quietConfig(rt, p.ownJobPods, quietLogger()); !ok || built.Sleeper != runtime.IssueSleeper(rt) {
		t.Fatalf("the quiet decision of the actor runtime is %+v, %t; want the runtime as its sleeper", built, ok)
	}
	sleeper := fake.NewRuntime()
	q := startQuietPods(t, rt, p.ownJobPods, sleeper, &quiettest.Launchers{})
	yes := true
	launch := ownJobLaunch("LEGION-502")
	p.ownJobPods.read(waitsOn(launch, openWaitOf(launch, &yes)), []store.SavedTaskLaunch{launch})
	q.quietReport(launch.Issue)
	q.pass(2 * quiet.Period)
	q.wantAsleep(launch.Issue, false, "while the agent waits for its own job")
	if calls := sleeper.CallsOf("RecordIssueSleep"); len(calls) != 0 {
		t.Fatalf("the decision started %d transitions while the agent waits for its own job, want none", len(calls))
	}
	ended := openWaitOf(launch, &yes)
	ended.Current = false
	p.ownJobPods.read(waitsOn(launch, ended), []store.SavedTaskLaunch{launch})
	q.pass(quiet.Period)
	q.wantAsleep(launch.Issue, true, "the quiet period after the wait ended")
}

// The own-job read tells the quiet decision of each read that changes what it holds, once, and of no other read:
// the decision keeps no scan, so a change it is not told of is one it never sees.
//
// Control (run first): a read that tells of no change fails; so does one that tells of each read.
func TestTheOwnJobReadTellsEachChangeOfItsHoldOnce(t *testing.T) {
	t.Parallel()
	own := &ownJobPods{}
	var told []string
	own.onChange(func(issue string, held bool) { told = append(told, fmt.Sprintf("%s %t", issue, held)) })
	yes := true
	launch := ownJobLaunch("LEGION-405")
	open := waitsOn(launch, openWaitOf(launch, &yes))
	endedWait := openWaitOf(launch, &yes)
	endedWait.Current = false
	ended := waitsOn(launch, endedWait)
	launches := []store.SavedTaskLaunch{launch}
	for _, snapshot := range []dispatch.WorkflowSnapshot{open, open, ended, ended, open} {
		own.read(snapshot, launches)
	}
	other := ownJobLaunch("LEGION-406")
	own.read(waitsOn(other), []store.SavedTaskLaunch{other})
	want := []string{"LEGION-405 false", "LEGION-405 true", "LEGION-406 false"}
	if !slices.Equal(told, want) {
		t.Errorf("the read told %q, want %q: an unread issue is held, so its first read of an open wait changes nothing", told, want)
	}
}

// The quiet decision takes what each launcher reports of the run that the daemon ordered: an agent in a turn or a
// compaction, or with an end of a turn, a declared wait or a report still to send, or with work outside a turn (a job,
// a result the model has not read, owed work), or whose launcher runs work of its own, is busy; a child that is not an
// agent run takes no admission order; a report of another generation or pod than the ordered run holds the issue
// awake, since no transition could close it; the end of the run forgets the agent.
//
// Controls (run first): a mapping that ignores the compaction, any of the three sends, the work outside a turn or the
// launcher's own work arms the timer of a busy agent; one that drops a report of a run the daemon did not order leaves
// the timer of the ordered run armed; each fails its case.
func TestTheQuietDecisionTakesWhatEachLauncherReportsOfTheOrderedRun(t *testing.T) {
	t.Parallel()
	token, err := claim.AgentToken("legion", "LEGION-503", "tester")
	if err != nil {
		t.Fatal(err)
	}
	between := func() shimwire.LauncherChild {
		return shimwire.LauncherChild{Generation: 3, PID: 40, Agent: &shimwire.LauncherAgent{Session: "ses_tester", Conversation: "conv"}}
	}
	for _, tc := range []struct {
		name  string
		pod   string
		child func() shimwire.LauncherChild
		armed bool
	}{
		{"an agent between turns", "pod-1", between, true},
		{"an agent in a turn", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.Turn = "turn-1"; return c }, false},
		{"an agent that compacts", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.Compacting = true; return c }, false},
		{"an agent with an end of a turn still to send", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.EndsUnsent = true; return c }, false},
		{"an agent with a declared wait still to send", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.WaitsUnsent = true; return c }, false},
		{"an agent with a report still to send", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.ReportsUnsent = true; return c }, false},
		{"an agent with a job that runs", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.JobsRunning = true; return c }, false},
		{"an agent with a result that the model has not read", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.ResultWaiting = true; return c }, false},
		{"an agent with owed work", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent.WorkOwed = true; return c }, false},
		{"an agent whose launcher runs work of its own", "pod-1", func() shimwire.LauncherChild {
			c := between()
			c.LauncherWork = "role tester runs 1 command(s) of the launcher"
			return c
		}, false},
		{"a child that is not an agent run", "pod-1", func() shimwire.LauncherChild { c := between(); c.Agent = nil; return c }, false},
		{"a generation that the daemon did not order", "pod-1", func() shimwire.LauncherChild { c := between(); c.Generation = 2; return c }, false},
		{"another pod", "pod-2", between, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &taskwayRuns{runs: taskway.NewRegistry()}
			runs.runs.Ordered(token, taskway.Run{Generation: 3, PodUID: "pod-1"})
			d := quiet.New(quiet.Config{Sleeper: fake.NewRuntime(), Admit: &quiettest.Launchers{}, Timers: &quiettest.ManualTimers{}, Log: quietLogger()})
			t.Cleanup(d.Close)
			if err := d.Boot(context.Background()); err != nil {
				t.Fatal(err)
			}
			runs.setQuiet(d)
			runs.quietTold(token, tc.pod, 1, tc.child())
			if got := d.Armed("LEGION-503"); got != tc.armed {
				t.Errorf("after the report of %s the quiet timer runs = %t, want %t", tc.name, got, tc.armed)
			}
			if !tc.armed {
				return
			}
			other := between()
			other.Generation = 2
			runs.quietTold(token, "pod-1", 2, other)
			if d.Armed("LEGION-503") {
				t.Error("the quiet timer runs after the launcher reported a run the daemon did not order, want it stopped")
			}
			runs.quietTold(token, "pod-1", 2, between())
			if !d.Armed("LEGION-503") {
				t.Fatal("the quiet timer does not run after the ordered run reported again")
			}
			runs.quietTold(token, "pod-1", 2, shimwire.LauncherChild{})
			if d.Armed("LEGION-503") {
				t.Error("the quiet timer runs after the agent's run ended, want it stopped")
			}
		})
	}
}

// A wake of an issue whose transition runs stays unacknowledged: the listener wake answers intake.RetryLater, a
// wait, so it comes again, and the issue that went to sleep all the same is woken. A wake of an awake issue, or
// one when no decision runs, is acknowledged.
//
// Control (run first): a wake that is acknowledged during the transition leaves the agent asleep, and the case
// fails.
func TestAWakeDuringATransitionComesAgainAndWakesTheIssue(t *testing.T) {
	t.Parallel()
	if err := (&workflowRuntime{}).issueWake(context.Background(), "LEGION-504"); err != nil {
		t.Fatalf("a wake with no quiet decision = %v, want it acknowledged", err)
	}
	sleeper, launchers := fake.NewRuntime(), &quiettest.Launchers{}
	runs := &taskwayRuns{}
	// The issue is read with no own-job wait, so that nothing beside the agent's report holds it.
	own := &ownJobPods{}
	launch := ownJobLaunch("LEGION-504")
	own.read(waitsOn(launch), []store.SavedTaskLaunch{launch})
	cfg, ok := quietConfig(admittingPods{Runtime: sleeper, launchers: launchers}, own, quietLogger())
	if !ok {
		t.Fatal("the daemon runs no quiet decision for a pod runtime that puts an issue to sleep")
	}
	timers := &quiettest.ManualTimers{}
	cfg.Timers = timers
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	d := startQuiet(life, cfg, own, runs)
	waitReady(t, d)
	sleeper.ScriptIssuePod("LEGION-504", "pod-1")
	w := &workflowRuntime{agentRuns: runs}
	var woke error
	sleeper.HoldSuspend(func(issue string) { woke = w.issueWake(context.Background(), issue) })
	token, err := claim.AgentToken("legion", "LEGION-504", "tester")
	if err != nil {
		t.Fatal(err)
	}
	d.Told(quiet.Report{Agent: quiet.Agent{Token: token, PodUID: "pod-1", Generation: 3}, Admits: true})
	timers.Advance(quiet.Period)
	d.Wait()
	var later *intake.RetryLater
	if !errors.As(woke, &later) || !later.Waiting || !later.Keep || later.After != quietWakeRetry || !errors.Is(woke, quiet.ErrInTransition) {
		t.Fatalf("the wake during the transition = %v, want a RetryLater wait of %s that no count of deliveries gives up", woke, quietWakeRetry)
	}
	if asleep, known := sleeper.IssueAsleep("LEGION-504"); asleep || !known {
		t.Fatalf("the issue sleeps = %t (pod known %t) after a wake came while it went to sleep (runtime calls %q)", asleep, known, sleeper.Methods())
	}
	if calls := sleeper.CallsOf("SuspendPod"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want the pod suspended once: the wake came during its suspend", sleeper.Methods())
	}
	sleeper.HoldSuspend(nil)
	if err := w.issueWake(context.Background(), "LEGION-504"); err != nil {
		t.Fatalf("the wake that comes again = %v, want it acknowledged", err)
	}
}

// The fence of an actor's transition reads its launchers' connections: it names a launcher in the agents' pod that
// runs an agent the transition did not close, and an agent whose launcher runs another generation, runs on another
// connection, or is not connected. A launcher that runs no agent, and the agents as they reported, pass it.
//
// Controls (run first): a fence that ignores the launchers outside the transition, or one that reads only whether
// each agent's launcher is connected, passes a change, and its case fails.
func TestTheFenceNamesEachChangeOfTheAgentsThatTheLaunchersShow(t *testing.T) {
	t.Parallel()
	tester, err := claim.AgentToken("legion", "LEGION-505", "tester")
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.AgentToken("legion", "LEGION-505", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	agents := []quiet.Agent{{Token: tester, PodUID: "uid-505", Generation: 3, Connection: 7}}
	for _, tc := range []struct {
		name   string
		runs   map[claim.Token]launcherconn.PodRun
		fenced bool
	}{
		{"the agents as they reported", map[claim.Token]launcherconn.PodRun{tester: {Generation: 3, Connection: 7}}, false},
		{"a launcher beside them that runs no agent", map[claim.Token]launcherconn.PodRun{
			tester: {Generation: 3, Connection: 7}, reviewer: {Connection: 8}}, false},
		{"a launcher beside them that runs an agent", map[claim.Token]launcherconn.PodRun{
			tester: {Generation: 3, Connection: 7}, reviewer: {Generation: 1, Connection: 8}}, true},
		{"another generation", map[claim.Token]launcherconn.PodRun{tester: {Generation: 4, Connection: 7}}, true},
		{"another connection", map[claim.Token]launcherconn.PodRun{tester: {Generation: 3, Connection: 9}}, true},
		{"no launcher", map[claim.Token]launcherconn.PodRun{}, true},
	} {
		fence := launcherFence(func(pod string) map[claim.Token]launcherconn.PodRun {
			if pod != "uid-505" {
				return nil
			}
			return tc.runs
		})
		if got := fence("LEGION-505", agents); (got != "") != tc.fenced {
			t.Errorf("the fence with %s = %q, want fenced %t", tc.name, got, tc.fenced)
		}
	}
}

// The boot read of the issues recorded asleep is tried again after it fails, until it is read: until then each wake
// stays unacknowledged, and after it the wake of the issue recorded asleep resumes it.
//
// Control (run first): a start that reads once leaves the decision unread, and the case fails.
//
//nolint:paralleltest // it shortens quietBootRetry, which each start of a decision reads.
func TestTheQuietBootReadIsTriedAgainUntilItIsRead(t *testing.T) {
	defer func(was time.Duration) { quietBootRetry = was }(quietBootRetry)
	quietBootRetry = 20 * time.Millisecond
	sleeper, launchers := fake.NewRuntime(), &quiettest.Launchers{}
	sleeper.ScriptIssuePod("LEGION-506", "pod-506")
	sleeper.ScriptIssueSleep(runtime.IssueSleep{Issue: "LEGION-506", Asleep: true})
	sleeper.FailIssueSleeps(errors.New("the store does not answer"))
	failed := make(chan struct{})
	logged := atLine{Handler: slog.NewTextHandler(io.Discard, nil), run: sync.OnceFunc(func() { close(failed) }),
		message: "quiet: the boot read of the issues recorded asleep failed; it is tried again, and no wake is acknowledged until it is read"}
	cfg, ok := quietConfig(admittingPods{Runtime: sleeper, launchers: launchers}, &ownJobPods{}, slog.New(logged))
	if !ok {
		t.Fatal("the daemon runs no quiet decision for a pod runtime that puts an issue to sleep")
	}
	cfg.Timers = &quiettest.ManualTimers{}
	life, end := context.WithCancel(context.Background())
	defer end()
	runs := &taskwayRuns{}
	d := startQuiet(life, cfg, &ownJobPods{}, runs)
	w := &workflowRuntime{agentRuns: runs}
	if err := w.issueWake(context.Background(), "LEGION-506"); !errors.Is(err, quiet.ErrNotRead) {
		t.Fatalf("a wake before the boot read = %v, want it kept for later with ErrNotRead", err)
	}
	// Only a read that has failed can show a new try: a first read after the failure is cleared would succeed.
	testwait.ReceiveWithin(t, 10*time.Second, "the first boot read", "it must fail while the store does not answer", failed)
	sleeper.FailIssueSleeps(nil)
	testwait.ReceiveWithin(t, 10*time.Second, "the quiet decision's boot read", "a read that failed must be tried again", d.Ready())
	if err := w.issueWake(context.Background(), "LEGION-506"); err != nil {
		t.Fatalf("the wake after the boot read = %v, want it acknowledged", err)
	}
	if calls := sleeper.CallsOf("WakeIssue"); len(calls) != 1 {
		t.Errorf("the runtime was called %q, want one resume of the issue recorded asleep", sleeper.Methods())
	}
}

// heldBootRead holds the boot read of the issues recorded asleep until release, and says when it began. The read that it
// then makes does not end with the daemon's life.
type heldBootRead struct {
	runtime.IssueSleeper
	began   func()
	release chan struct{}
}

func (h heldBootRead) IssueSleeps(ctx context.Context) ([]runtime.IssueSleep, error) {
	h.began()
	<-h.release
	return h.IssueSleeper.IssueSleeps(context.WithoutCancel(ctx))
}

// A boot read that comes back after the decision has closed, as the daemon ends, ends the boot loop: nothing failed, so
// nothing says that the read failed and is tried again.
//
// Control (run first): a loop that takes the close for a failed read logs that the read failed, and the case fails.
func TestABootReadThatComesBackAfterTheCloseEndsTheLoopQuietly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		failed := make(chan struct{})
		logged := atLine{Handler: slog.NewTextHandler(io.Discard, nil), run: sync.OnceFunc(func() { close(failed) }),
			message: "quiet: the boot read of the issues recorded asleep failed; it is tried again, and no wake is acknowledged until it is read"}
		cfg, ok := quietConfig(admittingPods{Runtime: fake.NewRuntime(), launchers: &quiettest.Launchers{}}, &ownJobPods{}, slog.New(logged))
		if !ok {
			t.Fatal("the daemon runs no quiet decision for a pod runtime that puts an issue to sleep")
		}
		reading, release := make(chan struct{}), make(chan struct{})
		cfg.Sleeper = heldBootRead{IssueSleeper: cfg.Sleeper, began: sync.OnceFunc(func() { close(reading) }), release: release}
		cfg.Timers = &quiettest.ManualTimers{}
		life, end := context.WithCancel(context.Background())
		d := startQuiet(life, cfg, &ownJobPods{}, &taskwayRuns{})
		<-reading
		end()
		d.Close()
		close(release)
		synctest.Wait()
		select {
		case <-failed:
			t.Error("the boot read that came back after the close was logged as failed, to be tried again")
		default:
		}
	})
}
