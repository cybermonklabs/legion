package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Background work is on for every role, so Oh My Pi wakes a settled session with its own
// background result and starts a turn the daemon never asked for. That turn's agent_start names no
// task, and neither does its agent_end, so both look exactly like the turn the daemon's task is
// waiting for. Only the Envoy card the agent writes when it takes the task says which turn read it
// (StreamCardTaken), and a turn that wrote none read no task.
//
// The two orders the daemon can see this in are the two cases here. Before the publish, the turn
// is simply the claim working, and its end publishes the task. After the publish, the background
// result's turn starts and ends with no card of the task in it, so the task stays untaken and its
// publication stands; the task's own turn is the one that takes the card. Either way the role is
// handed the task exactly once, works it in a turn that serves its run and its entry, and the task
// is retired only at the end of the turn that took it.
func TestABackgroundResultsTurnIsNotTheTasksTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// start brings the claim to the moment the background result's turn begins.
		start func(h *harness)
	}{
		{name: "before the daemon publishes the task", start: func(h *harness) {
			h.conns.Remove(h.token)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.wantPrompts(0)
			h.conns.Register(h.token, h.conn)
		}},
		{name: "after the task was published", start: func(h *harness) {
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.wantPrompts(1)
			if p := h.pending(); p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want the task published", p)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			tc.start(h)

			// The background result's turn: an agent_start the daemon did not ask for, and an
			// agent_end, with no card of the task between them.
			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			h.must(StreamTurnEnd{Claim: testToken})
			h.wantState(StateIdle)

			p := h.claim().Pending
			if p == nil || !p.ConfirmedAt.IsZero() {
				t.Fatalf("after the background result's turn the claim holds %+v, want the task untaken: that turn read no card of it", p)
			}
			// Whichever order it came in, the task has now been published exactly once: before the
			// turn, or at the turn's end.
			if sent := h.wantPrompts(1)[0]; sent.DeliveryID != p.ID {
				t.Fatalf("the publish is %+v, want the task %s", sent, p.ID)
			}
			if p.DeliveredAt.IsZero() {
				t.Fatal("the task was published but the claim does not hold it as delivered")
			}

			// The task's own turn, the one after the background result's, which takes its card.
			h.must(StreamTurnStart{Claim: testToken})
			h.take()
			if got := h.claim().ServingRun(); got != 7 {
				t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", got)
			}
			if got := h.claim().ServingEntry(""); got != 1 {
				t.Fatalf("during the task's turn the claim serves entry %d, want the task's 1", got)
			}
			h.must(StreamTurnEnd{Claim: testToken})

			if p := h.claim().Pending; p != nil {
				t.Fatalf("pending %+v after the end of the turn that took the task, want it retired", *p)
			}
			if stored := h.store.load(testToken); stored.ServingGeneration != 7 || stored.ServedEntry != 1 {
				t.Fatalf("the stored claim serves run %d entry %d, want 7 and 1",
					stored.ServingGeneration, stored.ServedEntry)
			}
			if _, ok := h.store.delivery(testToken); ok {
				t.Error("the store still holds the delivery whose turn ended")
			}
			// The role was handed this task exactly once, whichever order it came in.
			h.wantPrompts(1)
		})
	}
}

// The ordinary turn, with no background work in it: the turn takes the task's card and ends, and
// the delivery retires once, at that end, charged nothing.
func TestATasksTurnRetiresItOnceAtItsEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if h.pending().ConfirmedAt.IsZero() {
		t.Fatal("the card of the task's message did not take it")
	}

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v, want the task retired", *p)
	}
	if stored := h.store.load(testToken); stored.ServingGeneration != 7 {
		t.Fatalf("the stored claim serves run %d, want 7", stored.ServingGeneration)
	}
	h.wantPrompts(1)
	h.wantBudgets(Budgets{})
}

