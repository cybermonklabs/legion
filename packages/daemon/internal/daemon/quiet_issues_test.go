package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// admittingPods is the fake pod runtime whose agents' launchers take the orders of a suspend, played by launchers:
// a pod runtime that puts an issue to sleep with its agents kept. The runtime sends the orders (fake.SetAdmitter), and
// the decision reads which launchers take them (runtime.ReleaseTaker).
type admittingPods struct {
	*fake.Runtime
	launchers *quiettest.Launchers
}

func (a admittingPods) TakesRelease(token claim.Token, podUID string) bool {
	return a.launchers.TakesRelease(token, podUID)
}

func newAdmittingPods() admittingPods {
	sleeper, launchers := fake.NewRuntime(), &quiettest.Launchers{}
	sleeper.SetAdmitter(launchers)
	return admittingPods{Runtime: sleeper, launchers: launchers}
}

// fakeOwe is the daemon's write of a wake into the record (quietOwe) over the fake runtime's record.
func fakeOwe(sleeper *fake.Runtime) quietOwe {
	return func(_ context.Context, _ pgx.Tx, key string) (bool, error) { return sleeper.OweResume(key), nil }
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
	// The launchers are played: the fake runtime sends them the orders, and the decision reads which take them.
	sleeper.SetAdmitter(launchers)
	cfg.Sleeper, cfg.Release, cfg.Timers = sleeper, launchers, q.timers
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	q.d = startQuiet(life, cfg, own, &taskwayRuns{}, fakeOwe(sleeper))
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
	pods := newAdmittingPods()
	return startQuietPods(t, pods, &ownJobPods{}, pods.Runtime, pods.launchers)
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
			if calls := q.sleeper.CallsOf("SleepIssue"); len(calls) != 0 {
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
	if calls := sleeper.CallsOf("SleepIssue"); len(calls) != 0 {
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
			d := quiet.New(quiet.Config{Sleeper: fake.NewRuntime(), Timers: &quiettest.ManualTimers{}, Log: quietLogger()})
			t.Cleanup(d.Close)
			if err := d.Boot(context.Background()); err != nil {
				t.Fatal(err)
			}
			runs.setQuiet(d, nil)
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

// errRolledBack ends a test's transaction with a rollback.
var errRolledBack = errors.New("the test rolls the transaction back")

// A wake of an issue's actor is written into its owner record in the wake's own transaction, and the quiet decision
// applies it only once that transaction commits: a wake whose transaction rolls back resumes nothing and owes
// nothing; a committed wake of an actor asleep resumes it; and a committed wake of an actor that the record holds
// suspended while the decision holds it awake, as after a suspend that the decision did not make, resumes it too,
// since the record owes its resume.
//
// Controls (run first): a wake applied before its transaction commits resumes the actor of the rolled-back wake; a
// wake never applied after the commit leaves the actor asleep; a wake that drops what the record owes leaves the
// actor suspended outside the decision asleep; each fails its case.
func TestAWakeIsAppliedOnceItsTransactionCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	owners := actorOwners{st: st, project: testpg.Project}
	pods := newAdmittingPods()
	sleeper := pods.Runtime
	// suspended puts the issue in the store with the record of its actor suspended, as the runtime records it.
	suspended := func(issue, uid string) {
		t.Helper()
		putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testpg.Project, Tree: issue, Title: issue, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
		name := strings.ToLower(issue) + "-aaaaaaaa"
		if _, _, err := owners.Reserve(ctx, actors.Owner{Atespace: "legion-test", Name: name, RequestID: uuid.NewString(), Kind: actors.OwnerIssue, Key: issue, Template: "legion-issue"}); err != nil {
			t.Fatal(err)
		}
		bound, err := owners.Bind(ctx, "legion-test", name, uid)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owners.RecordSleep(ctx, uid, bound.Revision, actors.Sleep{Suspended: true}); err != nil {
			t.Fatal(err)
		}
		sleeper.ScriptIssuePod(issue, uid)
	}
	owed := func(uid string) bool {
		t.Helper()
		found, err := st.ActorOwners(ctx, testpg.Project)
		if err != nil {
			t.Fatal(err)
		}
		for _, owner := range found {
			if owner.UID == uid {
				return owner.ResumeOwed
			}
		}
		t.Fatalf("the store holds no owner record of %s", uid)
		return false
	}
	suspended("TEST-1", "uid-1")
	sleeper.ScriptIssueSleep(runtime.IssueSleep{Key: "TEST-1", Asleep: true})
	cfg, ok := quietConfig(pods, &ownJobPods{}, quietLogger())
	if !ok {
		t.Fatal("the daemon runs no quiet decision for a pod runtime that puts an issue to sleep")
	}
	cfg.Timers = &quiettest.ManualTimers{}
	life, end := context.WithCancel(ctx)
	t.Cleanup(end)
	runs := &taskwayRuns{}
	d := startQuiet(life, cfg, &ownJobPods{}, runs, owners.OweResume)
	waitReady(t, d)
	w := &workflowRuntime{agentRuns: runs}
	wake := func(issue string, commit bool) error {
		return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := w.issueWake(ctx, tx, issue); err != nil || commit {
				return err
			}
			return errRolledBack
		})
	}

	if err := wake("TEST-1", false); !errors.Is(err, errRolledBack) {
		t.Fatalf("the wake's transaction = %v, want the test's rollback", err)
	}
	d.Wait()
	if calls := sleeper.CallsOf("ResumePod"); len(calls) != 0 || d.Phase("TEST-1") != "asleep" || owed("uid-1") {
		t.Fatalf("after a wake whose transaction rolled back the runtime was called %q, the decision holds TEST-1 %s and the record owes a resume %t; want nothing",
			sleeper.Methods(), d.Phase("TEST-1"), owed("uid-1"))
	}
	if err := wake("TEST-1", true); err != nil {
		t.Fatal(err)
	}
	if !owed("uid-1") {
		t.Error("the committed wake wrote no resume owed into the record of the actor that sleeps")
	}
	d.Wait()
	if calls := sleeper.CallsOf("ResumePod"); len(calls) != 1 || d.Phase("TEST-1") != "awake" {
		t.Fatalf("after the committed wake the runtime was called %q and the decision holds TEST-1 %s, want one resume", sleeper.Methods(), d.Phase("TEST-1"))
	}

	// An actor suspended outside the decision: its record holds it suspended, and the decision holds nothing of it.
	suspended("TEST-2", "uid-2")
	sleeper.ScriptIssueSleep(runtime.IssueSleep{Key: "TEST-2", Asleep: true})
	if err := wake("TEST-2", true); err != nil {
		t.Fatal(err)
	}
	d.Wait()
	if calls := slices.DeleteFunc(sleeper.CallsOf("ResumePod"), func(call fake.Call) bool { return call.Issue != "TEST-2" }); len(calls) != 1 {
		t.Fatalf("after the wake of TEST-2 the runtime was called %q, want the actor that its record holds suspended resumed", sleeper.Methods())
	}
}

