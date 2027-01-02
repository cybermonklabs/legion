package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLaunchFailuresRunOutIntoExhausted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.observe(runtime.Gone)
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 2})

	h.observe(runtime.Gone)

	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{LaunchFailures: 3})
	h.wantCalls("Spawn", 3)
	if h.claim().Locator != nil || h.clock.Live() != 0 {
		t.Errorf("exhausted claim %+v with %d timers, want no locator and nothing armed", h.claim(), h.clock.Live())
	}
	if stored := h.store.load(testToken); stored.State != StateExhausted || stored.FailureCause != CauseDied {
		t.Errorf("stored state %s with cause %q, want exhausted with cause %q", stored.State, stored.FailureCause, CauseDied)
	}
}

func TestAnAgentThatDiesWithWorkOutstandingIsExhaustedAtTheLimit(t *testing.T) {
	t.Parallel()
	for name, beforeDeath := range map[string]func(*harness){
		"dies in each turn of its task": func(h *harness) {
			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
		},
		"dies ready, before the re-sent task's turn": func(h *harness) { h.wantState(StateReady) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			h.must(StreamTurnStart{Claim: testToken})
			limit := testLimits().LaunchFailures
			for death := 1; death < limit; death++ {
				h.observe(runtime.Gone)
				h.relaunched()
				beforeDeath(h)
			}
			launches := len(h.calls("Resume"))

			h.observe(runtime.Gone)

			h.wantState(StateExhausted)
			h.wantCalls("Resume", launches)
			h.wantBudgets(Budgets{Deaths: limit})
			stored := h.store.load(testToken)
			if stored.State != StateExhausted || stored.Budgets.Deaths != limit || stored.Pending == nil {
				t.Errorf("stored claim %s with budgets %+v and pending %+v, want it exhausted at %d deaths with its task kept",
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
			for range row.before {
				h.observe(runtime.Gone)
				h.relaunched()
				h.must(StreamTurnStart{Claim: testToken})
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
	for range limit - 2 {
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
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
	}

	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{Deaths: limit})
	if stored := h.store.load(testToken); stored.State != StateExhausted || stored.Pending == nil {
		t.Fatalf("stored claim %s with pending %+v, want it exhausted at the deaths limit with its task kept",
			stored.State, stored.Pending)
	}
}

func TestADeathBeforeReadyIsALaunchFailureNotADeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.restart()
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})

	h.observe(runtime.Gone)

	h.wantBudgets(Budgets{LaunchFailures: 2, Deaths: 1})
	h.restart()
	h.wantBudgets(Budgets{LaunchFailures: 2, Deaths: 1})
}

func TestATurnThatEndsClearsTheDeathsEvenWhenItNeverRanTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.relaunched()
	resent := h.wantPrompts(2)[1].DeliveryID
	h.wantBudgets(Budgets{Deaths: 1})

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: resent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task still waiting", p)
	}
	h.wantBudgets(Budgets{})
}

func TestACompletedTurnAfterEachDeathKeepsTheClaimRelaunching(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	for range 2 * testLimits().LaunchFailures {
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.must(StreamTurnStart{Claim: testToken})
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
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

func TestAnExhaustedClaimSuspendsTheProcessItStillRecords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	var dead runtime.Locator
	for range 3 {
		dead = h.locator()
		h.observe(runtime.Gone)
	}

	h.wantState(StateExhausted)
	if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != dead {
		t.Errorf("suspended %+v, want the process the claim ran out on %+v", suspends[0].Locator, dead)
	}
	h.wantCalls("Release", 0)
}

func TestAnExhaustedClaimWhoseSuspendFailsIsStillExhausted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailStop(errBoom)
	for range 3 {
		h.observe(runtime.Gone)
	}

	h.wantState(StateExhausted)
	if stored := h.store.load(testToken); stored.State != StateExhausted || stored.Locator != nil {
		t.Errorf("stored %+v, want the exhaustion persisted with no locator", stored)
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
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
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

func TestSpawnsTheRuntimeKeepsRefusingEndInExhausted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})

	err := h.handle(RequestSpawn{Claim: testToken})

	if !errors.Is(err, errBoom) {
		t.Errorf("spawn returned %v, want the runtime's last refusal", err)
	}
	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{LaunchFailures: 3})
	h.wantCalls("Spawn", 3)
	h.wantCalls("Stop", 0)
}

func TestExactTaskCheckoutSetupFailuresExhaustTheLaunchBudget(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.token = c.Token
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)

	limit := h.deps.Limits.LaunchFailures
	for n := 1; n <= limit; n++ {
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
			t.Fatalf("start task for checkout failure %d: %v", n, err)
		}
		loc := h.locator()
		h.must(RuntimeObservation{Observation: runtime.Observation{
			Locator: loc, Kind: runtime.Gone, At: h.clock.Now(),
			Cause: runtime.DeathCause{Kind: runtime.DeathMissingCheckout},
		}})
		h.wantBudgets(Budgets{LaunchFailures: n})
		if n < limit {
			h.wantState(StateQueued)
		}
	}
	h.wantState(StateExhausted)
	h.wantCalls("Spawn", limit)
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err == nil {
		t.Fatal("task start was accepted after the checkout failure budget was exhausted")
	}
	h.wantCalls("Spawn", limit)
}

