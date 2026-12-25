package supervise

import (
	"slices"
	"strings"
	"testing"
)

type keyedReplay struct {
	refusal RequestTurnOutcome
	first   taskPublish
	retry   taskPublish
	clean   RequestTurnOutcome
	closed  Claim
	log     int
}

func keyedReplayAnsweredRetry(t *testing.T) (*harness, keyedReplay) {
	t.Helper()
	h := newHarness(t)
	h.silentTurns = true
	h.reach(StateReady)
	publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	refusal := keyedCopyRefusal(h, 1, "row-1")
	h.must(refusal)
	h.must(StreamTurnEnd{Claim: h.token})
	if p := h.claim().Pending; p == nil || p.ID != "row-1" || !p.ConfirmedAt.IsZero() || p.Ran || p.ProviderErrorRetries != 1 || !h.armed(TimerPromptRetry) {
		t.Fatalf("setup: the first refusal of row-1 left %+v, prompt retry armed %t; want row-1 kept unconfirmed with one charged retry", p, h.armed(TimerPromptRetry))
	}
	if err := h.fireNow(TimerPromptRetry); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	sent := h.tasks.all()
	if len(sent) != 2 || sent[0].EventID == "" || sent[1].EventID == "" || sent[0].EventID == sent[1].EventID ||
		sent[0].DedupeKey != "row-1" || sent[1].DedupeKey != "row-1."+sent[0].EventID || sent[1].Payload["delivery_id"] != "row-1" {
		t.Fatalf("setup: after the first refusal the claim published %+v; want row-1 under its own key, then its one retry under the renewed key row-1.<first event> as a new event", sent)
	}
	first, retry := sent[0], sent[1]
	h.silentTurns = false
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})
	closed := h.store.load(h.token)
	log := h.store.deliveryLog()
	if p := h.claim().Pending; p != nil || closed.Pending != nil || !slices.Contains(log, "retire row-1") || h.armed(TimerPromptRetry) || len(h.tasks.all()) != 2 {
		t.Fatalf("setup: the answered turn that took retry %s left %+v in the machine and %+v in the store, delivery writes %v, prompt retry armed %t, %d publications; want row-1 retired with nothing armed and its two copies only",
			retry.EventID, p, closed.Pending, log, h.armed(TimerPromptRetry), len(h.tasks.all()))
	}
	clean := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2, Unprompted: true, Carried: retry.DedupeKey}
	t.Logf("row-1 went as %s under %s, was refused at sequence 1 naming %s, went again as %s under %s, and that turn answered and retired it; its clean report (sequence 2, carried %s) is held",
		first.EventID, first.DedupeKey, refusal.Carried, retry.EventID, retry.DedupeKey, clean.Carried)
	return h, keyedReplay{refusal: refusal, first: first, retry: retry, clean: clean, closed: closed, log: len(log)}
}

func keyedReplayStillClosed(t *testing.T, h *harness, r keyedReplay, when string) {
	t.Helper()
	stored := h.store.load(h.token)
	writes := h.store.deliveryLog()[r.log:]
	p := h.claim().Pending
	armed := h.armed(TimerPromptRetry)
	published := len(h.tasks.all())
	if p == nil && stored.Pending == nil && !armed && published == 2 && len(writes) == 0 &&
		stored.CompletedPhase == r.closed.CompletedPhase && stored.GivenEntry == r.closed.GivenEntry && stored.ServedEntry == r.closed.ServedEntry &&
		stored.RetirementRestore == nil {
		return
	}
	third := "none"
	if armed {
		if err := h.fireNow(TimerPromptRetry); err != nil {
			t.Fatal(err)
		}
		h.m.Wait()
		if sent := h.tasks.all(); len(sent) > 2 {
			last := sent[len(sent)-1]
			third = last.EventID + " under " + last.DedupeKey
		}
	}
	t.Fatalf("FAIL replayed-refusal-restored-retry: %s, the replay of the refusal already applied to row-1 (generation %d, sequence %d, carried %s) left the machine holding %+v and the store %+v, delivery writes %v after the retirement, prompt retry armed %t, %d publications before the wait and a third copy %s once it fired; want row-1 retired after its answered retry %s (%s): nothing pending, nothing written or armed, no third copy, and the completion %+v, given %d, served %d unchanged (now %+v, %d, %d)",
		when, r.refusal.Generation, r.refusal.Sequence, r.refusal.Carried, p, stored.Pending, writes, armed, published, third, r.retry.EventID, r.retry.DedupeKey,
		r.closed.CompletedPhase, r.closed.GivenEntry, r.closed.ServedEntry, stored.CompletedPhase, stored.GivenEntry, stored.ServedEntry)
}

func TestAReplayedRefusalBeforeTheRetrysCleanReportLeavesTheRetryRetired(t *testing.T) {
	t.Parallel()
	h, r := keyedReplayAnsweredRetry(t)
	h.must(r.refusal)
	keyedReplayStillClosed(t, h, r, "before the retry's clean report")
	h.must(r.clean)
	keyedReplayStillClosed(t, h, r, "after the retry's clean report followed the replay")
}

func TestAReplayedRefusalAfterTheRetrysCleanReportLeavesTheRetryRetired(t *testing.T) {
	t.Parallel()
	h, r := keyedReplayAnsweredRetry(t)
	h.must(r.clean)
	keyedReplayStillClosed(t, h, r, "after the retry's clean report, before the replay")
	h.must(r.refusal)
	keyedReplayStillClosed(t, h, r, "after the retry's clean report")
}

func TestANewRefusalOfTheAnsweredRetryRestoresItsTask(t *testing.T) {
	t.Parallel()
	h, r := keyedReplayAnsweredRetry(t)
	refused := keyedCopyRefusal(h, 2, r.retry.DedupeKey)
	h.must(refused)
	p := h.claim().Pending
	stored := h.store.load(h.token)
	if p == nil || p.ID != "row-1" || !p.ConfirmedAt.IsZero() || p.Ran || p.ProviderErrorRetries != 2 || !h.armed(TimerPromptRetry) ||
		stored.Pending == nil || stored.Pending.ID != "row-1" || len(h.tasks.all()) != 2 {
		t.Fatalf("control: a new refusal (sequence 2) naming the answered retry's key %s, before that turn's clean report, left the machine holding %+v and the store %+v, prompt retry armed %t, %d publications; want row-1 restored unconfirmed with its second charged retry and the wait armed",
			r.retry.DedupeKey, p, stored.Pending, h.armed(TimerPromptRetry), len(h.tasks.all()))
	}
	if err := h.fireNow(TimerPromptRetry); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	sent := h.tasks.all()
	if len(sent) != 3 || sent[2].Payload["delivery_id"] != "row-1" || sent[2].EventID == "" || sent[2].EventID == r.retry.EventID ||
		!strings.HasPrefix(sent[2].DedupeKey, "row-1.") || sent[2].DedupeKey == r.retry.DedupeKey {
		t.Fatalf("control: after the wait the claim published %+v; want one third copy of row-1 under a key renewed past %s", sent[2:], r.retry.DedupeKey)
	}
	t.Logf("control: the new refusal restored row-1, and its third copy went as %s under %s", sent[2].EventID, sent[2].DedupeKey)
}
