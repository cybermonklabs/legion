package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)

	h.observe(runtime.Gone)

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
	if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != dead {
		t.Errorf("suspended %+v, want the process the claim failed on %+v", suspends[0].Locator, dead)
	}
	h.wantCalls("Release", 0)
}

func TestAFailedClaimWhoseSuspendFailsStillFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailStop(errBoom)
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
	h.wantCalls("Stop", 0)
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

func TestPromptFailuresRetireAndRelaunchThenFail(t *testing.T) {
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

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{PromptFailures: 3, PromptRetires: 2})
	h.wantCalls("Stop", 2)
	h.wantCalls("Resume", 1)
	if h.pending().Task != "the task" {
		t.Errorf("pending %+v, want the undelivered task kept on the failed claim", h.pending())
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
	h.wantState(StateFailed)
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

	h.wantState(StateFailed)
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

func failBySessionConflict(h *harness) {
	h.t.Helper()
	h.must(SessionConflict{Claim: h.token, Reason: conflictReason})
	h.wantState(StateFailed)
}

func failChargedBySessionConflict(h *harness) {
	h.t.Helper()
	h.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod was never scheduled")})
	_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
	failBySessionConflict(h)
}

func dieThrice(h *harness) {
	h.t.Helper()
	for range 3 {
		h.observe(runtime.Gone)
	}
	h.wantState(StateFailed)
}

func TestRetryRelaunchesAFailedClaimOnItsSessionWithFreshBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim Claim
		fail  func(*harness)
		retry Event
	}{
		{"the architect's retry of a worker", queuedClaim(), dieThrice, RequestRetry{Claim: testToken}},
		{"the operator's retry of an architect", rootClaim(), failChargedBySessionConflict, RequestAskedRetry{Claim: rootToken, By: AskedByOperator}},
		{"the operator's retry of a phase worker", queuedClaim(), dieThrice, RequestAskedRetry{Claim: testToken, By: AskedByOperator}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.claim)
			h.reach(StateReady)
			tc.fail(h)
			if spent := h.claim().Budgets; spent == (Budgets{}) {
				t.Fatalf("the failed claim spent no budget, want some: the retry's fresh budgets would prove nothing")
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
			h.wantState(StateFailed)
			h.advance(time.Hour)
			before, calls, puts := h.claim(), len(h.rt.Calls()), len(h.store.history())

			err := h.handle(RequestAskedRetry{Claim: tc.claim.Token, By: AskedByOperator})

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
		h.wantState(StateQueued)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed with its suspension refused", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailStop(errBoom)
		h.observe(runtime.Gone)
		h.observe(runtime.Gone)
		last := h.locator()
		h.observe(runtime.Gone)
		h.wantState(StateFailed)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed when prompt retirements ran out", func(t *testing.T) {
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

func TestAnArchitectOutlastsTheBudgetsAWorkerFailsAt(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	t.Run("deaths with work outstanding", func(t *testing.T) {
		h := newHarnessOf(t, rootClaim())
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		h.must(StreamTurnStart{Claim: h.token})
		for death := 1; death < limits.LaunchFailures; death++ {
			h.observe(runtime.Gone)
			h.relaunched()
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)
		}
		resumed := len(h.calls("Resume"))

		h.observe(runtime.Gone)
		h.advance(time.Hour)

		h.wantState(StateLaunching)
		if deaths := h.budgets().Deaths; deaths != limits.LaunchFailures {
			t.Fatalf("the architect counts %d deaths, want the %d it died", deaths, limits.LaunchFailures)
		}
		if stored := h.store.load(h.token); stored.State == StateFailed || stored.Pending == nil {
			t.Fatalf("stored architect %s with pending %+v, want it launched again with its task kept", stored.State, stored.Pending)
		}
		if again := len(h.calls("Resume")); again <= resumed {
			t.Fatalf("the architect was launched %d times after its last death, want it launched again", again-resumed)
		}
	})
	t.Run("prompt retirements", func(t *testing.T) {
		h := newHarnessOf(t, rootClaim())
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		for retire := 1; retire <= limits.PromptRetires; retire++ {
			if retire > 1 {
				h.relaunched()
			}
			for prompt := 1; prompt < limits.PromptFailures; prompt++ {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.advance(testRPC)
			h.wantState(StateLaunching)
		}

		h.wantBudgets(Budgets{PromptRetires: limits.PromptRetires})
		h.wantCalls("Stop", limits.PromptRetires)
		h.wantCalls("Resume", limits.PromptRetires)
		if h.pending().Task != "the task" {
			t.Errorf("pending %+v, want the task kept for the relaunched architect", h.pending())
		}
	})
}

func writtenFailures(h *harness) []RoleFailure {
	h.t.Helper()
	var written []RoleFailure
	for _, c := range h.store.history() {
		for _, f := range c.Failures {
			if !slices.ContainsFunc(written, func(w RoleFailure) bool { return w.ID() == f.ID() }) {
				written = append(written, f)
			}
		}
	}
	return written
}

func TestEachFailedOrUnproductiveEndReachesAClaimWriteWithTheSessionThatEnded(t *testing.T) {
	t.Parallel()
	t.Run("a failed start, then a death", func(t *testing.T) {
		h := newHarness(t)
		h.rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("the pod was never scheduled")})
		_ = h.handle(RequestSpawn{Claim: testToken})
		h.reach(StateReady)
		h.observe(runtime.Gone)
		got := writtenFailures(h)
		if len(got) != 2 || got[0].Kind != RoleFailedToStart || !strings.Contains(got[0].Cause, "never scheduled") ||
			got[1].Kind != RoleDied || got[1].Session != session || got[1].Claim != testToken || got[1].Role != queuedClaim().Role {
			t.Fatalf("the claim's writes carried failures %+v, want the failed start and then the death in session %s: "+
				"R50, Dispatch records failed or unproductive exits", got, session)
		}
	})
	for _, tc := range []struct {
		name    string
		c       Claim
		awaits  bool
		records bool
	}{
		{"an architect's exit with no request, ask or wait open", rootClaim(), false, true},
		{"an architect's exit with a request, ask or wait open", rootClaim(), true, false},
		{"a worker's own exit", queuedClaim(), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.c)
			h.m.deps.ExitAwaits = func(context.Context, Claim) (bool, error) { return tc.awaits, nil }
			h.reach(StateIdle)
			h.must(RequestExit{Claim: tc.c.Token, Generation: h.generation(), Session: session, Reason: "the agent ended its session"})
			got := writtenFailures(h)
			recorded := len(got) == 1 && got[0].Kind == RoleExitedIdle && got[0].Session == session
			if recorded != tc.records || (!tc.records && len(got) != 0) {
				t.Fatalf("the exit's writes carried failures %+v, want a failure of kind exit: %t (v-engine-derived-architect: an unproductive "+
					"exit records a failure; v-engine-session-machine: a voluntary end is no failed launch)", got, tc.records)
			}
		})
	}
	t.Run("a prompt retirement", func(t *testing.T) {
		h := newHarnessOf(t, rootClaim())
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		for prompt := 1; prompt < testLimits().PromptFailures; prompt++ {
			h.advance(testRPC)
			h.observe(runtime.Alive)
		}
		h.advance(testRPC)
		h.wantState(StateLaunching)
		if got := writtenFailures(h); len(got) != 1 || got[0].Kind != RoleRetired || got[0].Session != session {
			t.Fatalf("the retirement's writes carried failures %+v, want one of kind retired in session %s: R50", got, session)
		}
	})
	t.Run("a provider error that cannot clear", func(t *testing.T) {
		h := workingClaim(t)
		h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
		h.wantState(StateFailed)
		got := writtenFailures(h)
		if len(got) != 1 || got[0].Kind != RoleProviderFailed || got[0].Session != session || !strings.Contains(got[0].Cause, "HTTP 400") {
			t.Fatalf("the provider-error end's writes carried failures %+v, want one of kind provider_error in session %s naming HTTP 400: R50", got, session)
		}
	})
}

