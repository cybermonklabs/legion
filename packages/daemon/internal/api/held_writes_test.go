package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// refusedOnceStore is the supervise store whose next claim write, once armed, the server refuses
// for a CHECK the row breaks, which the claim-write policy refuses rather than owes: the machine
// reads its row again and holds its claim's writes for a probe interval (supervise's withheld).
type refusedOnceStore struct {
	supervise.Store
	armed atomic.Bool
}

func (s *refusedOnceStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		return false, &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
			Severity: "ERROR", ConstraintName: "claims_state_check"}
	}
	return s.Store.PutClaim(ctx, c)
}

// windowClock is the route harness's clock for the window after a refused claim write. It stands
// still until the test moves it (advance), and a move fires each relaunch and window-end timer a
// machine armed that is due by then, in the order they fall due, on the test's goroutine. Every
// other timer stays armed and never fires, as on stillClock, so the test sees what the window's
// end did and nothing else.
type windowClock struct {
	stillClock
	mu     sync.Mutex
	now    time.Time
	timers []*windowTimer
}

// windowTimer is one timer a machine armed on a windowClock.
type windowTimer struct {
	clock *windowClock
	due   time.Time
	f     func()
}

func (t *windowTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	i := slices.Index(t.clock.timers, t)
	if i < 0 {
		return false
	}
	t.clock.timers = slices.Delete(t.clock.timers, i, i+1)
	return true
}

func newWindowClock() *windowClock { return &windowClock{now: stillClock{}.Now()} }

func (c *windowClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *windowClock) AfterFuncKind(kind supervise.TimerKind, d time.Duration, f func()) supervise.Cancel {
	return c.AtKind(kind, c.Now().Add(d), f)
}

func (c *windowClock) AtKind(kind supervise.TimerKind, at time.Time, f func()) supervise.Cancel {
	if kind != supervise.TimerRelaunch && kind != supervise.TimerWindowEnd {
		return stopped{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &windowTimer{clock: c, due: at, f: f}
	c.timers = append(c.timers, t)
	return t
}

// advance moves the clock d forward and fires each timer due by then, the earliest first, a timer
// a firing arms due by then among them.
func (c *windowClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		next := -1
		for i, t := range c.timers {
			if !t.due.After(c.now) && (next < 0 || t.due.Before(c.timers[next].due)) {
				next = i
			}
		}
		if next < 0 {
			c.mu.Unlock()
			return
		}
		due := c.timers[next]
		c.timers = slices.Delete(c.timers, next, next+1)
		c.mu.Unlock()
		due.f()
	}
}

// heldWindow is the route harness over a store that refuses the next claim write once armed, and
// a windowClock, both set before any claim is created, since a machine takes its dependencies
// when it is built.
func heldWindow(t *testing.T, h *harness) (*refusedOnceStore, *windowClock) {
	t.Helper()
	refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = refusing
	clock := newWindowClock()
	h.supervisor.deps.Clock = clock
	return refusing, clock
}

// holdWrites opens the window after a refused claim write on m: the store refuses the claim write
// of an entry the claim is given, and the machine holds the claim's writes for a probe interval.
func holdWrites(t *testing.T, refusing *refusedOnceStore, m *supervise.Machine) {
	t.Helper()
	refusing.armed.Store(true)
	c := m.Claim()
	if err := m.EntryGiven(context.Background(), c.Role, c.GivenEntry+1); err == nil || refusing.armed.Load() {
		t.Fatalf("setup: the claim write must reach the store and be refused, got %v", err)
	}
}

// heldFailedArchitect is the operator's architect failed with its launch budget spent: the runtime
// refused each of the harness's three launches, so no refused answer is left scripted for a later
// launch. Its claim's writes are then held after a claim write the store refused. The window, a
// probe interval long, stays open until the test moves the clock.
func heldFailedArchitect(t *testing.T) (*harness, *windowClock) {
	t.Helper()
	h := newHarness(t)
	refusing, clock := heldWindow(t, h)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refused, refused, refused)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("setup: spawn of an architect whose every launch the runtime refused = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	if failed := h.stored(architectToken); failed.State != supervise.StateFailed || len(failed.LaunchFailureTimes) != 3 {
		t.Fatalf("setup: the architect is stored %s counting the failed launches %v, want failed with the harness's limit of three",
			failed.State, failed.LaunchFailureTimes)
	}
	machine, _ := h.supervisor.Machine(architectToken)
	holdWrites(t, refusing, machine)
	return h, clock
}

