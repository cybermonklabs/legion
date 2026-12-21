package supervise

import (
	"context"
	"sync/atomic"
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

// decisionOwedStore owes, while owing is set, every claim write that carries a death decision
// (Claim.DeathCharged), as a database that drops the connection under the decision's write would,
// and takes every other claim write, the bare observation of the process's end among them
// (persistEndedObservation).
type decisionOwedStore struct {
	*memStore
	owing *atomic.Bool
}

func (s decisionOwedStore) PutClaim(ctx context.Context, c Claim) error {
	if s.owing.Load() && c.DeathCharged {
		return brokenConnection()
	}
	return s.memStore.PutClaim(ctx, c)
}

// A death in a turn whose decision write the store owes leaves the store the observation of the
// end over the turn still open, since the close of the turn was the decision's to write. After a
// restart from that row, the same death decided again closes the turn, and a running verdict of
// that same process then opens it again from its own start, in memory and in the store: no undo
// of the close the store never took may stand beside the close it did take.
func TestAnOwedDeathDecisionLeavesNoUndoOfATurnCloseItNeverWrote(t *testing.T) {
	t.Parallel()
	owing := &atomic.Bool{}
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		d.Store = decisionOwedStore{memStore: d.Store.(*memStore), owing: owing}
	})
	h.reach(StateReady)
	h.clock.Advance(time.Second)
	h.must(StreamTurnStart{Claim: h.token})
	start, before := h.claim().LastTurnStart, h.claim().LastTurnEnd
	h.clock.Advance(time.Second)
	owing.Store(true)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone,
		At: h.clock.Now()}}); err == nil {
		t.Fatal("the death's decision answered no error, want the owed write's")
	}
	if stored := h.store.load(h.token); stored.ProcessEndedAt().IsZero() || stored.DeathCharged ||
		!stored.LastTurnStart.Equal(start) || !stored.LastTurnEnd.Equal(before) {
		t.Fatalf("the store holds %+v, want the observed end over the still-open turn and no decision", stored)
	}
	owing.Store(false)
	h.restart()
	firstAhead(h.deps.WakePace.Pacer, 4)
	h.clock.Advance(time.Second)
	h.observe(runtime.Gone)
	if h.m.View().WakeWaiting == nil {
		t.Fatal("the death decided after the restart raised no waiting relaunch, want it delayed over the same process")
	}
	if stored := h.store.load(h.token); !stored.DeathCharged || !stored.LastTurnEnd.After(before) {
		t.Fatalf("the store holds %+v, want the death decided and the turn closed", stored)
	}
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)
	for whose, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
		if !c.LastTurnStart.Equal(start) || !c.LastTurnEnd.Equal(before) || c.ProcessEnded != (EndedProcess{}) {
			t.Fatalf("%s left the live turn closed: start %s, end %s, record %+v; want start %s and end %s",
				whose, c.LastTurnStart, c.LastTurnEnd, c.ProcessEnded, start, before)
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
			c.Locator = &runtime.Locator{Incarnation: "current"}
			c.ProcessEnded = EndedProcess{At: epoch, Generation: 2, Incarnation: "earlier"}
			c.StartOwedSince, c.StartOwedGeneration = epoch, 2
			NormalizeClaim(&c)
			if c.ProcessEnded != (EndedProcess{}) || !c.StartOwedSince.IsZero() || c.StartOwedGeneration != 0 {
				t.Fatalf("normalization kept another launch's facts: %+v", c)
			}
		})
	}
	for _, row := range []struct {
		name        string
		generation  uint64
		incarnation string
	}{
		{"only the generation differs", 2, "current"},
		{"only the incarnation differs", 3, "earlier"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := queuedClaim()
			c.Generation, c.State = 3, StateWorking
			c.Locator = &runtime.Locator{Incarnation: "current"}
			c.ProcessEnded = EndedProcess{At: epoch, Generation: row.generation, Incarnation: row.incarnation}
			NormalizeClaim(&c)
			if c.ProcessEnded != (EndedProcess{}) {
				t.Fatalf("normalization kept another process's end: %+v", c.ProcessEnded)
			}
		})
	}
}