// taskProcessHarness holds a queued task claim, and dies ends its process before its agent is ready.
func taskProcessHarness(t *testing.T) (h *harness, dies func(), told *[]RoleFailure) {
	t.Helper()
	h = newBareHarness(t)
	c := queuedClaim()
	h.token, told = c.Token, &[]RoleFailure{}
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	h.deps.RoleFailed = func(f RoleFailure) { *told = append(*told, f) }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	dies = func() {
		t.Helper()
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
			t.Fatalf("start the task's process: %v", err)
		}
		h.wantState(StateLaunching)
		h.observe(runtime.Gone)
	}
	return h, dies, told
}

func TestATaskProcessThatDiesBeforeItsAgentIsReadyIsAFailedStart(t *testing.T) {
	t.Parallel()
	h, dies, told := taskProcessHarness(t)
	limit := h.deps.Limits.LaunchFailures
	for n := 1; n <= limit; n++ {
		dies()
		h.wantBudgets(Budgets{LaunchFailures: n})
		if n < limit {
			h.wantState(StateQueued)
			h.restart()
		}
	}
	h.wantState(StateExhausted)
	if c := h.claim(); c.FailureCause != CauseDied {
		t.Errorf("the claim failed for %q, want %q", c.FailureCause, CauseDied)
	}
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err == nil {
		t.Error("the task's process starts again after its starts ran out")
	}
	h.wantCalls("Spawn", limit)
	h.clock.mu.Lock()
	slept := slices.Clone(h.clock.slept)
	h.clock.mu.Unlock()
	if len(slept) != limit-1 {
		t.Fatalf("the starts waited %v, want a wait before each but the first", slept)
	}
	for i, got := range slept {
		if step := testLaunchBackoff << i; got < step/2 || got > step {
			t.Errorf("wait %d is %v, want between %v and %v, also over a restart of the daemon", i+1, got, step/2, step)
		}
	}
	if len(*told) != limit {
		t.Fatalf("the record of failures got %+v, want one failed start for each of the %d launches", *told, limit)
	}
	for _, f := range *told {
		if f.Kind != RoleStartFailed || f.Cause != CauseDied || f.Detail == "" {
			t.Errorf("the record got %+v, want a failed start with the cause of the death", f)
		}
	}
}

func TestATaskProcessThatDiesAtOnceStartsThreeTimesInAMinuteAndNotFourTimesASecond(t *testing.T) {
	t.Parallel()
	h, _, _ := taskProcessHarness(t)
	starts := 0
	for passed := time.Duration(0); passed < time.Minute; passed += 250 * time.Millisecond {
		if h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil) == nil {
			starts++
			h.observe(runtime.Gone)
		}
	}
	if limit := h.deps.Limits.LaunchFailures; starts != limit {
		t.Errorf("a process that dies at once started %d times in a minute of tries, want %d", starts, limit)
	}
}

func TestAFinishedTurnStartsTheFailedStartsOfATaskProcessOver(t *testing.T) {
	t.Parallel()
	h, dies, _ := taskProcessHarness(t)
	limit := h.deps.Limits.LaunchFailures
	for range limit - 1 {
		dies()
	}
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
		t.Fatal(err)
	}
	h.reach(StateIdle)
	h.observe(runtime.Gone)
	h.wantState(StateQueued)
	h.wantBudgets(Budgets{})
	for n := 1; n <= limit; n++ {
		h.wantState(StateQueued)
		dies()
		h.wantBudgets(Budgets{LaunchFailures: n})
	}
	h.wantState(StateExhausted)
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

			h.wantState(StateExhausted)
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
	h.wantState(StateExhausted)
	h.wantCalls("Spawn", 0)
}

func TestALaunchThatItsPodFailedChargesNoAgentAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.OnSpawn = func(context.Context) error { return fmt.Errorf("wait for its role launcher: %w", runtime.ErrPodFailed) }

	h.must(RequestSpawn{Claim: testToken})
	for range h.deps.Limits.LaunchFailures {
		h.advance(testProbe)
	}

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", h.deps.Limits.LaunchFailures+1)
	if c := h.claim(); !strings.Contains(c.LastStartFailure, "wait for its role launcher") {
		t.Errorf("the claim records %q as its last start failure, want the pod's", c.LastStartFailure)
	}
	h.rt.OnSpawn = nil
	h.advance(testProbe)
	h.wantBudgets(Budgets{})
	if h.claim().Locator == nil {
		t.Error("the start in the pod that came back records no process")
	}
}

func TestATaskStartThatItsPodFailedChargesNoAgentAndStaysQueued(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.rt.OnSpawn = func(context.Context) error { return fmt.Errorf("wait for its role launcher: %w", runtime.ErrPodFailed) }

	for n := 0; n <= h.deps.Limits.LaunchFailures; n++ {
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); !errors.Is(err, runtime.ErrPodFailed) {
			t.Fatalf("start %d answered %v, want the failure of the pod", n, err)
		}
		h.wantState(StateQueued)
		h.wantBudgets(Budgets{})
	}
	if c := h.claim(); !strings.Contains(c.LastStartFailure, "wait for its role launcher") {
		t.Errorf("the claim records %q as its last start failure, want the pod's", c.LastStartFailure)
	}
	h.rt.OnSpawn = nil
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil || h.claim().Locator == nil {
		t.Errorf("the start in the pod that came back answered %v with the process %+v, want it to run", err, h.claim().Locator)
	}
}