// A published task whose card the agent did not take within the bound came to nothing as far as
// the daemon can tell (noTake): the task keeps its id, and its read mark, since its card may still
// be taken, and the bound is charged as a send that came to nothing is. It goes again under its
// id.
func TestAPublishedTaskWhoseCardNoTurnTookIsChargedAtItsBound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID

	h.advance(testRPC)

	h.wantBudgets(Budgets{PromptFailures: 1})
	p := h.pending()
	if p.ID != first {
		t.Fatalf("the task waits as %s, want its own id %s: one task keeps one delivery id", p.ID, first)
	}
	if p.DeliveredAt.IsZero() {
		t.Error("the task lost its read mark: it was published, so the agent may have read it")
	}
	if again := h.wantPrompts(2)[1]; again.DeliveryID != first {
		t.Fatalf("published %+v at the bound, want the task %s again", again, first)
	}
}

// A task published while the agent is in a turn of its own, however long that turn runs, is
// charged nothing: the agent takes its cards at its next step, which a long step holds back, so
// the bound for the take decides nothing while the claim works (noTake). Charging that wait
// can cause repeated relaunches if the resumed session starts its own turn before taking its
// task. The first published task supplies the run for answers, but a turn without its card
// leaves it untaken.
func TestATaskPublishedIntoATurnOfTheAgentsOwnIsChargedNothingWhileThatTurnRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(StreamTurnStart{Claim: testToken}) // the turn Oh My Pi is already in
	h.must(RequestDeliver{Claim: testToken, Task: "the catch-up", Generation: 7})
	h.wantPrompts(base + 1)

	for step := 1; step <= 4; step++ {
		h.advance(testRPC)
		h.wantBudgets(Budgets{})
	}
	h.wantCalls("Suspend", 0)
	h.wantCalls("Resume", 0)
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the agent's own turn the claim serves run %d, want the published first task's run 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the agent's own turn the task is %+v, want it untaken", p)
	}
	h.wantPrompts(base + 1)

	h.must(StreamTurnStart{Claim: testToken}) // the task's own turn
	h.take()
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the task's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
}

// The control: an agent that never takes its task is still retired. Each bound with no card of the
// task taken is charged, and the budget ends in the retirement and the relaunch it always did.
func TestAnAgentThatTakesNoCardOfItsTaskIsStillRetired(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	unresponsive := h.locator()
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the catch-up", Generation: 7})

	for missed := 1; missed <= 3; missed++ {
		h.wantPrompts(base + missed)
		h.advance(testRPC)
		if missed < 3 {
			h.wantBudgets(Budgets{PromptFailures: missed})
			h.wantCalls("Suspend", 0)
		}
	}

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != unresponsive {
		t.Errorf("suspended %+v, want the unresponsive process", suspend.Locator)
	}
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.wantState(StateLaunching)
}

// A turn that took its task and whose last run ended on the provider's failure (the assistant's
// stopReason "error") does not retire the task: the work the turn was given is still owed, so the
// task goes back to waiting under its id and the same session is handed it again after the
// ladder's first wait. providererror_test.go holds the ladder, the decision and the notice at
// providerErrorRunTold; this case holds the line of endTaskTurn that keeps the task.
func TestATurnWhoseWorkEndedInAProviderErrorDoesNotRetireItsTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	failed := h.pending()
	if failed.ConfirmedAt.IsZero() {
		t.Fatal("the card of the task's message did not take it")
	}

	h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateIdle)
	kept := h.pending()
	switch {
	case kept.Task != "implement the plan":
		t.Fatalf("pending %+v, want the task the failed turn worked kept", kept)
	case !kept.ConfirmedAt.IsZero():
		t.Error("the kept task is still taken; its turn is over and the next publish is a new message")
	case kept.ID != failed.ID:
		t.Errorf("the kept task went back as %s, want its own id %s: one task keeps one delivery id", kept.ID, failed.ID)
	case kept.DeliveredAt.IsZero():
		t.Error("the kept task lost its read mark: the turn took it, so the agent read it")
	}
	// The agent took the task and ran the turn; nothing about the provider's failure is the
	// send's, so no budget is charged.
	h.wantBudgets(Budgets{})

	h.advance(30 * time.Second)
	if sent := h.wantPrompts(2)[1]; sent.DeliveryID != failed.ID || !strings.HasSuffix(sent.Message, "implement the plan") {
		t.Fatalf("published %+v, want the same task again after the first step of the ladder", sent)
	}
}
