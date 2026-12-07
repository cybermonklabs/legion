package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAFalseDeathCannotUndoARealTurnBoundaryAtTheSameClockInstant(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"clean end", "new turn"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			h := pacedHarness(t, wakeRate)
			h.reach(StateReady)
			h.clock.Advance(time.Second)
			h.must(StreamTurnStart{Claim: h.token})
			h.observe(runtime.Gone)
			closed := h.claim().LastTurnEnd
			if h.claim().ProcessEnded.TurnClosedAt.IsZero() {
				t.Fatal("the death saved no undo for the turn it closed")
			}
			// Both actual boundaries happen at exactly the death's timestamp. A comparison of
			// LastTurnEnd alone (or even both turn times) cannot distinguish them from its close.
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			if boundary == "new turn" {
				h.must(StreamTurnStart{Claim: h.token})
			}
			h.conn.SetStreaming(boundary == "new turn")
			h.observe(runtime.Alive)
			for whose, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
				if !c.LastTurnEnd.Equal(closed) || c.ProcessEnded != (EndedProcess{}) {
					t.Fatalf("%s after %s: end %s, record %+v; want the real end %s and no observation", whose,
						boundary, c.LastTurnEnd, c.ProcessEnded, closed)
				}
			}
		})
	}
}

func TestAFalseDeathRestoresItsTurnAfterRestartWithoutBorrowingNotificationFacts(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.clock.Advance(time.Second)
	h.must(StreamTurnStart{Claim: h.token})
	start, before := h.claim().LastTurnStart, h.claim().LastTurnEnd
	h.clock.Advance(time.Second)
	h.observe(runtime.Gone)
	ended, owed := h.claim().ProcessEnded, h.claim().StartOwedSince
	// The running verdict comes before the boot's replay: a fresh pacer would let the replay run
	// at once and let the process go, which is no false death any more.
	h.restart()
	if c := h.claim(); c.ProcessEnded != ended || !c.StartOwedSince.Equal(owed) {
		t.Fatalf("the restart moved source facts: %+v, %s, want %+v, %s", c.ProcessEnded, c.StartOwedSince, ended, owed)
	}
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)
	for whose, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
		if !c.LastTurnStart.Equal(start) || !c.LastTurnEnd.Equal(before) || c.ProcessEnded != (EndedProcess{}) ||
			!c.StartOwedSince.IsZero() || c.StartOwedGeneration != 0 {
			t.Fatalf("%s did not restore only the disproved death: %+v", whose, c)
		}
	}
}

func TestAStopSpendsAQueuedRestartAndItsProcessLifetime(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct {
		name  string
		event func(*harness) Event
	}{
		{"operator suspension", func(h *harness) Event { return RequestSuspend{Claim: h.token, By: SuspendedByOperator} }},
		{"released suspension", func(h *harness) Event { return RequestSuspend{Claim: h.token, By: SuspendedByReleased} }},
		{"operator stop", func(h *harness) Event { return RequestStop{Claim: h.token, By: SuspendedByOperator} }},
		{"issue close", func(h *harness) Event { return RequestIssueClose{Claim: h.token} }},
		{"tree close", func(h *harness) Event { return RequestTreeClose{Claim: h.token} }},
	} {
		t.Run(ending.name, func(t *testing.T) {
			t.Parallel()
			h := pacedHarness(t, wakeRate)
			h.reach(StateReady)
			h.observe(runtime.Gone)
			if h.claim().ProcessEndedAt().IsZero() || h.claim().StartOwedSince.IsZero() {
				t.Fatal("the idle death has no ended process and queued restart")
			}
			h.must(ending.event(h))
			for whose, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
				if !c.Gone() || c.Locator != nil || c.ProcessEnded != (EndedProcess{}) || !c.StartOwedSince.IsZero() || c.StartOwedGeneration != 0 {
					t.Fatalf("%s kept lifetime facts after %s: %+v", whose, ending.name, c)
				}
			}
		})
	}
}

func TestProcessLifetimeNormalizationFencesOlderWriters(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateWorking, StateLaunching, StateSuspended, StateFailed, StateRetired} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			c := queuedClaim()
			c.Generation, c.State = 3, state
			c.ProcessEnded = EndedProcess{At: epoch, Generation: 2, Incarnation: "earlier"}
			c.StartOwedSince, c.StartOwedGeneration = epoch, 2
			NormalizeClaim(&c)
			if c.ProcessEnded != (EndedProcess{}) || !c.StartOwedSince.IsZero() || c.StartOwedGeneration != 0 {
				t.Fatalf("normalization kept another launch's facts: %+v", c)
			}
		})
	}
}
