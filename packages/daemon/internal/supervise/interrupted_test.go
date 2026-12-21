package supervise

// A worker whose process dies in a turn of its task is relaunched as the same session, and Oh My Pi
// does not continue an interrupted turn on resume, so the task goes back to waiting for the
// relaunched agent (interrupted). These tests pin what that take-back keeps, what it changes, and
// what a write that fails leaves behind.

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A worker whose process dies mid-turn is relaunched as the same session, and Oh My Pi does not
// continue an interrupted turn on resume. So the task goes back to waiting: untaken, under its id,
// and published again when the relaunched agent is ready, under a key of its own named by the
// message the dead turn took (renewPublishKey), since the resumed session holds that message
// already; behind the one sentence that says its turn was interrupted — once, however often that
// happens, and never written into the task text, which stays the workflow's. The task is not
// retired and its run is not marked served until a turn that took it ends.
func TestATaskInterruptedByADeathIsResentToTheRelaunchedAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	task := h.wantPrompts(1)[0].DeliveryID

	for death := 1; death <= 2; death++ {
		taken := h.tasks.eventOf(task)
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
		if key := task + "." + taken; h.tasks.all()[death].DedupeKey != key {
			t.Fatalf("death %d: the task was published again under key %q, want %q, named by the message the dead turn took", death, h.tasks.all()[death].DedupeKey, key)
		}
		if p := h.pending(); !p.ConfirmedAt.IsZero() || p.ID != resent.DeliveryID {
			t.Fatalf("death %d: pending %+v, want the re-sent task, untaken until its card is", death, p)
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
		h.take()
		h.wantState(StateWorking)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if stored := h.store.load(testToken); stored.ServingGeneration != 5 || stored.Pending != nil {
		t.Fatalf("stored claim serving run %d with pending %+v, want run 5 served once the re-sent turn ended",
			stored.ServingGeneration, stored.Pending)
	}
}

// The note names the end that cut the task's last turn off, so it goes when a later end of the
// same task was something else: interrupted writes OutOfMemory on every take-back, true or false,
// rather than only when true. A task left marked would tell an agent its pod ran out of memory
// after a turn that ended for an unrelated reason, and send it to the worker guide for nothing.
func TestAnInterruptedTasksNoteIsTheEndThatCutItsLastTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()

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
	h.take()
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

// The interrupted turn took the task, so the agent read it, and the task keeps that read mark while
// it waits for the relaunch: for a claim that has served no run, it is what attributes a
// completion reported before the re-send is taken to the task's run (ServingRun), where a task
// that lost it would have that completion refused.
func TestAnInterruptedTaskKeepsItsReadMarkUntilTheResend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	if p := h.pending(); p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the death = %+v, want it untaken with its read mark kept", p)
	}
	if run := h.claim().ServingRun(); run != 5 {
		t.Fatalf("ServingRun() = %d after the death, want 5", run)
	}
}

// A task published and not yet taken when the process died was never run, so the relaunched agent
// is sent it as it was: nothing was interrupted. The let-go lapses its publication, so the task is
// published again under the same key, which reaches the relaunched session's holder as a message of
// its own or the resumed session as a repeat of the one it may still take.
func TestATaskNotYetBegunWhenTheProcessDiedIsResentAsItWas(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	first := h.tasks.all()[0]

	h.observe(runtime.Gone)
	h.relaunched()

	if resent := h.wantPrompts(2)[1]; resent.Message != "implement the plan" {
		t.Fatalf("re-sent %q, want the task as it was", resent.Message)
	}
	if again := h.tasks.all()[1]; again.DedupeKey != first.DedupeKey {
		t.Fatalf("the task was published again under key %q, want the key %q of its first publish: no turn took it", again.DedupeKey, first.DedupeKey)
	}
}

// Taking an interrupted task back is one delivery write, and a write that fails leaves the task as
// it was, confirmed. Were it left taken back in memory only, the next death would find nothing to
// take back and relaunch with the store still holding the confirmed delivery, and a restart before
// the re-send is taken would retire it as served: the stranded phase this exists to stop.
//
// The death is the next report's to charge, since the report that could not write the take-back
// charged nothing (died): one dead process is one death, and this one costs the claim a death
// and a launch failure rather than nothing at all.
func TestAnInterruptedTaskWhoseWriteFailedIsTakenBackAtTheNextDeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()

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
		t.Fatalf("after the restart: pending %+v serving run %d, want the task kept, untaken and interrupted, no run served",
			stored.Pending, stored.ServingGeneration)
	}
}
