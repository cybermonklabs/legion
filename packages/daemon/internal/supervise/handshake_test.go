package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// wantHandshake holds the handshake the machine keeps and the one the store holds to want, so a
// handshake memory holds and the claims row does not reads as the failure it is: a restart would
// lose it.
func (h *harness) wantHandshake(when string, want EntryHandshake) {
	h.t.Helper()
	if got := h.claim().Handshake; !sameHandshake(got, want) {
		h.t.Fatalf("%s the claim's handshake is %+v, want %+v", when, got, want)
	}
	if got := h.store.load(testToken).Handshake; !sameHandshake(got, want) {
		h.t.Fatalf("%s the stored claim's handshake is %+v, want %+v: the handshake is the claims row's", when, got, want)
	}
}

// sameHandshake compares two handshakes by their moments rather than by the time values' own
// fields, which a monotonic reading or a location can tell apart for one instant.
func sameHandshake(a, b EntryHandshake) bool {
	return a.Entry == b.Entry && a.Generation == b.Generation &&
		a.QueuedAt.Equal(b.QueuedAt) && a.ConfirmedAt.Equal(b.ConfirmedAt)
}

// The claim keeps a handshake of the last entry it was queued a task of (Claim.Handshake): the
// entry, its run, when its task was first queued and when the agent first took it. A turn's start
// takes nothing: the take is the agent's card of the task's message (cardTaken). The task itself
// is retired when the turn that took it ends, and the handshake outlasts it: through that end,
// through a daemon restart that reads the claim back from the store, and through a task of no
// entry, which is no part of it. A later entry's task replaces it at that task's queued time, a
// retirement of that task untaken leaves it, and the sweep's second task of the same entry keeps
// the moment the first was queued.
func TestAClaimsEntryHandshakeOutlastsItsTaskAndMovesOnlyWithALaterEntry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	firstQueued := h.claim().Pending.QueuedAt
	queuedOnly := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: firstQueued}
	h.wantHandshake("once entry 1's task is queued,", queuedOnly)

	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantHandshake("once a turn began with no take of entry 1's task,", queuedOnly)
	h.take()
	confirmed := h.claim().Pending.ConfirmedAt
	if !confirmed.After(firstQueued) {
		t.Fatalf("the take confirmed entry 1's task at %s, want a moment after its queueing at %s: this test proves nothing", confirmed, firstQueued)
	}
	taken := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: firstQueued, ConfirmedAt: confirmed}
	h.wantHandshake("once the agent took entry 1's task,", taken)

	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v after the turn that took its task, want the task retired", p)
	}
	h.wantHandshake("after the turn ended and its task was retired,", taken)

	h.restart()
	h.wantHandshake("after a restart read the claim back,", taken)

	// A task of no entry — a wake's, a resume's — is queued and taken, and leaves the handshake of
	// entry 1 as it was.
	h.advance(time.Second)
	h.must(RequestDeliver{Claim: testToken, Task: "a person answered your ask", ID: "outbox:41", Row: 41, Generation: 7})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantHandshake("after a task of no entry was taken,", taken)

	// Entry 2's task replaces it, at its own queued moment and with no confirmation.
	h.advance(time.Second)
	h.must(RequestDeliver{Claim: testToken, Task: "test it", ID: "outbox:42", Row: 42,
		Phase: phase.Testing, Generation: 7, Entry: 2})
	secondQueued := h.claim().Pending.QueuedAt
	later := EntryHandshake{Entry: 2, Generation: 7, QueuedAt: secondQueued}
	h.wantHandshake("once entry 2's task is queued,", later)

	// The daemon suspends the claim before the agent takes it, which retires the task unconfirmed
	// and puts the given entry back, so the entry is owed again. The handshake stays.
	h.must(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon})
	if c := h.claim(); c.Pending != nil || c.GivenEntry != 1 {
		t.Fatalf("after the suspension the claim holds %+v and was given entry %d, want no task and entry 1: the sweep sends entry 2 again only where it is owed",
			c.Pending, c.GivenEntry)
	}
	h.wantHandshake("after entry 2's task was retired unconfirmed,", later)

	// The sweep's second task of entry 2 keeps the moment the first was queued.
	h.advance(time.Second)
	h.must(RequestDeliver{Claim: testToken, Task: "test it", ID: "outbox:43", Row: 43,
		Phase: phase.Testing, Generation: 7, Entry: 2})
	if p := h.claim().Pending; p == nil || p.Entry != 2 || !p.QueuedAt.After(secondQueued) {
		t.Fatalf("the second start of entry 2 left %+v pending, want its task queued after %s: this test proves nothing", p, secondQueued)
	}
	h.wantHandshake("after the sweep sent entry 2's task again,", later)
}

