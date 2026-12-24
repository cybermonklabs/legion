package supervise

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLaunchFailuresRunOutIntoFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.observe(runtime.Gone)
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 2})

	h.observe(runtime.Gone)

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{LaunchFailures: 3})
	h.wantCalls("Spawn", 3)
	if h.claim().Locator != nil || h.clock.Live() != 0 {
		t.Errorf("failed claim %+v with %d timers, want no locator and nothing armed", h.claim(), h.clock.Live())
	}
	if stored := h.store.load(testToken); stored.State != StateFailed {
		t.Errorf("stored state %s, want failed", stored.State)
	}
}

func TestAnAgentThatDiesWithWorkOutstandingIsFailedAtTheLimit(t *testing.T) {
	t.Parallel()
	for name, beforeDeath := range map[string]func(*harness){
		"dies in each turn of its task": func(h *harness) {
			h.must(StreamTurnStart{Claim: testToken})
			h.take()
			h.wantState(StateWorking)
		},
		"dies ready, before the re-sent task's turn": func(h *harness) { h.wantState(StateReady) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			h.must(StreamTurnStart{Claim: testToken})
			h.take()
			limit := testLimits().LaunchFailures
			for death := 1; death < limit; death++ {
				h.observe(runtime.Gone)
				h.relaunched()
				beforeDeath(h)
			}
			launches := len(h.calls("Resume"))

			h.observe(runtime.Gone)

			h.wantState(StateFailed)
			h.wantCalls("Resume", launches)
			h.wantBudgets(Budgets{Deaths: limit})
			stored := h.store.load(testToken)
			if stored.State != StateFailed || stored.Budgets.Deaths != limit || stored.Pending == nil {
				t.Errorf("stored claim %s with budgets %+v and pending %+v, want it failed at %d deaths with its task kept",
					stored.State, stored.Budgets, stored.Pending, limit)
			}
		})
	}
}

func TestADeathReportedAgainOverTheKeptProcessIsChargedOnce(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	for _, row := range []struct {
		name   string
		before int
		task   bool
	}{
		{"the claim's first death", 0, true},
		{"the death its budget would run out on", limit - 2, true},
		{"a death in a turn no delivery is owed for, and a task given after it", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			deaths := row.before + 1
			h := newHarness(t)
			h.reach(StateReady)
			if row.task {
				h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			}
			h.must(StreamTurnStart{Claim: testToken})
			if row.task {
				h.take()
			}
			for range row.before {
				h.observe(runtime.Gone)
				h.relaunched()
				h.must(StreamTurnStart{Claim: testToken})
				if row.task {
					h.take()
				}
			}
			dead := h.locator()
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store

			gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
			if err := h.handle(gone); err == nil {
				t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
			}

			h.wantState(StateWorking)
			h.wantBudgets(Budgets{Deaths: deaths})
			if got := h.claim(); got.Locator == nil || *got.Locator != dead || !got.ProcessGone {
				t.Fatalf("the refused claim records %+v with ProcessGone %v, want the dead process it kept, %+v, reported gone",
					got.Locator, got.ProcessGone, dead)
			}
			if !row.task {
				h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			}

			store.failing = false
			h.must(gone)

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: deaths})
			h.relaunched()
		})
	}
}

func TestADeathChargedBeforeARestartIsNotChargedAgainAfterIt(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	for range limit - 2 {
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
	}

	dead := h.locator()
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
	}
	h.wantState(StateWorking)
	h.wantBudgets(Budgets{Deaths: limit - 1})

	stored := h.store.load(testToken)
	if stored.Budgets.Deaths != limit-1 || !stored.DeathCharged {
		t.Fatalf("the stored claim carries %d deaths with DeathCharged %v, want %d with the charge recorded: the restart reads this and nothing else",
			stored.Budgets.Deaths, stored.DeathCharged, limit-1)
	}

	h.restart()
	if restored := h.claim(); restored.State != StateWorking || restored.Locator == nil || *restored.Locator != dead {
		t.Fatalf("the restored claim is %s recording %+v, want it working over the dead process %+v",
			restored.State, restored.Locator, dead)
	}

	h.must(gone)

	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: limit - 1})
	h.wantState(StateLaunching)
	h.relaunched()
}

func TestAReportThatFindsTheProcessRunningClearsTheStoredCharge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	dead := h.locator()
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
	}

	h.restart()
	if restored := h.claim(); !restored.DeathCharged {
		t.Fatalf("the restored claim carries DeathCharged %v, want the charge the store holds", restored.DeathCharged)
	}

	h.observe(runtime.Alive)

	if stored := h.store.load(testToken); stored.DeathCharged {
		t.Fatal("the stored claim still carries the charge of a process that is running, want it cleared: the death that process dies next is a death of its own")
	}
}