// The boot read of the issues recorded asleep is tried again after it fails, until it is read: until then the decision
// holds nothing and arms nothing, and after it the issue recorded asleep is asleep, and a wake resumes it.
//
// Control (run first): a start that reads once leaves the decision unread, and the case fails.
//
//nolint:paralleltest // it shortens quietBootRetry, which each start of a decision reads.
func TestTheQuietBootReadIsTriedAgainUntilItIsRead(t *testing.T) {
	defer func(was time.Duration) { quietBootRetry = was }(quietBootRetry)
	quietBootRetry = 20 * time.Millisecond
	pods := newAdmittingPods()
	sleeper := pods.Runtime
	sleeper.ScriptIssuePod("LEGION-506", "pod-506")
	sleeper.ScriptIssueSleep(runtime.IssueSleep{Key: "LEGION-506", Asleep: true})
	sleeper.FailIssueSleeps(errors.New("the store does not answer"))
	failed := make(chan struct{})
	logged := atLine{Handler: slog.NewTextHandler(io.Discard, nil), run: sync.OnceFunc(func() { close(failed) }),
		message: "quiet: the boot read of the issues recorded asleep failed; it is tried again, and no wake is acknowledged until it is read"}
	cfg, ok := quietConfig(pods, &ownJobPods{}, slog.New(logged))
	if !ok {
		t.Fatal("the daemon runs no quiet decision for a pod runtime that puts an issue to sleep")
	}
	cfg.Timers = &quiettest.ManualTimers{}
	life, end := context.WithCancel(context.Background())
	defer end()
	d := startQuiet(life, cfg, &ownJobPods{}, &taskwayRuns{}, fakeOwe(sleeper))
	// Only a read that has failed can show a new try: a first read after the failure is cleared would succeed.
	testwait.ReceiveWithin(t, 10*time.Second, "the first boot read", "it must fail while the store does not answer", failed)
	if got := d.Phase("LEGION-506"); got != "awake" {
		t.Fatalf("before the boot read the decision holds LEGION-506 %s, want nothing read", got)
	}
	sleeper.FailIssueSleeps(nil)
	testwait.ReceiveWithin(t, 10*time.Second, "the quiet decision's boot read", "a read that failed must be tried again", d.Ready())
	if got := d.Phase("LEGION-506"); got != "asleep" {
		t.Fatalf("after the boot read the decision holds LEGION-506 %s, want asleep", got)
	}
	d.Wake("LEGION-506", sleeper.OweResume("LEGION-506"))
	d.Wait()
	if calls := sleeper.CallsOf("ResumePod"); len(calls) != 1 {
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
		cfg, ok := quietConfig(newAdmittingPods(), &ownJobPods{}, slog.New(logged))
		if !ok {
			t.Fatal("the daemon runs no quiet decision for a pod runtime that puts an issue to sleep")
		}
		reading, release := make(chan struct{}), make(chan struct{})
		cfg.Sleeper = heldBootRead{IssueSleeper: cfg.Sleeper, began: sync.OnceFunc(func() { close(reading) }), release: release}
		cfg.Timers = &quiettest.ManualTimers{}
		life, end := context.WithCancel(context.Background())
		d := startQuiet(life, cfg, &ownJobPods{}, &taskwayRuns{}, nil)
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
