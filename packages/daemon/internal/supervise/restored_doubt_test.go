package supervise

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The tests of a taken task a build of the machine from the store restores: the read after a
// refused claim write (reread) and a daemon restart (NewMachine). A delivery the row holds
// confirmed was taken by the agent's own card (takeTask), so the rebuilt machine needs nothing
// more to trust it: the end of the turn that took it settles it, and nothing publishes it again.

const (
	// boundSlack is how far past a bound a test moves the clock: far enough to pass it, and short
	// of the next take bound a publish made at the first one arms (TimerTurn, testRPC).
	boundSlack = testRPC / 2
	// pastARestartsBound is past the bound a restarted daemon arms for the take of a publication
	// that stands, at the first decision that would have sent it (sendPending, TimerTurn).
	pastARestartsBound = testRPC + boundSlack
	// pastTheWindowsBound is past the write window a refused write's read opens (testProbe after
	// that read), in which no claim write reaches the store.
	pastTheWindowsBound = testProbe + boundSlack
)

// refuseDeliveryWrites picks the writes of a pending delivery, with the claim or alone, and the
// mark of its turn's clean end (MarkDeliveryRan).
func refuseDeliveryWrites(method string, _ Claim) bool {
	return method == "PutDelivery" || method == "PutClaimAndDelivery" || method == "MarkDeliveryRan"
}

// refuseAReady refuses the claim write of a decision that has nothing to do with the task: the
// agent saying ready again in its turn (reready), whose write of the claim the store refuses, so
// the machine is built again over the stored row (settleRefusal, reread).
func refuseAReady(h *harness, s *refusingStore) {
	h.t.Helper()
	ready := RequestReady{Claim: h.token, Generation: h.generation(), Session: session}
	s.refuseCalls("PutClaim")
	err := h.m.Handle(h.ctx, ready)
	s.refuseWhere(nil)
	if !errors.Is(err, s.err) {
		h.t.Fatalf("fixture: the ready said again answered %v, want the store's refusal of its claim write", err)
	}
	wantReread(h)
}

// wantStoredConfirmed is the fixture's stored row before the event under test: the pending
// delivery id, confirmed.
func wantStoredConfirmed(h *harness, id string) Delivery {
	h.t.Helper()
	stored := h.store.load(h.token).Pending
	if stored == nil || stored.ID != id || stored.ConfirmedAt.IsZero() {
		h.t.Fatalf("fixture: the stored row holds the delivery %+v, want %s confirmed", stored, id)
	}
	return *stored
}

// wantReread is the fixture's read after a refused claim write: it landed once, so the machine was
// built again from the stored row.
func wantReread(h *harness) {
	h.t.Helper()
	if lines := h.records.of(RereadLine); len(lines) != 1 {
		h.t.Fatalf("fixture: the read after the refused write was logged %d times, want once: the machine was not built again from the store", len(lines))
	}
}

// restartWithNoShim is a daemon restart (harness.restart) whose new daemon has no shim connected
// until the shim's hello.
func restartWithNoShim(h *harness) {
	h.t.Helper()
	h.conns.Remove(h.token)
	h.restart()
}

// restartInTheTurn is a daemon restart while the claim's turn runs (restartWithNoShim): the shim
// says hello with the agent still streaming, so the claim works on in that turn, and the
// connection then reports the agent streaming no more, for the turn's end the caller sends.
func restartInTheTurn(h *harness) {
	h.t.Helper()
	restartWithNoShim(h)
	h.conn.SetStreaming(true)
	h.connect()
	h.wantState(StateWorking)
	h.conn.SetStreaming(false)
}

// restartedInTheTurnOf delivers deliver's task to a ready claim, has the agent take its card in a
// turn, and restarts the daemon in that turn (restartInTheTurn). It answers the taken delivery,
// which the stored row holds confirmed.
func restartedInTheTurnOf(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	h.reach(StateReady)
	h.must(deliver)
	id := h.pending().ID
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.wantState(StateWorking)
	wantStoredConfirmed(h, id)
	restartInTheTurn(h)
	return id
}

// wantWindowAnswer is what a decision made in the window after a refused write's read answers:
// nothing, or that its claim write waits out the window (errWritesWait), which the rule owes.
func wantWindowAnswer(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil && !errors.Is(err, errWritesWait) {
		t.Fatalf("%s answered %v, want nothing or its claim write held by the window", what, err)
	}
}

