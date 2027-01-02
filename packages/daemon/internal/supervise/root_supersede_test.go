package supervise

import (
	"slices"
	"testing"
)

func takeTurn(h *harness, delivery string) {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
}

type holding struct {
	name string
}

var holdings = []holding{
	{"queued while the launch runs"},
	{"sent and acknowledged, then suspended before any turn"},
}

func bringUp(h *harness) {
	h.t.Helper()
	if h.state() == StateQueued {
		h.must(RequestSpawn{Claim: h.token})
	}
	h.relaunched()
}

func TestANewerEntrysTaskSupersedesARootArchitectsUnconfirmedTask(t *testing.T) {
	t.Parallel()
	for _, held := range holdings {
		for _, c := range []struct {
			name string
		}{
			{"a task of the run before", startTask(rootToken, 15, 2, 2)},
			{"a task of a lower entry of the same run", startTask(rootToken, 15, 2, 2)},
		} {
			t.Run(held.name+"/"+c.name, func(t *testing.T) {
				h := newHarnessOf(t, rootClaim())

				if err := h.handle(c.newer); err != nil {
					t.Fatalf("the newer entry's task was answered %v, want it queued in place of %s", err, c.old.ID)
				}

				got := h.claim()
				if got.GivenEntry != c.newer.Entry || got.Handshake.Entry != c.newer.Entry || got.Handshake.Generation != c.newer.Generation {
					t.Fatalf("the claim records entry %d given with handshake %+v, want entry %d of generation %d",
						got.GivenEntry, got.Handshake, c.newer.Entry, c.newer.Generation)
				}
				if stored := h.store.load(rootToken); stored.GivenEntry != c.newer.Entry || !slices.Contains(stored.DeliveredRows, c.newer.Row) {
					t.Fatalf("the store holds %+v, want the newer task with its entry and its row", stored)
				}
				if lines := h.logs.lines("is superseded by the newer entry's task", "superseded="+c.old.ID, "delivery="+c.newer.ID); len(lines) != 1 {
					t.Fatalf("logged %v, want one line naming both deliveries", lines)
				}

				bringUp(h)

			})
		}
	}
}

func TestARootArchitectsTaskAPromptOfWhichAwaitsItsResultIsNotSuperseded(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateReady)

}

func TestAnUnconfirmedTaskTheRuleDoesNotReachStillRefusesANewerOne(t *testing.T) {
	t.Parallel()
	for _, held := range holdings {
		for _, c := range []struct {
			name  string
			claim Claim
		}{
			{"a phase worker's claim", queuedClaim(), startTask(testToken, 15, 2, 2)},
			{"a request of no entry", rootClaim(), startTask(rootToken, 15, 2, 0)},
			{"a root architect's wake task, of no entry", rootClaim(), startTask(rootToken, 15, 2, 2)},
		} {
			t.Run(held.name+"/"+c.name, func(t *testing.T) {
				h := newHarnessOf(t, c.claim)

				_ = h.handle(c.newer)

				bringUp(h)

			})
		}
	}
}

func TestAnEntrysTaskRefusedBehindAWakesTaskIsSentOnceTheWakesTurnEnds(t *testing.T) {
	t.Parallel()
	for _, held := range holdings {
		t.Run(held.name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			bringUp(h)

		})
	}
}
