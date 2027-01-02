package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (h *harness) wantHandshake(when string, want EntryHandshake) {
	h.t.Helper()
	if got := h.claim().Handshake; !sameHandshake(got, want) {
		h.t.Fatalf("%s the claim's handshake is %+v, want %+v", when, got, want)
	}
	if got := h.store.load(testToken).Handshake; !sameHandshake(got, want) {
		h.t.Fatalf("%s the stored claim's handshake is %+v, want %+v: the handshake is the claims row's", when, got, want)
	}
}

func sameHandshake(a, b EntryHandshake) bool {
	return a.Entry == b.Entry && a.Generation == b.Generation &&
		a.QueuedAt.Equal(b.QueuedAt) && a.ConfirmedAt.Equal(b.ConfirmedAt)
}

func TestAClaimsEntryHandshakeOutlastsItsTaskAndMovesOnlyWithALaterEntry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.wantHandshake("once entry 1's task is queued,", EntryHandshake{Entry: 1, Generation: 7})

	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: testToken})
	taken := EntryHandshake{Entry: 1, Generation: 7}
	h.wantHandshake("once a turn confirmed entry 1's task,", taken)

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantHandshake("after the turn ended and its task was retired,", taken)

	h.restart()
	h.wantHandshake("after a restart read the claim back,", taken)

	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantHandshake("after a task of no entry was confirmed,", taken)

	h.advance(time.Second)
	later := EntryHandshake{Entry: 2, Generation: 7}
	h.wantHandshake("once entry 2's task is queued,", later)

	h.must(RequestEnd{Claim: testToken, Reason: "the tree of LEGION-208 lingers"})
	if c := h.claim(); c.GivenEntry != 1 {
		t.Fatalf("after the suspension the claim holds and was given entry %d, want no task and entry 1: the sweep sends entry 2 again only where it is owed",
			c.GivenEntry)
	}
	h.wantHandshake("after entry 2's task was retired unconfirmed,", later)

	h.advance(time.Second)
	h.wantHandshake("after the sweep sent entry 2's task again,", later)
}

func TestEntryGivenWritesTheHandshakeOfTheTaskTheClaimHolds(t *testing.T) {
	t.Parallel()
	restored := fixture(StateWorking)
	restored.GivenEntry = 3
	restored.Handshake = EntryHandshake{Entry: 3, Generation: 3, QueuedAt: epoch.Add(-time.Hour), ConfirmedAt: epoch.Add(-time.Hour)}
	h := newHarnessOf(t, restored)

	if err := h.m.EntryGiven(h.ctx, "", 4); err != nil {
		t.Fatalf("record entry 4 as given: %v", err)
	}
	h.wantHandshake("once entry 4 was recorded as given,",
		EntryHandshake{Entry: 4, Generation: 3, QueuedAt: epoch.Add(-time.Minute), ConfirmedAt: epoch})
}

func confirmedEntryOne(h *harness) (queued, confirmed time.Time) {
	h.t.Helper()
	h.reach(StateReady)
	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantHandshake("once a turn confirmed entry 1's task,",
		EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed})
	return queued, confirmed
}

func TestATakenBackConfirmationIsTakenFromTheHandshake(t *testing.T) {
	t.Parallel()
	t.Run("a busy answer after the turn started", func(t *testing.T) {
		h := newHarness(t)
		queued, _ := confirmedEntryOne(h)

		unconfirmed := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued}
		h.wantHandshake("after the busy answer took the confirmation back,", unconfirmed)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", unconfirmed)
	})

	t.Run("the re-sent task's own turn confirms it", func(t *testing.T) {
		h := newHarness(t)
		queued, _ := confirmedEntryOne(h)
		h.must(StreamTurnEnd{Claim: testToken})

		h.advance(time.Second)
		h.must(StreamTurnStart{Claim: testToken})

		h.wantHandshake("after the re-sent task's turn confirmed it,",
			EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued})
	})
}

func TestADeathTakesTheHandshakesConfirmationBackOnlyWhileItIsInDoubt(t *testing.T) {
	t.Parallel()
	tookBack := func(t *testing.T, h *harness) {
		t.Helper()
	}

	t.Run("with the send in flight", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		h.wantHandshake("once a turn confirmed the task whose send is in flight,",
			EntryHandshake{Entry: 1, Generation: 7})

		gone := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: gone}); err != nil {
			t.Fatal(err)
		}

		tookBack(t, h)
		unconfirmed := EntryHandshake{Entry: 1, Generation: 7}
		h.wantHandshake("after the death took the task back with its send in flight,", unconfirmed)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantHandshake("after the send of the dead process answered,", unconfirmed)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", unconfirmed)
	})

	t.Run("with the acknowledged prompt still waiting on its result", func(t *testing.T) {
		h := newHarness(t)
		queued, _ := confirmedEntryOne(h)

		h.observe(runtime.Gone)

		tookBack(t, h)
		h.wantHandshake("after the death took the task back before its prompt's result,",
			EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued})
	})

	t.Run("once the prompt's result came", func(t *testing.T) {
		h := newHarness(t)
		queued, confirmed := confirmedEntryOne(h)

		h.observe(runtime.Gone)

		tookBack(t, h)
		h.wantHandshake("after the death took the task back once its prompt's result had come,",
			EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed})
		h.restart()
		h.wantHandshake("after a restart read the claim back,",
			EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed})
	})

	t.Run("once the prompt's result came, its send still in flight", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		for _, ev := range []Event{
			StreamTurnStart{Claim: testToken},
		} {
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		if h.state() != StateWorking {
			t.Fatalf("after the prompt's result in its turn the claim is %s holding, want it working with the delivery confirmed: this test proves nothing",
				h.state())
		}
		kept := EntryHandshake{Entry: 1, Generation: 7}

		gone := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: gone}); err != nil {
			t.Fatal(err)
		}

		tookBack(t, h)
		h.wantHandshake("after the death took the task back once its prompt's result had come, its send still in flight,", kept)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantHandshake("after the send of the dead process answered,", kept)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", kept)
	})
}