// deliveryRetired is whether the store retired the delivery id (memStore.deliveryLog).
func deliveryRetired(h *harness, id string) bool {
	return slices.Contains(h.store.deliveryLog(), "retire "+id)
}

// wantServedOnce is a taken task settled as served by the end of its turn: neither the claim nor
// the store holds it, the store retired it, the claim serves run, and published publishes of a
// task went out in all, so nothing published it again.
func wantServedOnce(h *harness, id string, run uint64, published int) {
	h.t.Helper()
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("the claim still holds the pending delivery %+v, want %s retired", p, id)
	}
	if stored, ok := h.store.delivery(h.token); ok || !deliveryRetired(h, id) {
		h.t.Fatalf("the store holds the delivery %+v (held %t, delivery writes %v), want %s retired", stored, ok, h.store.deliveryLog(), id)
	}
	if served := h.claim().ServingGeneration; served != run {
		h.t.Fatalf("the claim serves run %d, want %d: the turn that took the task ran it", served, run)
	}
	h.wantPrompts(published)
}

// wantRanBeforeRetired is the clean end's mark of the task's turn (MarkDeliveryRan), which makes
// the credit of what its message told final, written before its retirement.
func wantRanBeforeRetired(h *harness, id string) {
	h.t.Helper()
	log := h.store.deliveryLog()
	ran, retired := slices.Index(log, "ran "+id), slices.Index(log, "retire "+id)
	if ran < 0 || retired < ran {
		h.t.Fatalf("delivery writes %v, want the mark that %s ran before its retirement", log, id)
	}
}

// wantTaskSentToTheNextProcess is the task a let-go kept published to the claim's next process:
// one publish after the first before, carrying the task, under the id the store holds, and the
// delivery never retired as served.
func wantTaskSentToTheNextProcess(h *harness, id, task string, before int) {
	h.t.Helper()
	if deliveryRetired(h, id) {
		h.t.Fatalf("the store retired the delivery %s (delivery writes %v), want it never retired as served", id, h.store.deliveryLog())
	}
	stored, ok := h.store.delivery(h.token)
	if sent := h.prompts()[before:]; !ok || len(sent) != 1 || sent[0].DeliveryID != stored.ID || !strings.HasSuffix(sent[0].Message, task) {
		h.t.Fatalf("the next process was sent %+v and the store holds %+v (held %t), want one publish of the task %q under the stored id",
			sent, stored, ok, task)
	}
}

