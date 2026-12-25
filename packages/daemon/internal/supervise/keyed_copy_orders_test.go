package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func keyedCopyRefusal(h *harness, sequence uint64, carried string) RequestTurnOutcome {
	return RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: sequence, Refused: true,
		Message: "Oh My Pi ended this run with no reply and sent no provider request for it", Unprompted: true, Carried: carried}
}

func keyedCopyRelaunched(h *harness) (taskPublish, taskPublish) {
	h.t.Helper()
	before := h.tasks.all()
	earlier := before[len(before)-1]
	h.must(StreamTurnStart{Claim: h.token})
	h.observe(runtime.Gone)
	h.relaunched()
	sent := h.tasks.all()
	newer := sent[len(sent)-1]
	p := h.pending()
	if len(sent) != len(before)+1 || newer.Message == earlier.Message || newer.DedupeKey == earlier.DedupeKey || newer.EventID == "" ||
		p.EventID != newer.EventID || p.EarlierEventID != earlier.EventID || p.EarlierPublishKey != earlier.DedupeKey {
		h.t.Fatalf("setup: after the relaunch the claim published %+v and holds %+v; want a newer copy of new text under a new key, and the copy %s under %s as the earlier one",
			sent[len(before):], p, earlier.EventID, earlier.DedupeKey)
	}
	return earlier, newer
}

func keyedCopyRefuseEarlier(t *testing.T, h *harness, earlier taskPublish, reportFirst bool) {
	t.Helper()
	before := h.pending()
	published := len(h.tasks.all())
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamCardTaken{Claim: h.token, EventID: earlier.EventID})
	refused := keyedCopyRefusal(h, 1, earlier.DedupeKey)
	if reportFirst {
		h.must(refused)
		h.must(StreamTurnEnd{Claim: h.token})
	} else {
		h.must(StreamTurnEnd{Claim: h.token})
		h.must(refused)
	}
	p := h.claim().Pending
	if p == nil || p.ID != before.ID || !p.ConfirmedAt.IsZero() || p.Ran || p.ProviderErrorRetries != before.ProviderErrorRetries+1 || !h.armed(TimerPromptRetry) {
		t.Fatalf("FAIL earlier-copy-refused: the turn took the earlier copy %s of %s under key %s (delivery id %s) and its plugin refused it naming that key; the claim holds %+v, prompt retry armed %t; want %s kept unconfirmed with one more charged retry (%d before)",
			earlier.EventID, before.ID, earlier.DedupeKey, before.ID, p, h.armed(TimerPromptRetry), before.ID, before.ProviderErrorRetries)
	}
	if err := h.fireNow(TimerPromptRetry); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	if sent := h.tasks.all(); len(sent) != published+1 || sent[len(sent)-1].Payload["delivery_id"] != before.ID || sent[len(sent)-1].EventID == earlier.EventID {
		t.Fatalf("after the wait the claim published %+v, want one new copy of %s", sent[published:], before.ID)
	}
}

func TestARefusalOfTheEarlierCopyUnderARenewedKeyLeavesTheTaskOwed(t *testing.T) {
	t.Parallel()
	for _, reportFirst := range []bool{true, false} {
		name := map[bool]string{true: "the report before the turn's end", false: "the report after the turn's end"}[reportFirst]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.silentTurns = true
			h.reach(StateReady)
			publishedTask(h, "row-1")
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			h.must(keyedCopyRefusal(h, 1, "row-1"))
			h.must(StreamTurnEnd{Claim: h.token})
			if p := h.claim().Pending; p == nil || p.ID != "row-1" || !p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != 1 || !h.armed(TimerPromptRetry) {
				t.Fatalf("setup: the first refusal of row-1 left %+v, retry armed %t; want row-1 kept with one charged retry", p, h.armed(TimerPromptRetry))
			}
			if err := h.fireNow(TimerPromptRetry); err != nil {
				t.Fatal(err)
			}
			h.m.Wait()
			earlier, newer := keyedCopyRelaunched(h)
			if earlier.DedupeKey == "row-1" || !strings.HasPrefix(earlier.DedupeKey, "row-1.") {
				t.Fatalf("setup: the provider-error retry went under %q; this case needs a renewed key unlike the delivery id row-1", earlier.DedupeKey)
			}
			t.Logf("the retry copy %s went under the renewed key %s, unlike the delivery id row-1; the newer copy %s went under %s", earlier.EventID, earlier.DedupeKey, newer.EventID, newer.DedupeKey)
			keyedCopyRefuseEarlier(t, h, earlier, reportFirst)
		})
	}
}