// wantAdmittedForTheWindowsEnd is a request in the window after a refused claim write that the
// daemon took: it answered status with no Retry-After, started no process, and wrote the claim
// launching with no process, so a restart would relaunch it.
func wantAdmittedForTheWindowsEnd(t *testing.T, h *harness, recorder *httptest.ResponseRecorder, status int, token claim.Token,
	launches int) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("the request in the window = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	if got := recorder.Header().Get("Retry-After"); got != "" {
		t.Errorf("Retry-After = %q, want none: the request was done", got)
	}
	if got := launchesOf(h) - launches; got != 0 {
		t.Errorf("the request started %d processes inside the window, want none", got)
	}
	if stored := h.stored(token); stored.State != supervise.StateLaunching || stored.Locator != nil {
		t.Errorf("the claim is stored %s with process %+v, want launching with none: its launch waits for the window's end", stored.State, stored.Locator)
	}
}

// wantLaunchedAtTheWindowsEnd moves the clock through the window's end and a probe interval past
// it: no process starts before the end, the claim's launch starts one there, and nothing starts
// after it.
func wantLaunchedAtTheWindowsEnd(t *testing.T, h *harness, clock *windowClock, token claim.Token, launches int) {
	t.Helper()
	probe := h.supervisor.deps.Timeouts.Probe
	clock.advance(probe - time.Second)
	if got := launchesOf(h) - launches; got != 0 {
		t.Fatalf("%d processes started before the window's end, want none", got)
	}
	clock.advance(time.Second)
	if got := launchesOf(h) - launches; got != 1 {
		t.Fatalf("at the window's end %d processes started, want the launch made once", got)
	}
	m, _ := h.supervisor.Machine(token)
	if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator == nil {
		t.Fatalf("at the window's end the claim is %s with process %+v, want launching with the process it started", c.State, c.Locator)
	}
	clock.advance(probe)
	if got := launchesOf(h) - launches; got != 1 {
		t.Fatalf("a probe interval after the window %d processes started, want the one launch alone", got)
	}
}

// The operator's retry of a claim whose writes are held after a claim write the store refused is
// done: it is answered 200, the claim is admitted and written launching at once, and its launch
// is made once at the window's end, when the machine makes claim writes again.
func TestARetryWhileTheClaimsWritesAreHeldLaunchesAtTheWindowsEnd(t *testing.T) {
	t.Parallel()
	h, clock := heldFailedArchitect(t)
	launches := launchesOf(h)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/retry", nil)

	wantAdmittedForTheWindowsEnd(t, h, recorder, http.StatusOK, architectToken, launches)
	wantLaunchedAtTheWindowsEnd(t, h, clock, architectToken, launches)
}

// The operator's spawn of a claim whose writes are held after a claim write the store refused — an
// architect the operator stopped — is done as the retry is: answered 200, the claim admitted and
// written launching at once, and its agent resumed once at the window's end.
func TestASpawnWhileTheClaimsWritesAreHeldLaunchesAtTheWindowsEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusing, clock := heldWindow(t, h)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("setup: spawn = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	h.ready(architectToken, "ses_architect", 1)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("setup: stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	m, _ := h.supervisor.Machine(architectToken)
	holdWrites(t, refusing, m)
	launches := launchesOf(h)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())

	wantAdmittedForTheWindowsEnd(t, h, recorder, http.StatusOK, architectToken, launches)
	wantLaunchedAtTheWindowsEnd(t, h, clock, architectToken, launches)
}

// The operator's spawn with a task, of a claim whose writes are held after a claim write the store
// refused, is done as a spawn without one is: answered 200, the claim admitted and written
// launching at once with the task it is to be sent, since the person who asked the spawn asked
// the task too, and its agent resumed once at the window's end, which is sent the task once it is
// ready.
func TestASpawnWithATaskWhileTheClaimsWritesAreHeldSendsItAfterTheWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusing, clock := heldWindow(t, h)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("setup: spawn = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	h.ready(architectToken, "ses_architect", 1)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("setup: stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	m, _ := h.supervisor.Machine(architectToken)
	holdWrites(t, refusing, m)
	launches := launchesOf(h)
	body := spawnBody()
	body.Task = "Carry on with the plan."

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)

	wantAdmittedForTheWindowsEnd(t, h, recorder, http.StatusOK, architectToken, launches)
	if stored := h.stored(architectToken); stored.Pending == nil || stored.Pending.Task != body.Task {
		t.Fatalf("the claim is stored holding %+v, want the spawn's task written with it", stored.Pending)
	}
	wantLaunchedAtTheWindowsEnd(t, h, clock, architectToken, launches)
	conn := connected(h, architectToken)
	h.ready(architectToken, "ses_architect", m.Claim().Generation)
	settled(h, architectToken)
	sent := 0
	for _, prompt := range conn.Prompts() {
		if strings.Contains(prompt.Message, body.Task) {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("the agent was sent %#v at its ready, want the spawn's task once", conn.Prompts())
	}
}

