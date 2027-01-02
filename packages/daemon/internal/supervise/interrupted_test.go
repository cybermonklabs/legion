package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestATaskInterruptedByADeathIsResentToTheRelaunchedAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	task := h.wantPrompts(1)[0].DeliveryID

	for death := 1; death <= 2; death++ {
		h.observe(runtime.Gone)
		h.relaunched()

		prompts := h.wantPrompts(1 + death)
		resent := prompts[death]
		if resent.DeliveryID != task {
			t.Fatalf("death %d: the task was re-sent as %s, want its own id %s", death, resent.DeliveryID, task)
		}
		if want := interruptedTask(h.claim().EndedWork.Cause) + "implement the plan"; resent.Message != want {
			t.Fatalf("death %d: re-sent %q, want %q", death, resent.Message, want)
		}
		if p := h.pending(); !p.ConfirmedAt.IsZero() || p.ID != resent.DeliveryID {
			t.Fatalf("death %d: pending %+v, want the re-sent task, unconfirmed until its turn starts", death, p)
		}
		stored := h.store.load(testToken)
		if stored.ServingGeneration != 0 || stored.Pending == nil {
			t.Fatalf("death %d: stored claim serving run %d with pending %+v, want no run served and the task kept",
				death, stored.ServingGeneration, stored.Pending)
		}
		if p := stored.Pending; p.Task != "implement the plan" || !p.Interrupted {
			t.Fatalf("death %d: stored task %q interrupted=%v, want the workflow's text marked interrupted", death, p.Task, p.Interrupted)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if stored := h.store.load(testToken); stored.ServingGeneration != 5 || stored.Pending != nil {
		t.Fatalf("stored claim serving run %d with pending %+v, want run 5 served once the re-sent turn ended",
			stored.ServingGeneration, stored.Pending)
	}
}

func TestAnInterruptedTasksNoteIsTheEndThatCutItsLastTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})

	h.must(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), OutOfMemory: true,
	}})
	h.relaunched()
	if want := interruptedTask(endDied(runtime.Observation{Kind: runtime.Gone})) + outOfMemoryTask + "implement the plan"; h.wantPrompts(2)[1].Message != want {
		t.Fatalf("after the out-of-memory end the task was re-sent as %q, want %q", h.wantPrompts(2)[1].Message, want)
	}
	if p := h.store.load(testToken).Pending; p == nil || !p.OutOfMemory {
		t.Fatalf("stored task %+v, want the out-of-memory mark kept for the relaunch", p)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	h.observe(runtime.Gone)
	h.relaunched()
	if want := interruptedTask(endDied(runtime.Observation{Kind: runtime.Gone})) + "implement the plan"; h.wantPrompts(3)[2].Message != want {
		t.Fatalf("after the ordinary end the task was re-sent as %q, want %q: the note describes no end of this turn",
			h.wantPrompts(3)[2].Message, want)
	}
	if p := h.store.load(testToken).Pending; p == nil || p.OutOfMemory {
		t.Fatalf("stored task %+v, want the out-of-memory mark taken back", p)
	}
}

func TestAnInterruptedTaskKeepsItsReadMarkUntilTheResend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	if p := h.pending(); p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the death = %+v, want it unconfirmed with its read mark kept", p)
	}
	if run := h.claim().ServingRun(); run != 5 {
		t.Fatalf("ServingRun() = %d after the death, want 5", run)
	}
}

func TestATaskNotYetBegunWhenTheProcessDiedIsResentAsItWas(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.wantPrompts(1)

	h.observe(runtime.Gone)
	h.relaunched()

	if resent := h.wantPrompts(2)[1]; resent.Message != "implement the plan" {
		t.Fatalf("re-sent %q, want the task as it was", resent.Message)
	}
}

func TestARefusalOfTheResentTaskIsJudgedAgainstItsOwnAcknowledgement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.relaunched()
	resent := h.wantPrompts(2)[1].DeliveryID

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: resent, Error: "the model provider refused the request"})

	// The death's relaunch charged a launch failure, which ready keeps within the hour.
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	if p := h.pending(); p.ID != resent || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the refusal = %+v, want the task %s kept unread and unconfirmed under its id", p, resent)
	}
}

func TestAnInterruptedTaskWhoseWriteFailedIsTakenBackAtTheNextDeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})

	h.store.fail("PutDelivery", errBoom)
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the death reported success with the delivery write failing")
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() || p.Interrupted {
		t.Fatalf("pending after the failed write = %+v, want it as it was: confirmed, not taken back", p)
	}
	h.store.fail("PutDelivery", nil)
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.restart()

	stored := h.store.load(testToken)
	if p := stored.Pending; p == nil || !p.ConfirmedAt.IsZero() || !p.Interrupted || stored.ServingGeneration != 0 {
		t.Fatalf("after the restart: pending %+v serving run %d, want the task kept, unconfirmed and interrupted, no run served",
			stored.Pending, stored.ServingGeneration)
	}
}