func TestADeathWhoseTakeBackWriteFailedIsChargedAtTheReportThatTakesItBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	limit := testLimits().LaunchFailures

	for death := 1; death <= limit; death++ {
		h.store.fail("PutDelivery", errBoom)
		gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
		if err := h.handle(gone); err == nil {
			t.Fatalf("death %d reported success with the take-back write failing", death)
		}
		h.wantState(StateWorking)
		h.wantBudgets(Budgets{Deaths: death - 1})

		h.store.fail("PutDelivery", nil)
		h.must(gone)

		if death == limit {
			break
		}
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: death})
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
	}

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{Deaths: limit})
	if stored := h.store.load(testToken); stored.State != StateFailed || stored.Pending == nil {
		t.Fatalf("stored claim %s with pending %+v, want it failed at the deaths limit with its task kept",
			stored.State, stored.Pending)
	}
}

func TestADeathBeforeReadyIsALaunchFailureNotADeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)

	h.observe(runtime.Gone)

	h.wantBudgets(Budgets{LaunchFailures: 2, Deaths: 1})
}

// that keep a turn from ending should ever fail a claim. A notice's turn that runs while the
// interrupted task waits for its take leaves that task still waiting, and its end clears the
func TestATurnThatEndsClearsTheDeathsEvenWhenItNeverRanTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.observe(runtime.Gone)
	h.relaunched()
	h.wantPrompts(2)
	h.wantBudgets(Budgets{Deaths: 1})

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task still waiting", p)
	}
	h.wantBudgets(Budgets{})
}

func TestATaskThatEndsTakesItsDeathsWithIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "round one", Phase: "implementing", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	for range testLimits().LaunchFailures - 1 {
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
	}
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	h.observe(runtime.Gone)
	h.wantState(StateSuspended)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after the daemon's suspension, want the finished phase's task retired", p)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "round two", Phase: "implementing", Generation: 6})
	h.relaunched()
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
}

func TestACompletedTurnAfterEachDeathKeepsTheClaimRelaunching(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	for range 2 * testLimits().LaunchFailures {
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
	}
	h.wantBudgets(Budgets{})
}

func TestAParkedAgentWithNothingPendingIsRelaunchedHoweverOftenItDies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	for range 2 * testLimits().LaunchFailures {
		h.observe(runtime.Gone)
		h.relaunched()
	}
	h.wantState(StateReady)
	h.wantBudgets(Budgets{})
}

func TestAFailedClaimSuspendsTheProcessItStillRecords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	var dead runtime.Locator
	for range 3 {
		dead = h.locator()
		h.observe(runtime.Gone)
	}

	h.wantState(StateFailed)
	if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != dead {
		t.Errorf("suspended %+v, want the process the claim failed on %+v", suspends[0].Locator, dead)
	}
	h.wantCalls("Release", 0)
}

func TestAFailedClaimWhoseSuspendFailsStillFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailSuspend(errBoom)
	for range 3 {
		h.observe(runtime.Gone)
	}

	h.wantState(StateFailed)
	if stored := h.store.load(testToken); stored.State != StateFailed || stored.Locator != nil {
		t.Errorf("stored %+v, want the failure persisted with no locator", stored)
	}
	if lines := h.logs.lines("suspend", errBoom.Error()); len(lines) != 1 {
		t.Errorf("logged %v, want the failed suspension named once", lines)
	}
}

func TestASpawnTheRuntimeRefusesIsALaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})

	h.must(RequestSpawn{Claim: testToken})

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
	if h.generation() != 2 {
		t.Errorf("generation %d, want the retry's 2", h.generation())
	}
}

func TestASpawnCutShortByItsContextIsChargedNothing(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	gated := &gatedSpawn{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h.deps.Runtime = gated
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	ctx, cancel := context.WithCancel(h.ctx)
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(ctx, RequestSpawn{Claim: testToken}) }()
	select {
	case <-gated.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the launch never reached the runtime")
	}
	cancel()

	select {
	case err := <-launched:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cut-short launch returned %v, want its context's cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the launch did not end with its context")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	select {
	case <-gated.entered:
		t.Fatal("the machine tried the launch again after its context ended")
	default:
	}
	if h.generation() != 1 || h.claim().Locator != nil {
		t.Errorf("claim %+v, want generation 1 with no process recorded", h.claim())
	}
	if lines := h.logs.lines("launch cut short; its context ended"); len(lines) != 1 {
		t.Errorf("logged %v, want the launch cut short by its context once", lines)
	}
	if lines := h.logs.lines("launch failed"); len(lines) != 0 {
		t.Errorf("logged %v, want no launch failure", lines)
	}
}

