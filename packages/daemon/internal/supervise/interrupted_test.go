package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestATaskInterruptedByADeathIsResentToTheRelaunchedAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})

	for death := 1; death <= 2; death++ {
		h.observe(runtime.Gone)
		h.relaunched()

		stored := h.store.load(testToken)
		if stored.ServingGeneration != 0 {
			t.Fatalf("death %d: stored claim serving run %d with pending, want no run served and the task kept",
				death, stored.ServingGeneration)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if stored := h.store.load(testToken); stored.ServingGeneration != 5 {
		t.Fatalf("stored claim serving run %d with pending, want run 5 served once the re-sent turn ended",
			stored.ServingGeneration)
	}
}

func TestAnInterruptedTasksNoteIsTheEndThatCutItsLastTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})

	h.must(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), OutOfMemory: true,
	}})
	h.relaunched()

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	h.observe(runtime.Gone)
	h.relaunched()
}

func TestAnInterruptedTaskKeepsItsReadMarkUntilTheResend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	if run := h.claim().ServingRun(); run != 5 {
		t.Fatalf("ServingRun() = %d after the death, want 5", run)
	}
}

func TestATaskNotYetBegunWhenTheProcessDiedIsResentAsItWas(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.observe(runtime.Gone)
	h.relaunched()

}

func TestARefusalOfTheResentTaskIsJudgedAgainstItsOwnAcknowledgement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.relaunched()

	h.wantBudgets(Budgets{Deaths: 1})
}

func TestAnInterruptedTaskWhoseWriteFailedIsTakenBackAtTheNextDeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})

	h.store.fail("PutDelivery", errBoom)
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the death reported success with the delivery write failing")
	}
	h.store.fail("PutDelivery", nil)
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.restart()

	_ = h.store.load(testToken)
}
