package supervise

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestTheReleasesAnswerIsRecordedUnderTheClaimsLockAndOnlyOnceItsWriteLands(t *testing.T) {
	t.Parallel()
	t.Run("the record of the answer holds the claim's lock", func(t *testing.T) {
		t.Parallel()
		h, _ := newCountedHarness(t)
		h.reach(StateReady)
		held := h.claim()
		locked := false
		called := false

		if err := h.m.ReleaseAnswered(h.ctx, "release:1", held.Generation, held.Session, func() {
			called = true
			locked = !h.m.mu.TryLock()
			if !locked {
				h.m.mu.Unlock()
			}
		}); err != nil {
			t.Fatalf("the release's answer at generation %d: %v", held.Generation, err)
		}

		if !called || !locked {
			t.Fatalf("the release's record ran %t and held the claim's lock %t, want it to run while the lock is held: a relaunch must not land between the check and the record", called, locked)
		}
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: *h.claim().Locator, Kind: runtime.Gone}}); err != nil {
			t.Fatalf("the relaunch after the record returned: %v", err)
		}
	})
	t.Run("a failed claim write records no answer", func(t *testing.T) {
		t.Parallel()
		h, _ := newCountedHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: "testing", Generation: 1,
			Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
		h.must(StreamTurnStart{Claim: h.token})
		if h.promptInTurn() == "" {
			t.Fatal("the phase assignment was not prompted, so the release's answer would write nothing")
		}
		held := h.claim()
		refusal := brokenConnection()
		h.store.fail("PutClaim", refusal)
		called := false

		err := h.m.ReleaseAnswered(h.ctx, "release:1", held.Generation, held.Session, func() { called = true })

		if !errors.Is(err, refusal) {
			t.Fatalf("the release's answer whose claim write failed returned %v, want the store's refusal", err)
		}
		if called {
			t.Fatal("the release's answer was recorded although the claim write failed: the release would show it answered while the call returned an error")
		}
	})
	t.Run("a stale generation records no answer", func(t *testing.T) {
		t.Parallel()
		h, _ := newCountedHarness(t)
		h.reach(StateReady)
		held := h.claim()
		called := false

		err := h.m.ReleaseAnswered(h.ctx, "release:1", held.Generation+1, held.Session, func() { called = true })

		if !errors.Is(err, claim.StaleGeneration) {
			t.Fatalf("the release's answer for generation %d of a claim at %d returned %v, want the stale-generation refusal", held.Generation+1, held.Generation, err)
		}
		if called {
			t.Fatal("the release's answer of an ended generation was recorded")
		}
	})
}