func TestSpawnsTheRuntimeKeepsRefusingEndInFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})

	err := h.handle(RequestSpawn{Claim: testToken})

	if !errors.Is(err, errBoom) {
		t.Errorf("spawn returned %v, want the runtime's last refusal", err)
	}
	h.wantState(StateFailed)
	h.wantBudgets(Budgets{LaunchFailures: 3})
	h.wantCalls("Spawn", 3)
	h.wantCalls("Suspend", 0)
}

const testLaunchBackoff = 2 * time.Second

func TestChargedLaunchFailuresAreSpacedByTheBackoff(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*harness){
		"a launch the runtime refuses": func(h *harness) {
			h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
			if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, errBoom) {
				t.Fatalf("spawn returned %v, want the runtime's last refusal", err)
			}
		},
		"a process that dies before its agent is ready": func(h *harness) {
			h.launch()
			h.observe(runtime.Gone)
			h.observe(runtime.Gone)
			h.observe(runtime.Gone)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)

			fail(h)

			h.wantState(StateFailed)
			h.wantBudgets(Budgets{LaunchFailures: 3})
			h.clock.mu.Lock()
			slept := slices.Clone(h.clock.slept)
			h.clock.mu.Unlock()
			if len(slept) != 2 {
				t.Fatalf("the machine waited %v before its tries, want two waits, before the second try and the third", slept)
			}
			for i, step := range []time.Duration{testLaunchBackoff, 2 * testLaunchBackoff} {
				if slept[i] < step/2 || slept[i] > step {
					t.Errorf("wait %d before try %d was %s, want between %s and %s", i+1, i+2, slept[i], step/2, step)
				}
			}
		})
	}
}

func TestAChargeOutlivesADaemonStopDuringTheBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})
	stopping, stop := context.WithCancel(h.ctx)
	defer stop()
	h.store.onPut = func(c Claim) {
		if c.Budgets.LaunchFailures == 1 {
			stop()
		}
	}

	if err := h.m.Handle(stopping, RequestSpawn{Claim: testToken}); !errors.Is(err, context.Canceled) {
		t.Fatalf("spawn whose backoff the stop cut short = %v, want the stop's context error", err)
	}

	h.wantCalls("Spawn", 1)
	if stored := h.store.load(testToken); stored.State != StateLaunching || stored.Budgets.LaunchFailures != 1 || stored.Locator != nil {
		t.Fatalf("stored claim after a stop in the backoff = %s with budgets %+v and locator %v, want launching with the charge and no process",
			stored.State, stored.Budgets, stored.Locator)
	}
}

func TestALaunchWhoseSpecCannotBeBuiltIsALaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = errBoom

	err := h.handle(RequestSpawn{Claim: testToken})

	if !errors.Is(err, errBoom) {
		t.Errorf("spawn returned %v, want the spec's error", err)
	}
	h.wantState(StateFailed)
	h.wantCalls("Spawn", 0)
}

func TestALaunchWhoseSpecWaitsChargesNothingAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = errors.Join(errors.New("GitHub answered pull request #42 at another head than the record's"), ErrLaunchWaits)

	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("spawn whose spec waits = %v, want the spec's wait", err)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", 0)
	if c := h.claim(); !strings.Contains(c.LastStartFailure, "another head than the record's") {
		t.Errorf("the waiting claim records %q as its last start failure, want the spec's wait", c.LastStartFailure)
	}

	h.specs.err = nil
	h.advance(testProbe)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
}

func TestAResumeTheRuntimeRefusesIsALaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 2})
	h.wantCalls("Resume", 2)
}