func TestAnArchitectThatReachesTheLimitAWorkerFailsAtIsHandedOnOncePerCrossing(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	for _, tc := range []struct {
		name string
		c    Claim
		want []string
	}{
		{"a child's architect", subArchitectClaim(), []string{fmt.Sprintf("%s after %d", CauseLaunchRefused, limit)}},
		{"a worker", queuedClaim(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.c)
			var handed []string
			h.m.deps.ArchitectRetrying = func(c Claim, cause FailureCause, detail string) {
				handed = append(handed, fmt.Sprintf("%s after %d", cause, c.Budgets.LaunchFailures))
				if !strings.Contains(detail, "launch failures reached") {
					t.Errorf("the architect was handed on with %q, want the budget it reached named", detail)
				}
			}
			failures := make([]fake.SpawnResult, limit+1)
			for i := range failures {
				failures[i] = fake.SpawnResult{Err: errBoom}
			}
			h.rt.ScriptSpawn(failures...)
			_ = h.handle(RequestSpawn{Claim: tc.c.Token})
			h.advance(time.Hour)
			if !slices.Equal(handed, tc.want) {
				t.Fatalf("after %d failed launches the claim was handed on %q, want %q: R62, repeated child architect failure goes to its "+
					"current parent, once each time it reaches the limit, and a worker fails instead", limit+1, handed, tc.want)
			}
		})
	}
}

func TestAStopInTheHourAnArchitectWaitsOutAfterItsFailedLaunchesEndsItsLaunches(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name    string
		request func(*harness) Event
	}{
		{"the workflow's end of its session", func(h *harness) Event { return RequestEnd{Claim: h.token, CutsTurn: true} }},
		{"the daemon's stop", func(h *harness) Event { return RequestStop{Claim: h.token, By: AskedByDaemon} }},
		{"the operator's stop", func(h *harness) Event { return RequestStop{Claim: h.token, By: AskedByOperator, Asked: true} }},
		{"the operator's close of its tree", func(h *harness) Event { return RequestOperatorClose{Claim: h.token} }},
		{"the close of its tree", func(h *harness) Event { return RequestTreeClose{Claim: h.token} }},
		{"the close of its issue", func(h *harness) Event { return RequestIssueClose{Claim: h.token} }},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			limit := testLimits().LaunchFailures
			failed := make([]fake.SpawnResult, limit)
			for i := range failed {
				failed[i] = fake.SpawnResult{Err: errors.New("the pod was never scheduled")}
			}
			h.rt.ScriptSpawn(failed...)
			_ = h.handle(RequestSpawn{Claim: h.token})
			for step := 0; step < 30 && len(h.calls("Spawn")) < limit; step++ {
				h.advance(time.Minute)
			}
			if c := h.claim(); c.State != StateLaunching || c.FailureCause != "" || c.Budgets.LaunchFailures != limit {
				t.Fatalf("premise: the architect is %s (%q) with %d failed launches, want it launching, waiting out the hour after %d: "+
					"R49, architects do not exhaust while the issue runs", c.State, c.FailureCause, c.Budgets.LaunchFailures, limit)
			}

			h.must(stop.request(h))

			h.wantState(StateQueued)
			h.advance(2 * time.Hour)
			h.wantCalls("Spawn", limit)
			h.wantCalls("Resume", 0)
			h.wantState(StateQueued)
		})
	}
}
