package supervise

import (
	"errors"
	"testing"
)

func TestRestoredConfirmedPushRowStaysOnPushPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		newsFirst bool
	}{
		{"news before mid-turn hello", true},
		{"news after mid-turn hello", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareTakeHarness(t)
			withWaits(&h.deps)
			h.manualTakes()
			c := fixture(StateWorking)
			c.PluginContract = testTakeContract
			c.Pending.Generation, c.Pending.Entry, c.GivenEntry = 7, 4, 4
			h.restore(c)

			news := newsAloneTask(h.token, 46, c.Pending.Generation, c.Pending.Phase)
			deliverNews := func() {
				t.Helper()
				if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
					t.Fatalf("news delivery = %v, want ErrDeliveryPending", err)
				}
				if p := h.pending(); p.ID != c.Pending.ID || p.Number != 0 || p.ConfirmedAt.IsZero() || p.taken() {
					t.Errorf("after news: row %q number=%d confirmed=%t taken=%t; want confirmed push row %q",
						p.ID, p.Number, !p.ConfirmedAt.IsZero(), p.taken(), c.Pending.ID)
				}
			}
			if tc.newsFirst {
				deliverNews()
			}
			h.helloOf(true, true)
			if !tc.newsFirst {
				deliverNews()
			}
			h.wantState(StateWorking)

			h.must(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			got := h.claim()
			if got.Pending != nil || got.ServingGeneration != c.Pending.Generation || got.ServedEntry != c.Pending.Entry {
				t.Errorf("after turn end: pending=%+v served run=%d entry=%d; want no row, served run=%d entry=%d",
					got.Pending, got.ServingGeneration, got.ServedEntry, c.Pending.Generation, c.Pending.Entry)
			}
			h.advance(turnStartBound)
			h.wantBudgets(Budgets{})
			h.wantCharges()
		})
	}
}