func TestATaskStartWaitingForClusterRoomStaysQueuedWithoutCharging(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	const schedulerReason = "192 Insufficient cpu, 192 Insufficient memory"
	h.rt.OnSpawn = func(context.Context) error {
		return fmt.Errorf("pod is waiting for room in the cluster (%s): %w: %w", schedulerReason, ErrLaunchWaits, runtime.ErrTaskPodHeld)
	}

	for range h.deps.Limits.LaunchFailures + 1 {
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); !errors.Is(err, runtime.ErrTaskPodHeld) {
			t.Fatalf("task start = %v, want a held pod recheck", err)
		}
		h.wantState(StateQueued)
		h.wantBudgets(Budgets{})
	}
	if c := h.claim(); !strings.Contains(c.LastStartFailure, schedulerReason) {
		t.Fatalf("the claim records %q, want the scheduler's capacity wait", c.LastStartFailure)
	}

	h.rt.OnSpawn = nil
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil || h.claim().Locator == nil {
		t.Fatalf("task start after the pod schedules = %v with locator %v, want a launched process", err, h.claim().Locator)
	}
	h.wantBudgets(Budgets{})
}

func TestAnInfrastructureFailureChargesNoBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		kind       fault.Class
		want       ClaimState
		err        error
	}{
		{"capacity", "Unschedulable", fault.Transient, StateQueued, &fault.Error{
			Boundary: fault.KubernetesBoundary, Op: fault.LaunchWorker, Class: fault.Transient, Code: "Unschedulable", Err: errBoom}},
		{"launcher registration", "RegistrationTimeout", fault.Transient, StateQueued, &fault.Error{
			Boundary: fault.WorkerRuntimeBoundary, Op: fault.RegisterWorker, Class: fault.Transient, Code: "RegistrationTimeout", Err: errBoom}},
		{"Kubernetes unavailable", "ServiceUnavailable", fault.Transient, StateQueued, apierrors.NewServiceUnavailable("API server is not ready")},
		{"Kubernetes forbidden", "Forbidden", fault.Permanent, StateFailed, apierrors.NewForbidden(schema.GroupResource{Resource: "sandboxes"}, "worker", errBoom)},
		{"Kubernetes unauthorized", "Unauthorized", fault.Permanent, StateFailed, apierrors.NewUnauthorized("API server refused the daemon's login")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			c := queuedClaim()
			h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return c.Token == token, nil }
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.rt.OnSpawn = func(context.Context) error { return tc.err }
			attempts := 1
			if tc.kind == fault.Transient {
				attempts += h.deps.Limits.LaunchFailures
			}
			for range attempts {
				_ = h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil)
				h.wantState(tc.want)
				h.wantBudgets(Budgets{})
			}
			h.wantCalls("Spawn", attempts)
			observed := h.claim()
			if f := observed.InfrastructureFailure; f == nil || f.Code != tc.code || f.Class != tc.kind.String() {
				t.Fatalf("the recorded start returned %+v, want its class and code (%s, %s)", f, tc.kind, tc.code)
			}
		})
	}
	for _, outcome := range []runtime.ObservationKind{runtime.Alive, runtime.Gone} {
		t.Run("a started Sandbox agent is "+string(outcome)+" at the registration deadline", func(t *testing.T) {
			h := newHarness(t)
			h.rt.ScriptSpawn(inIssuePod(h.token, 1))
			h.launch()
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: outcome})
			h.advance(deadline)
			wantStops := 0
			if outcome == runtime.Alive {
				wantStops = 1
			}
			h.wantCalls("Stop", wantStops)
			h.wantBudgets(Budgets{LaunchFailures: 1})
			if f := h.store.load(h.token).InfrastructureFailure; f != nil {
				t.Fatalf("a started agent that failed to register was recorded as infrastructure: %+v", f)
			}
		})
	}
	t.Run("a resumed agent exits before registering", func(t *testing.T) {
		h := newBareHarness(t)
		c := queuedClaim()
		c.Session, c.SessionFile = session, sessionFile
		h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return c.Token == token, nil }
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
			t.Fatal(err)
		}
		h.wantCalls("Resume", 1)
		h.observe(runtime.Gone)
		h.wantBudgets(Budgets{LaunchFailures: 1})
		h.wantState(StateQueued)
	})
	for _, permanent := range []bool{false, true} {
		name, code, state, err := "temporary stop refusal", "ServiceUnavailable", StateReady,
			error(apierrors.NewServiceUnavailable("API server is not ready"))
		if permanent {
			name, code, state, err = "permanent stop refusal", "Forbidden", StateFailed,
				apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "worker", errBoom)
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.rt.FailStop(err)
			if got := h.m.StopReadyTaskProcess(h.ctx, h.claim()); !errors.Is(got, err) {
				t.Fatalf("stop returned %v; want the runtime refusal", got)
			}
			h.wantState(state)
			h.wantBudgets(Budgets{})
			c := h.claim()
			if c.Locator == nil || !c.ProcessEndedAt().IsZero() {
				t.Fatalf("a refused stop lost the process: %+v", c)
			}
			if f := c.InfrastructureFailure; f == nil || f.Code != code || f.Stage != fault.StopWorker {
				t.Fatalf("recorded failure: %+v; want a stop failure with code %s", f, code)
			}
			if !permanent {
				h.rt.FailStop(nil)
				if err := h.m.StopReadyTaskProcess(h.ctx, c); err != nil {
					t.Fatalf("the stop did not recover when the runtime recovered: %v", err)
				}
				h.wantState(StateQueued)
			} else {
				h.observe(runtime.Alive)
				if got := h.claim().UnconfirmedInfrastructureStop(); got == nil {
					t.Fatal("observing the live process settled its refused stop")
				}
				h.observe(runtime.Gone)
				if got := h.store.load(h.token); got.UnconfirmedInfrastructureStop() != nil || got.ProcessEndedAt().IsZero() {
					t.Fatalf("observing the exact process end did not settle its refused stop: %+v", got)
				}
				h.wantBudgets(Budgets{})
				h.wantState(StateFailed)
			}
		})
	}
}

