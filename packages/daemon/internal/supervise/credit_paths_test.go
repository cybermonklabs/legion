package supervise

import (
	"bytes"
	"slices"
	"testing"
)

// The news a take credits is the news the message it took carried (Delivery.Carried), written
// where the listener stored that message (taskPublished) and fixed by the take (confirmCarrying);
// the clean end of the turn that took it makes the credit final (Delivery.Ran, MarkDeliveryRan).
// A new rendering goes in a new copy; an unchanged rendering repeats the first message. In
// either case, taking the first card must not credit any news the first message did not carry.
//
// Each row is one place a card can be taken: folded in between runs, steered into a running run,
// replayed to a restarted daemon from the shim's backlog, and taken while another publish of it
// is still in flight. In each, the task is published, its take bound passes with no take, and the
// bound publishes it again, with a changed or an unchanged rendering. Both credit the news of
// the first message, the one the agent took, and the turn's clean end makes that credit final.
func TestEachPlaceATaskIsTakenCreditsTheNewsItsMessageCarried(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	publishedTwice := func(t *testing.T, moved bool, gate func(h *harness)) (*harness, string) {
		t.Helper()
		answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
		h := newsHarness(t, answer)
		h.reach(StateReady)
		h.must(tc.start)
		first := h.tasks.all()[0].EventID
		if first == "" {
			t.Fatal("the first publish stored no message")
		}
		if moved {
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
		}
		if gate != nil {
			gate(h)
			h.clock.Advance(testRPC)
			return h, first
		}
		h.advance(testRPC)
		wantNewsRepublication(t, h, tc, moved)
		return h, first
	}

	for _, place := range []struct {
		name string
		take func(t *testing.T, moved bool) *harness
	}{
		{
			name: "a card folded in between runs",
			take: func(t *testing.T, moved bool) *harness {
				h, first := publishedTwice(t, moved, nil)
				h.must(StreamCardTaken{Claim: testToken, EventID: first})
				h.must(StreamTurnStart{Claim: testToken})
				return h
			},
		},
		{
			name: "a card steered into a running run",
			take: func(t *testing.T, moved bool) *harness {
				h, first := publishedTwice(t, moved, nil)
				h.must(StreamTurnStart{Claim: testToken})
				h.must(StreamCardTaken{Claim: testToken, EventID: first})
				return h
			},
		},
		{
			name: "a card the backlog replays to a restarted daemon",
			take: func(t *testing.T, moved bool) *harness {
				h, first := publishedTwice(t, moved, nil)
				h.restart()
				h.connect()
				h.must(StreamTurnStart{Claim: testToken})
				h.must(StreamCardTaken{Claim: testToken, EventID: first})
				return h
			},
		},
		{
			name: "a card taken while another publish is in flight",
			take: func(t *testing.T, moved bool) *harness {
				var gate *publishGate
				h, first := publishedTwice(t, moved, func(h *harness) { gate = h.tasks.holdPublishes() })
				waitFor(t, "the second publish at the gate", gate.entered)
				for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamCardTaken{Claim: testToken, EventID: first}} {
					if err := h.m.Handle(h.ctx, ev); err != nil {
						t.Fatalf("handle %T: %v", ev, err)
					}
				}
				gate.release <- struct{}{}
				h.settle(h.m)
				wantNewsRepublication(t, h, tc, moved)
				return h
			},
		},
	} {
		for _, moved := range []bool{false, true} {
			name := place.name + "/control: the publish renders the same news"
			if moved {
				name = place.name + "/the publish renders moved news"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := place.take(t, moved)
				first := tc.start.News
				id := h.pending().ID
				stored, confirmed := h.store.lastConfirmed(testToken)
				if !confirmed || stored.ID != id {
					t.Fatalf("no write of the delivery %s held its take (last confirmed write %+v): this case proves nothing", id, stored)
				}
				if pending := h.pending(); !bytes.Equal(pending.Carried, first) {
					t.Fatalf("the pending task credits %s after the publish answered, want the taken message's %s", pending.Carried, first)
				}
				if !bytes.Equal(stored.Carried, first) {
					t.Fatalf("the take credited %s; the message the agent took carried %s, which it must credit", stored.Carried, first)
				}

				h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", Generation: h.generation()})
				h.must(StreamTurnEnd{Claim: testToken})
				log := h.store.deliveryLog()
				if ran, retired := slices.Index(log, "ran "+id), slices.Index(log, "retire "+id); ran < 0 || retired < ran {
					t.Fatalf("delivery writes %v, want the turn's clean end to mark %s ran, which makes its credit final, before retiring it", log, id)
				}
			})
		}
	}
}
