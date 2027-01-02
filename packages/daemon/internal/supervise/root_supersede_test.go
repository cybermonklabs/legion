package supervise

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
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
			{"a task of the run before", startTask(rootToken, 3, 1, 1), startTask(rootToken, 15, 2, 2)},
			{"a task of a lower entry of the same run", startTask(rootToken, 3, 2, 1), startTask(rootToken, 15, 2, 2)},
		} {
			t.Run(held.name+"/"+c.name, func(t *testing.T) {
				h := newHarnessOf(t, rootClaim())
				held.hold(h, c.old)
				heldUnconfirmed(h, c.old)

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
	old, newer := startTask(rootToken, 3, 1, 1), startTask(rootToken, 15, 2, 2)
	h.must(old)

	_ = h.handle(newer)

}

func TestAnUnconfirmedTaskTheRuleDoesNotReachStillRefusesANewerOne(t *testing.T) {
	t.Parallel()
	for _, held := range holdings {
		for _, c := range []struct {
			name  string
			claim Claim
		}{
			{"a phase worker's claim", queuedClaim(), startTask(testToken, 3, 1, 1), startTask(testToken, 15, 2, 2)},
			{"a request of no entry", rootClaim(), startTask(rootToken, 3, 1, 1), startTask(rootToken, 15, 2, 0)},
			{"a root architect's wake task, of no entry", rootClaim(), wakeTask(3, 2), startTask(rootToken, 15, 2, 2)},
		} {
			t.Run(held.name+"/"+c.name, func(t *testing.T) {
				h := newHarnessOf(t, c.claim)
				held.hold(h, c.old)
				heldUnconfirmed(h, c.old)

				_ = h.handle(c.newer)

				bringUp(h)

			})
		}
	}
}

func TestAStartReleasesTheHeldTaskUnlessItsOwnTaskSupersedesIt(t *testing.T) {
	t.Parallel()
	held, newer, noEntry := startTask(rootToken, 3, 1, 1), startTask(rootToken, 15, 2, 2), startTask(rootToken, 15, 2, 0)
	for _, c := range []struct {
		name  string
		first string
	}{
		{"a start of a newer entry", &newer, newer.ID},
		{"a start that carries no task", nil, held.ID},
		{"a start of no entry", &noEntry, held.ID},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := unheardRootTask(t, held)
			if err := h.m.StartedBy(h.ctx, 15, c.task); err != nil {
				t.Fatalf("record the start: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if c.task != nil {
			}

			if c.first == newer.ID {
				if lines := h.logs.lines("the start's own task supersedes the held task", "held="+held.ID); len(lines) != 1 {
					t.Fatalf("logged %v, want one line naming the held task the start does not send", lines)
				}
			}
		})
	}
}

func TestAnEntrysTaskRefusedBehindAWakesTaskIsSentOnceTheWakesTurnEnds(t *testing.T) {
	t.Parallel()
	for _, held := range holdings {
		t.Run(held.name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			wake, entry := wakeTask(3, 2), startTask(rootToken, 15, 2, 2)
			held.hold(h, wake)
			bringUp(h)

			takeTurn(h, wake.ID)
			h.must(entry)

		})
	}
}

func TestAStartSendsAHeldWakeTaskBeforeItsOwnTask(t *testing.T) {
	t.Parallel()
	wake := wakeTask(3, 2)
	for _, c := range []struct {
		name string
	}{
		{"a start of an entry of the wake's run", startTask(rootToken, 15, 2, 2)},
		{"a start of the run after the wake's", startTask(rootToken, 15, 3, 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := unheardRootTask(t, wake)
			if err := h.m.StartedBy(h.ctx, c.task.Row, &c.task); err != nil {
				t.Fatalf("record the start: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if lines := h.logs.lines("the start's own task supersedes the held task"); len(lines) != 0 {
				t.Fatalf("logged %v, want no held task passed over for a wake's", lines)
			}

			takeTurn(h, wake.ID)
			h.must(c.task)
		})
	}
}