type infrastructureScopeRuntime struct {
	*fake.Runtime
	proved *runtime.Locator
}

func (r infrastructureScopeRuntime) TaskScopeEnd(_ context.Context, loc runtime.Locator, generation uint64) (bool, error) {
	return r.proved.Sandbox != nil && loc.Incarnation == r.proved.Incarnation && generation == r.proved.Sandbox.Generation, nil
}

func TestTheSandboxStopWaitsForScopeEndNotJustChildExit(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	var proved runtime.Locator
	h.deps.Runtime = infrastructureScopeRuntime{Runtime: h.rt, proved: &proved}
	c := queuedClaim()
	h.start(c)
	h.rt.ScriptSpawn(inIssuePod(c.Token, 1))
	h.reach(StateReady)
	loc := h.locator()
	refusal := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "worker", errBoom)
	h.rt.FailStop(refusal)
	if err := h.m.StopReadyTaskProcess(h.ctx, h.claim()); !errors.Is(err, refusal) {
		t.Fatalf("stop returned %v, want the runtime refusal", err)
	}
	h.observe(runtime.Gone)
	if got := h.claim(); got.UnconfirmedInfrastructureStop() == nil || !got.ProcessEndedAt().IsZero() {
		t.Fatalf("child exit without scope proof settled the stop: %+v", got)
	}
	proved = loc
	h.observe(runtime.Gone)
	if got := h.claim(); got.UnconfirmedInfrastructureStop() != nil || got.ProcessEndedAt().IsZero() {
		t.Fatalf("the exact scope end did not settle the stop: %+v", got)
	}
	h.wantState(StateFailed)
	h.wantBudgets(Budgets{})
}

func TestAPreviousProcessStopFaultDoesNotChargeOrStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code      string
		err       error
		permanent bool
	}{
		{"ServiceUnavailable", apierrors.NewServiceUnavailable("API server is not ready"), false},
		{"Forbidden", apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "worker", errBoom), true},
	} {
		t.Run(tc.code, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			running := h.locator()
			h.rt.RefuseRunningPrevious = true
			h.rt.FailStop(tc.err)
			_ = h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: running, Kind: runtime.StaleAddress}})

			if stops := h.wantCalls("Stop", 1); stops[0].Locator != running {
				t.Fatalf("stop addressed %+v, want the previous process %+v", stops[0].Locator, running)
			}
			h.wantCalls("Resume", 0)
			h.wantBudgets(Budgets{})
			c := h.store.load(h.token)
			if f := c.InfrastructureFailure; f == nil || f.Stage != fault.StopWorker || f.Code != tc.code {
				t.Fatalf("previous stop fault = %+v, want stop/%s", f, tc.code)
			}
			h.rt.FailStop(nil)
			h.advance(fault.Backoff(0))
			if tc.permanent {
				h.wantState(StateFailed)
				h.wantCalls("Stop", 1)
				h.wantCalls("Resume", 0)
			} else {
				if stops := h.wantCalls("Stop", 2); stops[1].Locator != running {
					t.Fatalf("retry addressed %+v, want the same previous process %+v", stops[1].Locator, running)
				}
				h.wantCalls("Resume", 1)
				h.wantState(StateLaunching)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

func TestAPermanentInfrastructureFaultIsNotReportableUntilCommitted(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return c.Token == token, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	refusal := apierrors.NewForbidden(schema.GroupResource{Resource: "sandboxes"}, "worker", errBoom)
	h.rt.OnSpawn = func(context.Context) error {
		h.store.fail("PutClaim", errBoom)
		return refusal
	}
	err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil)
	if !errors.Is(err, refusal) {
		t.Fatalf("launch returned %v, want the runtime refusal", err)
	}
	if got := h.store.load(h.token); got.State == StateFailed || got.InfrastructureFailure != nil {
		t.Fatalf("failed write changed the stored claim: %+v", got)
	}
	if got := h.m.View().Claim.PermanentInfrastructureFailure(); got != nil {
		t.Fatalf("the uncommitted infrastructure failure became reportable: %+v", got)
	}
	h.store.fail("PutClaim", nil)
	h.advance(testProbe)
	got := h.m.View().Claim.PermanentInfrastructureFailure()
	if got == nil || got.Code != "Forbidden" {
		t.Fatalf("saved failure = %+v, want the permanent runtime refusal after the write retries", got)
	}
	h.wantCalls("Spawn", 1)
}

