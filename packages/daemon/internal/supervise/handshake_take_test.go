package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A death takes back the task whose take it finds (interrupted), for the relaunched worker to take
// again, and the handshake keeps that take's confirmation only where the take's turn started on
// its text. A take that awaits its turn was never run: the worker took the entry's task and the
// process died before any turn of it, so the handshake gives that confirmation back, in memory and
// in the store, and the state's `entryConfirmedAt` does not say the worker ran an entry it never
// ran. A take whose turn started is one a turn of the task did run, and the handshake keeps it
// across the relaunch, while the task goes back marked interrupted.
func TestADeathTakesTheHandshakesConfirmationBackOnlyWhileTheTakeAwaitsItsTurn(t *testing.T) {
	t.Run("with the take awaiting its turn", func(t *testing.T) {
		h := newTakeHarness(t)
		queued, _ := takenEntryOne(h)

		h.observe(runtime.Gone)

		if p := h.claim().Pending; p == nil || p.taken() || p.Interrupted {
			t.Fatalf("after the death the claim holds %+v, want the task taken back with no note: no turn of it ran", p)
		}
		unconfirmed := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued}
		h.wantHandshake("after the death took back the take awaiting its turn,", unconfirmed)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", unconfirmed)
	})

	t.Run("once the take's turn started", func(t *testing.T) {
		h := newTakeHarness(t)
		queued, confirmed := takenEntryOne(h)
		h.must(StreamTurnStart{Claim: testToken})

		h.observe(runtime.Gone)

		if p := h.claim().Pending; p == nil || p.taken() || !p.Interrupted {
			t.Fatalf("after the death the claim holds %+v, want the task taken back from its turn: this test proves nothing", p)
		}
		kept := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed}
		h.wantHandshake("after the death took the task back from its take's turn,", kept)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", kept)
	})
}