// An architect's assignment that retries its reviewer, failed on a moved head, while that
// reviewer's claim writes are held after a claim write the store refused is done: the assignment
// is recorded and answered 200, the reviewer's failed launches are emptied and it is admitted,
// both written at once, and the reviewer is launched once at the window's end.
func TestAnAssignmentWhileItsReviewersWritesAreHeldLaunchesItAtTheWindowsEnd(t *testing.T) {
	h := newReviewAssignHarness(t)
	refusing, clock := heldWindow(t, h)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	holdWrites(t, refusing, m)
	launches := launchesOf(h)

	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)

	wantAdmittedForTheWindowsEnd(t, h, recorder, http.StatusOK, token, launches)
	if got, stored := m.Claim(), h.stored(token); len(got.LaunchFailureTimes) != 0 || len(stored.LaunchFailureTimes) != 0 {
		t.Errorf("after the assignment the reviewer counts the failed launches %v and its row %v, want none in either", got.LaunchFailureTimes, stored.LaunchFailureTimes)
	}
	wantLaunchedAtTheWindowsEnd(t, h, clock, token, launches)
}

// The operator's retry of a failed phase worker while its claim's writes are held after a claim
// write the store refused is done: its first act, the emptying of the worker's window of failed
// launches (supervise.Machine.PrepareAskedRetry), is written at once, and the route restarts the
// worker's phase (intake.RestartPhase) and answers 202. The start that restart writes reaches the
// claim as the workflow's own retry, which the window answers its wait, so the outbox runs its row
// again at the window's end, and that start launches the worker once.
func TestAPhaseWorkersRetryWhileItsWritesAreHeldRestartsItsPhase(t *testing.T) {
	t.Parallel()
	facts := &phaseRestarter{}
	h := newHarness(t)
	refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = refusing
	clock := &steppedClock{now: stillClock{}.Now()}
	h.supervisor.deps.Clock = clock
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{facts},
	}).Handler
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	refusedLaunch := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refusedLaunch, refusedLaunch, refusedLaunch)
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("spawn of a worker whose every launch the runtime refused = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	token, err := claim.NewToken(testProject, worker.Issue, worker.Role)
	if err != nil {
		t.Fatal(err)
	}
	workingIssue(t, h, phase.Implementing)
	m, _ := h.supervisor.Machine(token)
	if c := m.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) == 0 {
		t.Fatalf("setup: the worker is %s counting the failed launches %v, want failed with some counted", c.State, c.LaunchFailureTimes)
	}
	until := clock.Now().Add(h.supervisor.deps.Timeouts.Probe)
	holdWrites(t, refusing, m)
	spawns := len(h.runtime.CallsOf("Spawn"))

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the retry in the window = %d, want 202, its phase restarted; body %s", recorder.Code, recorder.Body)
	}
	if got := recorder.Header().Get("Retry-After"); got != "" {
		t.Errorf("Retry-After = %q, want none: the retry was done", got)
	}
	applied := facts.recorded()
	if len(applied) != 1 {
		t.Fatalf("the retry applied %d facts, want the phase's restart alone: %#v", len(applied), applied)
	}
	if fact, ok := applied[0].(intake.RestartPhase); !ok || fact.Issue != "LEGION-209" || fact.Role != claim.RoleImplementer {
		t.Fatalf("the retry applied %#v, want RestartPhase{LEGION-209, implementer}", applied[0])
	}
	if got, stored := m.Claim(), h.stored(token); got.State != supervise.StateFailed || len(got.LaunchFailureTimes) != 0 ||
		stored.State != supervise.StateFailed || len(stored.LaunchFailureTimes) != 0 {
		t.Errorf("after the retry the worker is %s counting %v and stored %s counting %v; want it failed until the phase's start runs, counting none in either",
			got.State, got.LaunchFailureTimes, stored.State, stored.LaunchFailureTimes)
	}

	// The start the restart wrote, as the outbox delivers it to a failed claim (internal/daemon's
	// startRetry): inside the window it is answered the window's wait, and the outbox runs its row
	// again then.
	start := supervise.RequestRetry{Claim: token, From: supervise.WorkflowLaunch(1)}
	if at, waits := wait.UntilAt(m.Handle(h.ctx, start)); !waits || !at.Equal(until) {
		t.Fatalf("the workflow's start inside the window answered no wait until %s", until)
	}
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
		t.Fatalf("the worker was spawned %d times inside the window, want none", got-spawns)
	}
	clock.set(until)
	if err := m.Handle(h.ctx, start); err != nil {
		t.Fatalf("the workflow's start at the window's end: %v", err)
	}
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
		t.Fatalf("the worker was spawned %d times at the window's end, want once", got-spawns)
	}
	if after := m.Claim(); after.State != supervise.StateLaunching || after.Locator == nil {
		t.Fatalf("the retried worker is %s over %+v, want it launching a process", after.State, after.Locator)
	}
}