func TestAReplacementDoesNotReserveAGenerationWhileTheCurrentScopeIsUnknown(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	c.Generation = 9
	st := &storeWithUnknownScope{memStore: h.store, scope: runtime.ExecutionScope{
		Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
	}}
	h.deps.Store = st
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return c.Token == token, nil }
	if _, err := st.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("start with an unresolved locatorless scope = %v, want %v", err, ErrLaunchWaits)
	}
	if stored := st.load(c.Token); stored.Generation != c.Generation {
		t.Fatalf("the replacement stored generation %d while generation %d was still unknown", stored.Generation, c.Generation)
	}
	h.wantCalls("Spawn", 0)
}

type storeWithUnknownScope struct {
	*memStore
	scope runtime.ExecutionScope
}

func (s *storeWithUnknownScope) UnresolvedClaimScopes(_ context.Context, token claim.Token) ([]runtime.ExecutionScope, error) {
	if s.scope.Claim != token {
		return nil, nil
	}
	return []runtime.ExecutionScope{s.scope}, nil
}

func (s *storeWithUnknownScope) ReadExecutionScope(_ context.Context, token claim.Token, generation uint64) (runtime.ExecutionScope, bool, error) {
	return s.scope, s.scope.Claim == token && s.scope.Generation == generation, nil
}

func (*storeWithUnknownScope) RequestExecutionScopeStop(context.Context, runtime.ExecutionScope) error {
	return errors.New("unexpected request to stop a locatorless scope")
}

func (*storeWithUnknownScope) ResolveExecutionScope(context.Context, runtime.ExecutionScopeEnd) error {
	return errors.New("unexpected resolution of a locatorless scope")
}

func TestAnExactStopReceiptDoesNotNeedALauncherStateUpdate(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.start(c)
	const generation = 9
	loc := runtime.Locator{Claim: c.Token, Runtime: runtime.RuntimeSandbox, Incarnation: "pod:9",
		Sandbox: &runtime.SandboxLocator{Generation: generation}}
	rt := &receiptOnlyScopeRuntime{Runtime: h.rt}
	h.m.deps.Runtime = rt
	kind, err := h.m.askExactScopeStop(h.ctx, runtime.ExecutionScope{Claim: c.Token, Generation: generation, Locator: &loc})
	if err != nil || kind != runtime.ScopeEnded {
		t.Fatalf("exact Stop receipt without launcher state = %q, %v, want %q", kind, err, runtime.ScopeEnded)
	}
	if rt.stopped != generation || rt.loc.Incarnation != loc.Incarnation {
		t.Fatalf("stop addressed %d/%q, want %d/%q", rt.stopped, rt.loc.Incarnation, generation, loc.Incarnation)
	}
}

type receiptOnlyScopeRuntime struct {
	*fake.Runtime
	loc     runtime.Locator
	stopped uint64
}

func (r *receiptOnlyScopeRuntime) StopTaskScope(_ context.Context, loc runtime.Locator, generation uint64) error {
	r.loc, r.stopped = loc, generation
	return nil
}

func (*receiptOnlyScopeRuntime) ExecutionScopeEnd(context.Context, runtime.Locator, uint64) (runtime.ExecutionScopeEndKind, error) {
	return "", nil
}

func TestAnImportedTaskDoesNotReopenAPermanentInfrastructureFailure(t *testing.T) {
	t.Parallel()
	for _, permanent := range []bool{false, true} {
		h := newBareHarness(t)
		c := queuedClaim()
		c.Generation, c.State, c.Session, c.SessionFile = 7, StateFailed, session, sessionFile
		c.FailureCause, c.FailedAt = CauseLaunchRefused, h.clock.Now()
		if permanent {
			c.InfrastructureFailure = &InfrastructureFailure{ID: "permanent", Stage: fault.LaunchWorker,
				Boundary: fault.KubernetesBoundary, Class: "permanent", Code: "Forbidden", Cause: CauseLaunchRefused, At: c.FailedAt}
		}
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(h.store.load(c.Token))
		resumed, err := h.m.ResumeImportedFailedTaskClaim(h.ctx, c.Generation, func(context.Context) (bool, error) {
			return true, nil
		})
		if err != nil || resumed == permanent {
			t.Fatalf("import over previous failure (permanent=%t): resumed=%t, err=%v", permanent, resumed, err)
		}
	}
}