// A confirmation the row holds is the agent's own take of the task's card, so a build of the
// machine from that row settles the task at the end of the turn that took it, once, and publishes
// nothing of it again. There is one row for each build from the store, and for each way the turn's
// end reaches the rebuilt machine.
//
//   - restart in the turn: the daemon restarts while the turn runs, and the turn's end is read.
//   - a second restart in the turn: the same, restarted twice before the end.
//   - restart after the turn: the turn ended while no daemon was connected; the hello's question
//     finds the agent in no prompt and ends it (askTurnOver), and the end the shim then replays
//     changes nothing.
//   - a refused claim write in the turn: an unrelated claim write is refused, so the machine is
//     built again over the stored row, which keeps the take, the read mark and the run the claim
//     serves; the turn then ends in the write window after the read, and the task is retired in
//     memory at once, its retirement written once the window ends.
//   - the clean end's mark refused: the store refuses the turn's end's mark of the task's run
//     (MarkDeliveryRan), so the machine is built again over the row, still working with the task
//     taken; the sweep's question finds the agent in no prompt and ends the turn.
func TestATakenTaskRestoredFromTheStoreSettlesAtTheEndOfItsTurn(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7}

	t.Run("restart in the turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		id := restartedInTheTurnOf(h, deliver)
		published := len(h.prompts())

		h.must(StreamTurnEnd{Claim: h.token})

		wantServedOnce(h, id, 7, published)
		wantRanBeforeRetired(h, id)
	})

	t.Run("a second restart in the turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		id := restartedInTheTurnOf(h, deliver)
		restartInTheTurn(h)
		published := len(h.prompts())

		h.must(StreamTurnEnd{Claim: h.token})

		wantServedOnce(h, id, 7, published)
		wantRanBeforeRetired(h, id)
	})

	t.Run("restart after the turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.must(deliver)
		id := h.pending().ID
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		wantStoredConfirmed(h, id)
		restartWithNoShim(h)
		published := len(h.prompts())

		h.connect() // the agent is in no turn: the hello's question ends the turn
		h.wantState(StateIdle)
		wantServedOnce(h, id, 7, published)
		h.must(StreamTurnEnd{Claim: h.token}) // the shim's replay of that end
		h.advance(pastARestartsBound)

		wantServedOnce(h, id, 7, published)
		wantRanBeforeRetired(h, id)
	})

	t.Run("a refused claim write in the turn", func(t *testing.T) {
		t.Parallel()
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		h.must(deliver)
		id := h.pending().ID
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		before := h.claim().Budgets
		refuseAReady(h, s)
		wantStoredConfirmed(h, id)
		if p := h.pending(); p.ID != id || p.ConfirmedAt.IsZero() || p.DeliveredAt.IsZero() {
			t.Fatalf("the rebuilt claim holds %+v, want %s taken and marked read, as the row holds it", p, id)
		}
		if run := h.claim().ServingRun(); run != 7 {
			t.Fatalf("the rebuilt claim serves run %d, want the taken task's 7", run)
		}
		if got := h.claim().Budgets; got != before {
			t.Fatalf("budgets after the rebuild = %+v, want them as before it, %+v", got, before)
		}
		published := len(h.prompts())

		wantWindowAnswer(t, "the turn's end", h.handle(StreamTurnEnd{Claim: h.token}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want %s retired: the turn that took it is over", p, id)
		}
		h.advance(pastTheWindowsBound)

		wantServedOnce(h, id, 7, published)
	})

	t.Run("the clean end's mark refused", func(t *testing.T) {
		t.Parallel()
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		h.must(deliver)
		id := h.pending().ID
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		s.refuseCalls("MarkDeliveryRan")
		err := h.handle(StreamTurnEnd{Claim: h.token})
		s.refuseWhere(nil)
		if !errors.Is(err, s.err) {
			t.Fatalf("fixture: the turn's end answered %v, want the store's refusal of its mark", err)
		}
		wantReread(h)
		if stored := wantStoredConfirmed(h, id); stored.Ran {
			t.Fatalf("fixture: the stored row holds %+v, want no mark of the run: its write was refused", stored)
		}
		h.wantState(StateWorking)
		published := len(h.prompts())

		h.advance(pastTheWindowsBound)
		h.observe(runtime.Alive) // the agent is in no prompt: the sweep's question ends the turn

		h.wantState(StateIdle)
		wantServedOnce(h, id, 7, published)
		wantRanBeforeRetired(h, id)
	})
}

// A process that dies in the turn of a taken task a restart restored takes the task back with it
// (died, interrupted): the turn never finished, so the task is not retired as served, and the
// relaunched process is published it once.
func TestADeathInARestoredTurnPublishesTheTaskToTheRelaunchedProcess(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}
	h := newHarness(t)
	id := restartedInTheTurnOf(h, deliver)
	before := len(h.prompts())

	h.observe(runtime.Gone)
	h.relaunched()

	wantTaskSentToTheNextProcess(h, id, deliver.Task, before)
	if p := h.pending(); p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the relaunch the claim holds %+v, want %s under its id, untaken", p, id)
	}
}

// The take writes the claim and the delivery together (confirmCarrying), and its write made again
// does too: a delivery written taken beside a claim still ready is a turn a restart finds over,
// and it would retire the task as served while the turn that took it still runs. Here the take's
// write fails owed, the next decision writes it again, and the restarted daemon finds the claim
// working with the task held for that turn.
func TestAFailedTakeIsWrittenAgainWholeBeforeARestartReadsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	event := h.tasks.eventOf(h.pending().ID)
	h.store.fail("PutClaim", errBoom)
	_ = h.handle(StreamCardTaken{Claim: testToken, EventID: event})
	h.store.fail("PutClaim", nil)
	h.observe(runtime.Alive)

	h.restart()
	h.conn.SetStreaming(true)
	h.connect()

	h.wantState(StateWorking)
	if c := h.claim(); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.ServingGeneration == 7 {
		t.Fatalf("after the restart: pending %+v serving %d, want the task held, taken, while its turn runs", c.Pending, c.ServingGeneration)
	}
}
