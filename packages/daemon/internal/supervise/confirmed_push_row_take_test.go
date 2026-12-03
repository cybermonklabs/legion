package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestRestoredAcknowledgedPushRowStaysOnPushPath(t *testing.T) {
	t.Parallel()
	for _, offer := range []struct {
		name string
		run  func(*takeHarness)
	}{
		{"hello", func(h *takeHarness) { h.connect() }},
		{"sweep", func(h *takeHarness) {
			h.conns.Register(h.token, h.conn)
			h.observe(runtime.Alive)
		}},
	} {
		t.Run(offer.name, func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				contract int
			}{
				{"switch off", 0},
				{"switch on", testTakeContract},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := newBareTakeHarness(t)
					h.deps.TaskTakeContract = tc.contract
					h.manualTakes()
					c := fixture(StateIdle)
					c.PluginContract = testTakeContract
					c.Pending.DeliveredAt, c.Pending.MarkedBy, c.Pending.Prompted = epoch, c.Pending.ID, true
					c.Pending.News, c.Pending.Carried = []byte(newsOnlyNews), []byte(newsOnlyNews)
					h.restore(c)

					// The worker is already in the acknowledged prompt's turn; the new daemon
					// has not seen its start frame.
					h.conn.SetStreaming(true)
					offer.run(h)
					if p := h.pending(); p.ID != c.Pending.ID || p.Number != 0 || p.ConfirmedAt.IsZero() {
						t.Errorf("after first offer: row %q number=%d confirmed=%t; want confirmed push row %q", p.ID, p.Number, !p.ConfirmedAt.IsZero(), c.Pending.ID)
					}
					if writes := h.taskValues().written(); len(writes) != 0 {
						t.Errorf("after first offer: task value writes = %+v; want none", writes)
					}

					h.must(StreamTurnStart{Claim: h.token})
					h.conn.SetStreaming(false)
					h.must(StreamTurnEnd{Claim: h.token})
					h.wantState(StateIdle)
					if p := h.claim().Pending; p != nil {
						t.Errorf("after turn end: pending row %q number=%d; want no pending row", p.ID, p.Number)
					}
					if v, ok := h.taskValues().value(h.token); ok {
						t.Errorf("after turn end: task value = %+v; want none", v)
					}
				})
			}
		})
	}
}

func TestRestoredHeldPushPromptIsResentUnderItsOriginalID(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := fixture(StateReady)
	c.PluginContract = testTakeContract
	h.restore(c)
	gated := newGatedConn()
	gated.FailPrompt(unansweredPrompt)
	h.conns.Register(h.token, gated)
	// Start at the send of a push row; the worker can now take numbered rows.
	h.m.mu.Lock()
	err := h.m.startSend(h.ctx, gated)
	h.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	sent := testwait.Receive(t, "the first prompt", gated.entered)
	if p := h.store.load(h.token).Pending; !p.Prompted {
		t.Error("the send reached Prompt before the store recorded Prompted")
	}
	release := gated.HoldCompact()
	t.Cleanup(release)
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	testwait.Eventually(t, "the compaction holds the prompt in flight", func() bool {
		return h.m.View().Claim.Compacting && gated.CompactsHeld() != 0
	})
	gated.release <- struct{}{}
	h.m.Wait()
	if p := h.store.load(h.token).Pending; p.ID != sent || !p.DeliveredAt.IsZero() || !p.Prompted {
		t.Errorf("before restart, stored row %q prompted=%t acknowledged=%t; want %q marked prompted but not acknowledged",
			p.ID, p.Prompted, !p.DeliveredAt.IsZero(), sent)
	}
	release()
	if err := testwait.Receive(t, "the compaction result", compacted); err != nil {
		t.Fatal(err)
	}

	h.restart()
	h.connect()
	if p := h.pending(); p.ID != sent || p.Number != 0 {
		t.Fatalf("after first offer, row %q number=%d; want unnumbered push row %q", p.ID, p.Number, sent)
	}
	if prompts := h.conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != sent {
		t.Fatalf("after first offer, prompts = %+v; want one retry under %q", prompts, sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent, AgentInvoked: true})
	if p := h.claim().Pending; p != nil {
		t.Errorf("after turn end, pending = %+v; want no pending row", p)
	}
	if v, ok := h.taskValues().value(h.token); ok {
		t.Errorf("after turn end, task value = %+v; want none", v)
	}
	if writes := h.taskValues().written(); len(writes) != 0 {
		t.Errorf("task value writes = %+v; want none", writes)
	}
}