func TestADeferredStopRetriesTheSameProcessAfterRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	prior := h.locator()
	refusal := apierrors.NewServiceUnavailable("API server is not ready")
	h.rt.FailStop(refusal)
	h.m.mu.Lock()
	err := h.m.endClaim(h.ctx, StateFailed, CauseUnrecorded, "the claim has failed")
	h.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	if calls := h.wantCalls("Stop", 1); calls[0].Locator != prior {
		t.Fatalf("stop addressed %+v, want %+v", calls[0].Locator, prior)
	}
	if stop := h.store.load(h.token).UnconfirmedInfrastructureStop(); stop == nil || *stop != prior {
		t.Fatalf("persisted stop debt = %+v, want %+v", stop, prior)
	}
	h.rt.FailStop(errBoom)
	h.advance(fault.Backoff(0))
	if calls := h.wantCalls("Stop", 2); calls[1].Locator != prior {
		t.Fatalf("the temporary stop retry addressed %+v, want %+v", calls[1].Locator, prior)
	}
	if stop := h.store.load(h.token).UnconfirmedInfrastructureStop(); stop == nil || *stop != prior {
		t.Fatalf("a second unclassified refusal lost the persistent stop for %+v: %+v", prior, stop)
	}
	h.restart()
	h.rt.FailStop(nil)
	h.advance(fault.Backoff(0))
	if calls := h.wantCalls("Stop", 3); calls[2].Locator != prior {
		t.Fatalf("stop after restart addressed %+v, want %+v", calls[2].Locator, prior)
	}
	if stop := h.store.load(h.token).UnconfirmedInfrastructureStop(); stop != nil {
		t.Fatalf("the stopped process is still owed: %+v", stop)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Resume", 0)
}

func TestATaskProcessThatEndsWithItsFrozenPodBeforeItsAgentIsReadyIsChargedNothing(t *testing.T) {
	t.Parallel()
	h, dies, told := taskProcessHarness(t)
	for n := 0; n <= h.deps.Limits.LaunchFailures; n++ {
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
			t.Fatalf("start the task's process: %v", err)
		}
		h.wantState(StateLaunching)
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Cause: runtime.DeathCause{Kind: runtime.DeathPodFroze}}})
		h.wantState(StateQueued)
		h.wantBudgets(Budgets{})
	}
	if len(*told) != 0 {
		t.Errorf("the record of failures got %+v, want nothing for the agent", *told)
	}
	dies()
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestTheAgentsOfAFrozenPodAreChargedNothingAndGoOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the unfinished task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.relaunched()
	want := Budgets{Deaths: 1}
	h.wantBudgets(want)
	for n := 1; n <= 2*h.deps.Limits.LaunchFailures; n++ {
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Cause: runtime.DeathCause{Kind: runtime.DeathPodFroze}}})
		h.wantBudgets(want)
		if h.claim().Locator == nil {
			t.Fatalf("after frozen pod %d the claim stands %s with no process, want it relaunched", n, h.claim().State)
		}
	}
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

func TestALaunchSpecDeadlineDoesNotCountAsAnInfrastructureFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = fmt.Errorf("read the launch spec: %w: %w", ErrLaunchWaits, context.DeadlineExceeded)

	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("spawn whose spec waits = %v, want the spec's wait", err)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", 0)
	if failure := h.claim().InfrastructureFailure; failure != nil {
		t.Fatalf("a spec read recorded a runtime fault: %+v", failure)
	}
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

func TestPromptFailuresRetireAndRelaunchThenExhaust(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	retiring := h.locator()
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 2})
	h.wantPrompts(3)

	h.advance(testRPC)

	if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != retiring {
		t.Errorf("suspended %+v, want the pane that took the prompts", suspend.Locator)
	}
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != retiring || resume.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("relaunched %+v after %+v, want the same session after the retired pane", resume.Spec, resume.Previous)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if queued := h.pending(); queued.Task != "the task" || !queued.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task still queued", queued)
	}

	h.relaunched()
	sent := h.wantPrompts(4)[3]
	if sent.DeliveryID != h.pending().ID {
		t.Errorf("sent %+v after the relaunch, want the queued delivery", sent)
	}
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)

	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{PromptFailures: 3, PromptRetires: 2})
	h.wantCalls("Stop", 2)
	h.wantCalls("Resume", 1)
	if h.pending().Task != "the task" {
		t.Errorf("pending %+v, want the undelivered task kept on the exhausted claim", h.pending())
	}
}

func TestASuspendThatFailsAtThePromptLimitChargesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailStop(errBoom)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)

	h.advance(testRPC)

	h.wantCalls("Stop", 1)
	h.wantBudgets(Budgets{PromptFailures: 2})
	h.wantState(StateReady)
	if lines := h.logs.lines("stop"); len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), errBoom.Error()) {
		t.Errorf("logged %v, want the failed stop named", lines)
	}
	h.observe(runtime.Alive)
	h.wantPrompts(4)

	h.rt.FailStop(nil)
	h.advance(testRPC)
	h.wantCalls("Stop", 2)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.wantState(StateLaunching)
}