// The outbox records an entry as given where the claim already holds that entry's task and no
// delivery of it recorded the number (EntryGiven). The handshake is written with the number, from
// the task the claim holds: its queued moment and the moment the agent took it.
func TestEntryGivenWritesTheHandshakeOfTheTaskTheClaimHolds(t *testing.T) {
	t.Parallel()
	restored := fixture(StateWorking)
	restored.GivenEntry = 3
	restored.Handshake = EntryHandshake{Entry: 3, Generation: 3, QueuedAt: epoch.Add(-time.Hour), ConfirmedAt: epoch.Add(-time.Hour)}
	restored.Pending.Phase, restored.Pending.Entry, restored.Pending.Generation = phase.Implementing, 4, 3
	restored.Pending.QueuedAt = epoch.Add(-time.Minute)
	h := newHarnessOf(t, restored)

	if err := h.m.EntryGiven(h.ctx, "", 4); err != nil {
		t.Fatalf("record entry 4 as given: %v", err)
	}
	h.wantHandshake("once entry 4 was recorded as given,",
		EntryHandshake{Entry: 4, Generation: 3, QueuedAt: epoch.Add(-time.Minute), ConfirmedAt: epoch})
}

// confirmedEntryOne brings the claim to a turn whose agent took its task of entry 1, run 7, a
// second after that task was queued, and answers when the task was queued and when it was taken.
func confirmedEntryOne(h *harness) (queued, confirmed time.Time) {
	h.t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	queued = h.claim().Pending.QueuedAt
	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	confirmed = h.claim().Pending.ConfirmedAt
	h.wantHandshake("once the agent took entry 1's task,",
		EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed})
	return queued, confirmed
}

// A confirmation the daemon takes back did not finish the worker's task: a turn that took the task
// and whose last run's answer stopped on the provider's failure (StreamAnswered.StopReason
// "error") leaves its work owed, so the task goes back and its next attempt is published after the
// ladder's wait. The handshake gives that confirmation back too, in
// memory and in the store, so the state's `entryConfirmedAt` does not say the worker took a task
// whose turn the provider cut off. The agent's take of the attempt is then the one recorded. A
// death in the turn is TestADeathKeepsTheHandshakesConfirmationOfATake's.
func TestATakenBackConfirmationIsTakenFromTheHandshake(t *testing.T) {
	t.Parallel()
	t.Run("a provider error ends the turn that took the task", func(t *testing.T) {
		h := newHarness(t)
		queued, _ := confirmedEntryOne(h)

		h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
		h.must(StreamTurnEnd{Claim: testToken})

		if p := h.claim().Pending; p == nil || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after the provider error the claim holds %+v, want the task back and unconfirmed: this test proves nothing", p)
		}
		unconfirmed := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued}
		h.wantHandshake("after the provider error took the confirmation back,", unconfirmed)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", unconfirmed)
	})

	t.Run("the attempt's own take confirms it", func(t *testing.T) {
		h := newHarness(t)
		queued, first := confirmedEntryOne(h)
		h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
		h.must(StreamTurnEnd{Claim: testToken})
		h.advance(promptRetryDelay(1))
		h.wantPrompts(2)

		h.advance(time.Second)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()

		confirmed := h.claim().Pending.ConfirmedAt
		if !confirmed.After(first) {
			t.Fatalf("the attempt was taken at %s, want after the confirmation taken back at %s: this test proves nothing", confirmed, first)
		}
		h.wantHandshake("after the agent took the attempt,",
			EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed})
	})
}

// A death takes back the task whose turn it cut off, for the relaunch to send again
// (interrupted), and the handshake keeps the confirmation of the agent's take: the take is the
// agent's own card of the task's message, which no other input writes, so the worker did take
// that entry. A turn that begins while the task's publish is in flight takes nothing, so the
// handshake records no confirmation for it, and the death leaves it so: the state's
// `entryConfirmedAt` never says the worker took an entry it may never have read.
func TestADeathKeepsTheHandshakesConfirmationOfATake(t *testing.T) {
	t.Parallel()

	t.Run("a take in the turn the death cut off", func(t *testing.T) {
		h := newHarness(t)
		queued, confirmed := confirmedEntryOne(h)

		h.observe(runtime.Gone)

		if p := h.claim().Pending; p == nil || !p.Interrupted || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after the death the claim holds %+v, want the task taken back, interrupted and unconfirmed: this test proves nothing", p)
		}
		kept := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed}
		h.wantHandshake("after the death took the task back,", kept)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", kept)
	})

	t.Run("a turn with the publish in flight and no take", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		gate := h.tasks.holdPublishes()
		// Handle, not must: must waits for the send, which the gate is holding.
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
			Phase: phase.Implementing, Generation: 7, Entry: 1}); err != nil {
			t.Fatal(err)
		}
		inFlight := waitFor(t, "the publish", gate.entered)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		p := h.claim().Pending
		if p == nil || p.ID != inFlight || !p.ConfirmedAt.IsZero() || h.state() != StateWorking {
			t.Fatalf("after the turn began the claim is %s holding %+v, want it working with the delivery %s in flight untaken",
				h.state(), p, inFlight)
		}
		untaken := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: p.QueuedAt}
		h.wantHandshake("once a turn began while the task's publish was in flight,", untaken)

		gone := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: gone}); err != nil {
			t.Fatal(err)
		}

		h.wantHandshake("after the death in that turn,", untaken)
		gate.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantHandshake("after the publish to the dead process answered,", untaken)
		h.restart()
		h.wantHandshake("after a restart read the claim back,", untaken)
	})
}