// The operator's retry of a stopped phase worker, which clears no failed launch and leaves no
// session, restarts the worker's phase whether or not its claim's writes are held after a claim
// write the store refused: the route records the restart and queues the phase's start, whose
// launch the outbox makes once the window is over, and asks the runtime for nothing itself.
func TestAQueuedPhaseWorkersRetryRestartsItsPhaseWhileItsWritesAreHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "in the window", held: true},
		{name: "after the window"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := retryHarness(t)
			refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
			h.supervisor.deps.Store = refusing
			clock := &steppedClock{now: stillClock{}.Now()}
			h.supervisor.deps.Clock = clock
			token, _ := h.launchIn(statusRoot, statusChild, claim.RoleImplementer)
			h.ready(token, "ses_implementer", 1)
			workingIssue(t, h, phase.Implementing)
			route := "/legion/v1/operator/claims/" + string(token)
			if recorder := h.operator(http.MethodPost, route+"/stop", nil); recorder.Code != http.StatusOK {
				t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			m, ok := h.supervisor.Machine(token)
			if !ok {
				t.Fatalf("no machine for %s", token)
			}
			holdWrites(t, refusing, m)
			if c := m.Claim(); c.State != supervise.StateQueued || len(c.LaunchFailureTimes) != 0 ||
				c.Budgets.LaunchFailures != 0 || c.Session != "ses_implementer" {
				t.Fatalf("setup: worker is %s on %q with %d launch failures (%v), want queued on ses_implementer with none",
					c.State, c.Session, c.Budgets.LaunchFailures, c.LaunchFailureTimes)
			}
			before := readIssue(t, h, statusChild)
			if before == nil || before.Phase != phase.Implementing {
				t.Fatalf("setup: issue = %+v, want implementing", before)
			}
			factCount := len(facts.recorded())
			spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))
			if !tc.held {
				clock.set(clock.Now().Add(h.supervisor.deps.Timeouts.Probe))
			}

			recorder := h.operator(http.MethodPost, route+"/retry", nil)

			if recorder.Code != http.StatusAccepted {
				t.Errorf("retry = %d, want 202; body %s", recorder.Code, recorder.Body)
			}
			if got := recorder.Header().Get("Retry-After"); got != "" {
				t.Errorf("Retry-After = %q, want none", got)
			}
			if gotSpawns, gotResumes := len(h.runtime.CallsOf("Spawn"))-spawns, len(h.runtime.CallsOf("Resume"))-resumes; gotSpawns != 0 || gotResumes != 0 {
				t.Errorf("the route asked the runtime for %d spawns and %d resumes, want neither", gotSpawns, gotResumes)
			}
			applied := facts.recorded()[factCount:]
			want := intake.RestartPhase{Issue: statusChild, Role: claim.RoleImplementer, Claim: token}
			if len(applied) != 1 || applied[0] != want {
				t.Errorf("the retry applied %+v, want %+v", applied, want)
			}
			after := readIssue(t, h, statusChild)
			if after == nil {
				t.Fatal("the issue's record disappeared")
			}
			if after.Phase != phase.Implementing || !after.MovedAt.After(before.MovedAt) {
				t.Errorf("the retry left the issue at %s, moved at %s; want implementing with a move after %s",
					after.Phase, after.MovedAt, before.MovedAt)
			}
			_, start := queuedStart(t, h, statusChild, claim.RoleImplementer)
			if !start.ResendEntry {
				t.Errorf("the retry queued %+v, want a resend of the implementing step", start)
			}
		})
	}
}