func TestAStartedTurnResetsBothPromptBudgets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	for range 2 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	h.advance(testRPC)
	h.relaunched()
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})

	h.must(StreamTurnStart{Claim: testToken})

	h.wantBudgets(Budgets{})
	if got := h.store.load(testToken).Budgets; got != (Budgets{}) {
		t.Errorf("stored budgets %+v, want the reset persisted", got)
	}
}

func TestAnAnswerEndsTheRunOfSilentPromptFailures(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 2})

	h.conn.RefusePrompt("the model provider refused the request")
	h.observe(runtime.Alive)

	h.wantBudgets(Budgets{})
	h.wantCalls("Stop", 0)
	h.wantState(StateReady)

	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 2})
	h.wantCalls("Stop", 0)

	h.advance(testRPC)

	h.wantCalls("Stop", 1)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.wantState(StateLaunching)

	h.relaunched()
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})
	h.conn.RefusePrompt("the model provider refused the request")
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptRetires: 1})

	h.conn.FailPrompt(nil)
	for range 2 {
		h.observe(runtime.Alive)
		h.advance(testRPC)
	}
	h.wantBudgets(Budgets{PromptFailures: 2, PromptRetires: 1})
	h.wantCalls("Stop", 1)
	h.observe(runtime.Alive)
	h.advance(testRPC)

	h.wantCalls("Stop", 2)
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{PromptFailures: 3, PromptRetires: 2})
	h.wantState(StateExhausted)
}

func TestATurnOfTheAgentsOwnResetsTheRetirementCount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	for range 2 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.conn.RefusePrompt("the model provider refused the request")
	h.relaunched()
	h.wantBudgets(Budgets{PromptRetires: 1})

	h.must(StreamTurnStart{Claim: testToken})

	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task unconfirmed by a turn of the agent's own", p)
	}
	h.wantBudgets(Budgets{})
	if got := h.store.load(testToken).Budgets; got != (Budgets{}) {
		t.Errorf("stored budgets %+v, want the reset persisted", got)
	}
}

func TestEveryAnswerEndsTheRunOfSilentPromptFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(h *harness, first string)
	}{
		{name: "the agent refuses the re-send", answer: func(h *harness, _ string) {
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
			h.observe(runtime.Alive)
		}},
		{name: "the agent refuses the re-send with no code", answer: func(h *harness, _ string) {
			h.conn.RefusePrompt("the model provider refused the request")
			h.observe(runtime.Alive)
		}},
		{name: "the agent refuses the re-send busy", answer: func(h *harness, _ string) {
			h.conn.FailPrompt(busyRefusal())
			h.observe(runtime.Alive)
		}},
		{name: "the agent refuses the acknowledged re-send with no turn of its own", answer: func(h *harness, _ string) {
			h.observe(runtime.Alive)
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: "No API key found for anthropic.",
				Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the agent refuses the acknowledged re-send busy", answer: func(h *harness, _ string) {
			h.observe(runtime.Alive)
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the shim replays the agent's refusal of the acknowledged re-send", answer: func(h *harness, _ string) {
			h.observe(runtime.Alive)
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: "No API key found for anthropic.",
				Outcome: runtime.OutcomePromptRefused, Replayed: true, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the shim replays the agent's busy refusal of the acknowledged re-send", answer: func(h *harness, _ string) {
			h.observe(runtime.Alive)
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the agent refuses a re-send after its send's wait ran out", answer: func(h *harness, _ string) {
			h.conn.FailPrompt(unansweredFrame)
			h.observe(runtime.Alive)
			h.conn.FailPrompt(nil)
			prompts := h.prompts()
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: "the model provider refused the request",
				Outcome: runtime.OutcomePromptRefused, Unanswered: true, SendID: prompts[len(prompts)-1].SendID})
		}},
		{name: "Oh My Pi runs no turn for the re-send", answer: func(h *harness, _ string) {
			h.observe(runtime.Alive)
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, AgentInvoked: false, Error: "the command ran locally",
				Outcome: runtime.OutcomeNoTurnRun})
		}},
		{name: "Oh My Pi runs no turn for the re-send, busy", answer: func(h *harness, _ string) {
			h.observe(runtime.Alive)
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, AgentInvoked: false, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy})
		}},
		{name: "a late answer to the prompt whose wait ran out", answer: func(h *harness, first string) {
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: false, Error: "the command ran locally",
				Outcome: runtime.OutcomeNoTurnRun})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
			first := h.wantPrompts(1)[0].DeliveryID
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.wantBudgets(Budgets{PromptFailures: 2})

			tc.answer(h, first)

			h.wantBudgets(Budgets{})
			if stored := h.store.load(testToken).Budgets; stored != (Budgets{}) {
				t.Errorf("stored budgets %+v, want the end of the run persisted", stored)
			}
			h.wantCalls("Stop", 0)
		})
	}
	for _, o := range append(runtime.Outcomes(), unknownOutcome) {
		name, want := fmt.Sprintf("a send refused as %q, which is no answer, leaves the run as it stood and charges nothing", o), Budgets{PromptFailures: 2}
		if agentAnswered(o) {
			name, want = fmt.Sprintf("a send refused as %q is an answer: it ends the run and charges nothing", o), Budgets{}
		}
		t.Run(name, func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.wantBudgets(Budgets{PromptFailures: 2})

			h.conn.FailPrompt(outcomeRefusal(o))
			h.observe(runtime.Alive)

			h.wantBudgets(want)
			if p := h.pending(); !p.ConfirmedAt.IsZero() {
				t.Fatalf("after the refused send the task is %+v, want it still owed", p)
			}
			h.wantCalls("Stop", 0)
		})
	}
}

