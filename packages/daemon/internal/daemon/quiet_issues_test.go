package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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
	cfg.Sleeper, cfg.Admit, cfg.Timers = sleeper, launchers, q.timers
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	q.d = startQuiet(life, cfg, own, &taskwayRuns{})
	return q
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
	q.d.Told(quiet.Report{Agent: quiet.Agent{Token: token, PodUID: "pod-" + issue, Generation: 3}, Admits: true})
	q.d.Wait()
}

func (q *quietPods) pass(d time.Duration) {
	q.timers.Advance(d)
	q.d.Wait()
}

func (q *quietPods) wantAsleep(issue string, asleep bool, when string) {
	q.t.Helper()
	if got := q.sleeper.IssueAsleep(issue); got != asleep {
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
// compaction, or with an end of a turn still to send, is busy; a child that is not an agent run takes no admission
// order; a report of another generation or pod is not the run's; the end of the run forgets the agent.
//
// Controls (run first): a mapping that ignores the compaction, or the end of a turn still to send, arms the timer
// of a busy agent, and the case fails.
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
			runs.setQuiet(d)
			runs.quietTold(token, tc.pod, tc.child())
			if got := d.Armed("LEGION-503"); got != tc.armed {
				t.Errorf("after the report of %s the quiet timer runs = %t, want %t", tc.name, got, tc.armed)
			}
			if !tc.armed {
				return
			}
			runs.quietTold(token, "pod-1", shimwire.LauncherChild{})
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
	w := &workflowRuntime{agentRuns: runs}
	var woke error
	sleeper.HoldSleepIssue(func(issue string) { woke = w.issueWake(context.Background(), issue) })
	token, err := claim.AgentToken("legion", "LEGION-504", "tester")
	if err != nil {
		t.Fatal(err)
	}
	d.Told(quiet.Report{Agent: quiet.Agent{Token: token, PodUID: "pod-1", Generation: 3}, Admits: true})
	timers.Advance(quiet.Period)
	d.Wait()
	var later *intake.RetryLater
	if !errors.As(woke, &later) || !later.Waiting || later.After != quietWakeRetry || !errors.Is(woke, quiet.ErrInTransition) {
		t.Fatalf("the wake during the transition = %v, want a RetryLater wait of %s", woke, quietWakeRetry)
	}
	if sleeper.IssueAsleep("LEGION-504") {
		t.Fatalf("the issue sleeps after a wake came while it went to sleep (runtime calls %q)", sleeper.Methods())
	}
	sleeper.HoldSleepIssue(nil)
	if err := w.issueWake(context.Background(), "LEGION-504"); err != nil {
		t.Fatalf("the wake that comes again = %v, want it acknowledged", err)
	}
}