func TestARefusalOfTheEarlierCopyUnderTheDeliveryIDLeavesTheTaskOwed(t *testing.T) {
	t.Parallel()
	for _, reportFirst := range []bool{true, false} {
		name := map[bool]string{true: "the report before the turn's end", false: "the report after the turn's end"}[reportFirst]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.silentTurns = true
			h.reach(StateReady)
			publishedTask(h, "row-1")
			earlier, _ := keyedCopyRelaunched(h)
			if earlier.DedupeKey != "row-1" {
				t.Fatalf("setup: the first copy went under %q, want the delivery id row-1", earlier.DedupeKey)
			}
			keyedCopyRefuseEarlier(t, h, earlier, reportFirst)
		})
	}
}

type keyedCopyState struct {
	id, eventID, publishKey string
	confirmedAt             time.Time
	ran                     bool
	retries                 int
	note                    string
	budgets                 Budgets
	retryArmed              bool
	published               int
}

func keyedCopyStateOf(h *harness) keyedCopyState {
	h.t.Helper()
	p := h.pending()
	return keyedCopyState{id: p.ID, eventID: p.EventID, publishKey: p.PublishKey, confirmedAt: p.ConfirmedAt, ran: p.Ran,
		retries: p.ProviderErrorRetries, note: p.ProviderErrorNote, budgets: h.budgets(), retryArmed: h.armed(TimerPromptRetry),
		published: len(h.tasks.all())}
}

func TestARefusalUnderAnotherPublicationsKeyChangesNothingOfTheTask(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name, carried string
		changes       bool
	}{
		{"the key of the publication taken in the turn before", "row-0", false},
		{"the key of the publication this turn took", "row-1", true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			publishedTask(h, "row-0")
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			h.must(StreamTurnEnd{Claim: h.token})
			if p := h.claim().Pending; p != nil {
				t.Fatalf("setup: the answered turn of row-0 left %+v pending, want row-0 retired", p)
			}
			h.silentTurns = true
			publishedTask(h, "row-1")
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			before := keyedCopyStateOf(h)
			h.must(keyedCopyRefusal(h, 2, arm.carried))
			p := h.claim().Pending
			if p == nil {
				t.Fatalf("the refusal naming %s retired row-1, want it pending", arm.carried)
			}
			after := keyedCopyStateOf(h)
			if changed := after != before; changed != arm.changes {
				t.Fatalf("the refusal naming %s moved row-1 from %+v to %+v; want a change: %t", arm.carried, before, after, arm.changes)
			}
			if arm.changes && (!after.confirmedAt.IsZero() || after.retries != before.retries+1 || !after.retryArmed) {
				t.Fatalf("the refusal naming row-1's own key left %+v, want row-1 unconfirmed with one charged retry and the wait armed", after)
			}
			h.must(StreamTurnEnd{Claim: h.token})
			if arm.changes {
				return
			}
			if p := h.claim().Pending; p != nil || h.armed(TimerPromptRetry) || len(h.tasks.all()) != before.published {
				t.Fatalf("after the turn's end the claim holds %+v, prompt retry armed %t, published %d; want row-1 retired as the turn's end alone leaves it, with nothing armed or sent",
					p, h.armed(TimerPromptRetry), len(h.tasks.all()))
			}
		})
	}
}