func TestEveryLimitAndTimeoutIsAConstructorParameter(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.deps.Limits = Limits{LaunchFailures: 1, PromptFailures: 1, PromptRetires: 1}
	h.deps.Timeouts = Timeouts{Boot: 7 * testBoot, RegistrationIntervals: 1, RPC: 2 * testRPC, Probe: testProbe, Stop: testStop, LaunchBackoff: testLaunchBackoff}
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})

	h.advance(testRPC)
	h.wantBudgets(Budgets{})
	h.advance(testRPC)

	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})
	h.wantCalls("Stop", 1)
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
	runOut := func(h *harness) {
		for range 3 {
			h.observe(runtime.Gone)
		}
	}
	conflict := func(h *harness) {
		h.observe(runtime.Gone)
		h.observe(runtime.Gone)
		h.must(SessionConflict{Claim: h.token, Reason: conflictReason})
	}
	for _, tc := range []struct {
		name  string
		claim Claim
		end   func(*harness)
		ends  ClaimState
		retry Event
	}{
		{"the architect's retry of a worker", queuedClaim(), runOut, StateExhausted, RequestRetry{Claim: testToken}},
		{"the operator's retry of an architect", rootClaim(), conflict, StateFailed, RequestAskedRetry{Claim: rootToken, By: AskedByOperator}},
		{"the operator's retry of a phase worker", queuedClaim(), runOut, StateExhausted, RequestAskedRetry{Claim: testToken, By: AskedByOperator}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.claim)
			h.reach(StateReady)
			tc.end(h)
			h.wantState(tc.ends)
			if h.budgets() == (Budgets{}) {
				t.Fatal("control: the ended claim spent no budget, so a retry's fresh budgets prove nothing")
			}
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
			h.wantState(StateExhausted)
			h.advance(time.Hour)
			before, calls, puts := h.claim(), len(h.rt.Calls()), len(h.store.history())

			err := h.handle(RequestAskedRetry{Claim: tc.claim.Token, By: AskedByOperator})

			var refused *RefusedError
			if !errors.As(err, &refused) || !errors.Is(err, ErrRetryNotTheController) || refused.State != StateExhausted ||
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
		h.wantState(StateQueued)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("exhausted with its suspension refused", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailStop(errBoom)
		h.observe(runtime.Gone)
		h.observe(runtime.Gone)
		last := h.locator()
		h.observe(runtime.Gone)
		h.wantState(StateExhausted)
		h.advance(time.Hour)
		resumes, stops := len(h.calls("Resume")), len(h.calls("Stop"))
		if err := h.handle(RequestRetry{Claim: testToken}); !errors.Is(err, errBoom) {
			t.Fatalf("retry returned %v, want the runtime's stop refusal", err)
		}
		if stop := h.wantCalls("Stop", stops+1)[stops]; stop.Locator != last {
			t.Fatalf("retry stopped %+v, want the last process %+v", stop.Locator, last)
		}
		h.wantCalls("Resume", resumes)
		if err := h.fireNow(TimerRelaunch); !errors.Is(err, errBoom) {
			t.Fatalf("scheduled retry returned %v, want the runtime's stop refusal", err)
		}
		if stop := h.wantCalls("Stop", stops+2)[stops+1]; stop.Locator != last {
			t.Fatalf("scheduled retry stopped %+v, want the last process %+v", stop.Locator, last)
		}
		h.wantCalls("Resume", resumes)
		h.wantBudgets(Budgets{})

		h.rt.FailStop(nil)
		if err := h.fireNow(TimerRelaunch); err != nil {
			t.Fatalf("retry after the confirmed stop: %v", err)
		}
		if stop := h.wantCalls("Stop", stops+3)[stops+2]; stop.Locator != last {
			t.Fatalf("the confirmed stop addressed %+v, want the last process %+v", stop.Locator, last)
		}
		resume := h.wantCalls("Resume", resumes+1)[resumes]
		if resume.Previous == nil || *resume.Previous != last {
			t.Errorf("retry resumed waiting out %+v, want the process the claim last ran %+v", resume.Previous, last)
		}
		h.wantBudgets(Budgets{})
	})
	t.Run("exhausted when prompt retirements ran out", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		for range 2 {
			h.advance(testRPC)
			h.observe(runtime.Alive)
		}
		h.advance(testRPC)
		h.relaunched()
		last := h.locator()
		for range 2 {
			h.advance(testRPC)
			h.observe(runtime.Alive)
		}
		h.advance(testRPC)
		h.wantState(StateExhausted)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("exhausted when a registration deadline spent the launches", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.observe(runtime.Gone)
		h.advance(deadline)
		last := h.locator()
		h.advance(deadline)
		h.wantState(StateExhausted)
		wantRetryWaitsOut(t, h, last)
	})
}