func TestAMachineRefusesLimitsOrTimeoutsThatCannotWork(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*Deps){
		"LaunchFailures":        func(d *Deps) { d.Limits.LaunchFailures = 0 },
		"PromptFailures":        func(d *Deps) { d.Limits.PromptFailures = 0 },
		"PromptRetires":         func(d *Deps) { d.Limits.PromptRetires = 0 },
		"Boot":                  func(d *Deps) { d.Timeouts.Boot = 0 },
		"RegistrationIntervals": func(d *Deps) { d.Timeouts.RegistrationIntervals = 0 },
		"RPC":                   func(d *Deps) { d.Timeouts.RPC = 0 },
		"Probe":                 func(d *Deps) { d.Timeouts.Probe = 0 },
		"Stop":                  func(d *Deps) { d.Timeouts.Stop = 0 },
		"LaunchBackoff":         func(d *Deps) { d.Timeouts.LaunchBackoff = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			h := newBareHarness(t)
			mutate(&h.deps)
			if _, err := NewMachine(h.ctx, h.deps, queuedClaim()); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("new machine with %s zero returned %v, want a refusal naming it", name, err)
			}
		})
	}
}

func TestRetryRelaunchesAFailedClaimOnItsSessionWithFreshBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim Claim
		retry Event
	}{
		{"the architect's retry of a worker", queuedClaim(), RequestRetry{Claim: testToken}},
		{"the operator's retry of an architect", rootClaim(), RequestAskedRetry{Claim: rootToken, By: SuspendedByOperator}},
		{"the operator's retry of a phase worker", queuedClaim(), RequestAskedRetry{Claim: testToken, By: SuspendedByOperator}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.claim)
			h.reach(StateReady)
			for range 3 {
				h.observe(runtime.Gone)
			}
			h.wantState(StateFailed)
			if _, workflow := tc.retry.(RequestRetry); workflow {
				h.advance(time.Hour)
			}
			resumes := len(h.calls("Resume"))

			h.must(tc.retry)

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			calls := h.wantCalls("Resume", resumes+1)
			if got := calls[len(calls)-1].Spec.ResumeSessionFile; got != sessionFile {
				t.Errorf("retry resumed session file %q, want the claim's %q", got, sessionFile)
			}
			h.relaunched()
			h.wantState(StateReady)
		})
	}
}

func TestTheOperatorsRetryOfTheControllerIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, names string
		claim       Claim
	}{
		{"the controller", "the daemon's controller keeper retries the controller", controllerClaim()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.claim)
			h.reach(StateReady)
			for range 3 {
				h.observe(runtime.Gone)
			}
			h.wantState(StateFailed)
			h.advance(time.Hour)
			before, calls, puts := h.claim(), len(h.rt.Calls()), len(h.store.history())

			err := h.handle(RequestAskedRetry{Claim: tc.claim.Token, By: SuspendedByOperator})

			var refused *RefusedError
			if !errors.As(err, &refused) || !errors.Is(err, ErrRetryNotTheController) || refused.State != StateFailed ||
				!strings.Contains(err.Error(), tc.names) {
				t.Fatalf("the operator's retry of %s returned %v, want the controller refusal naming %q", tc.name, err, tc.names)
			}
			if after := h.claim(); after.State != before.State || after.Budgets != before.Budgets || after.Generation != before.Generation {
				t.Errorf("the refused retry moved the claim: %+v -> %+v", before, after)
			}
			if got := h.rt.Calls()[calls:]; len(got) != 0 {
				t.Errorf("the refused retry asked the runtime %+v", got)
			}
			if got := len(h.store.history()); got != puts {
				t.Errorf("the refused retry wrote the claim %d times", got-puts)
			}
		})
	}
}

func TestRetryWaitsOutTheProcessTheClaimLastRan(t *testing.T) {
	t.Parallel()
	wantRetryWaitsOut := func(t *testing.T, h *harness, last runtime.Locator) {
		t.Helper()
		h.advance(time.Hour)
		resumes := len(h.calls("Resume"))
		h.must(RequestRetry{Claim: testToken})
		calls := h.wantCalls("Resume", resumes+1)
		if prev := calls[len(calls)-1].Previous; prev == nil || *prev != last {
			t.Errorf("retry resumed waiting out %+v, want the process the claim last ran %+v", prev, last)
		}
	}
	t.Run("retired by its exit", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		last := h.locator()
		h.must(RequestExit{Claim: testToken, Generation: h.generation(), Session: session, Reason: "phase complete"})
		h.wantState(StateRetired)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed with its suspension refused", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailSuspend(errBoom)
		h.observe(runtime.Gone)
		h.observe(runtime.Gone)
		last := h.locator()
		h.observe(runtime.Gone)
		h.wantState(StateFailed)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed when a registration deadline spent the launches", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.observe(runtime.Gone)
		h.advance(deadline)
		last := h.locator()
		h.advance(deadline)
		h.wantState(StateFailed)
		wantRetryWaitsOut(t, h, last)
	})
}
