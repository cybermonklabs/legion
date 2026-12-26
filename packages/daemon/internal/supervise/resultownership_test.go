package supervise

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestAFullIssuedHistoryKeepsAHeldOldResult(t *testing.T) {
	h := readyHarness(t)
	h.openUpdate(testRound, testReasons)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.conn.FailPrompt(promptRefusal(agentRefusal))
	for range maxIssuedSends - 2 {
		h.observe(runtime.Alive)
	}
	sent := h.prompts()
	c := h.store.load(h.token)
	if len(sent) != maxIssuedSends || c.Pending == nil || len(c.Pending.IssuedSends) != maxIssuedSends ||
		c.Pending.AnsweredFailures != maxIssuedSends-2 {
		t.Fatalf("setup: prompts=%d pending=%+v, want a full history with two unanswered sends", len(sent), c.Pending)
	}
	old := sent[1]
	if !slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool {
		return s.Request == old.SendID && !s.Answered && !s.ResultApplied
	}) {
		t.Fatalf("setup: send 2 is not unanswered in %+v", c.Pending.IssuedSends)
	}
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	committed := false
	s.delivery = func(d Delivery) error {
		if committed {
			return nil
		}
		if err := s.memStore.PutDelivery(h.ctx, h.token, d); err != nil {
			t.Fatalf("setup: recording send 33: %v", err)
		}
		committed = true
		return errBoom
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: send recording and settlement returned %v with %q unread", err, h.m.rereadOwed)
	}
	c = h.store.load(h.token)
	if !committed || len(h.prompts()) != maxIssuedSends || s.reads != 1 || c.Pending == nil ||
		len(c.Pending.IssuedSends) != maxIssuedSends || c.Pending.IssuedSends[0].Request != old.SendID ||
		slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == sent[0].SendID }) {
		t.Fatalf("setup: lost send-record reply committed=%t prompts=%d reads=%d pending=%+v", committed, len(h.prompts()), s.reads, c.Pending)
	}
	r := StreamPromptResult{Claim: h.token, DeliveryID: old.DeliveryID, SendID: old.SendID,
		AgentInvoked: true, Error: "overloaded", HTTPStatus: 529}
	h.must(r)
	if len(h.m.resultReceipts) != 1 || h.m.resultReceipts[0].result.SendID != old.SendID ||
		h.m.resultReceipts[0].phase != resultReceived {
		t.Fatalf("setup: the unread result for send 2 was not retained: %+v", h.m.resultReceipts)
	}
	s.delivery, s.full, s.read = nil, nil, nil
	h.advance(testProbe)
	h.advance(testProbe)
	h.must(r)
	c = h.store.load(h.token)
	if c.Pending == nil || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 || c.Budgets.PromptFailures != 0 {
		t.Fatalf("held old result accounting: run=%d budgets=%+v pending=%+v, want one provider run, one retry and no silence", c.ProviderErrorRun, c.Budgets, c.Pending)
	}
	if told, err := h.m.PodUpdateTold(h.ctx, testRound); !told || err != nil {
		t.Fatalf("accounted old result leaves PodUpdateTold told=%t err=%v, want told=true and err=nil", told, err)
	}
}

func TestAnEarlierResultOwnsItsStagesInALaterLostReply(t *testing.T) {
	h, s, first := resultRecoveryHarness(t)
	h.advance(0)
	h.advance(testProbe)
	first.AgentInvoked, first.Error, first.HTTPStatus = true, "overloaded", 529
	second := first
	second.SendID = h.prompts()[0].SendID
	if first.SendID == second.SendID || h.claim().Handshake.ConfirmedAt.IsZero() == false || !h.pending().ConfirmedAt.IsZero() {
		t.Fatalf("setup: distinct unconfirmed sends: first=%s second=%s claim=%+v", first.SendID, second.SendID, h.claim())
	}
	s.full = func(Claim, Delivery) error { return errBoom }
	if err := h.handle(first); !errors.Is(err, errBoom) {
		t.Fatalf("setup: result A returned %v, want its unfinished full write", err)
	}
	c := h.store.load(h.token)
	if c.ProviderErrorRun != 0 || c.Pending == nil || c.Pending.ProviderErrorRetries != 0 ||
		h.claim().ProviderErrorRun != 1 || h.pending().ProviderErrorRetries != 1 {
		t.Fatalf("setup: result A stored run=%d pending=%+v, want 0/0 stored and 1/1 live", c.ProviderErrorRun, c.Pending)
	}
	preliminary, committed := 0, false
	s.full = func(c Claim, d Delivery) error {
		if c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
			preliminary++
		}
		if c.ProviderErrorRun == 2 && d.ProviderErrorRetries == 2 && !committed {
			if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
				t.Fatalf("setup: committing result B's combined write: %v", err)
			}
			committed = true
		}
		return errBoom
	}
	if err := h.handle(second); !errors.Is(err, errBoom) {
		t.Fatalf("setup: result B returned %v, want its lost combined-write reply", err)
	}
	c = h.store.load(h.token)
	if preliminary < 2 || !committed || c.ProviderErrorRun != 2 || c.Pending == nil || c.Pending.ProviderErrorRetries != 2 {
		t.Fatalf("setup: preliminary failures=%d committed=%t run=%d pending=%+v, want two preliminary failures and 2/2 committed", preliminary, committed, c.ProviderErrorRun, c.Pending)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: result B's repair returned %v with %q unread", err, h.m.rereadOwed)
	}
	h.must(first)
	s.full, s.read = nil, nil
	h.advance(testProbe)
	h.advance(testProbe)
	c = h.store.load(h.token)
	if c.Pending == nil {
		t.Fatalf("replaying only A lost the pending task, want provider run 2 and retries 2")
	}
	if c.ProviderErrorRun != 2 || c.Pending.ProviderErrorRetries != 2 {
		t.Fatalf("replaying only A after B's lost reply stored provider run=%d retries=%d, want 2/2", c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
	}
}

func TestACompletedResultResetPreservesLaterFailures(t *testing.T) {
	t.Run("silent-run", func(t *testing.T) {
		h := readyHarness(t)
		h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
		first := h.prompts()[0]
		h.openUpdate(testRound, testReasons)
		s := &resultCheckpointStore{memStore: h.store}
		h.m.deps.Store = s
		takebacks := 0
		s.delivery = func(Delivery) error {
			takebacks++
			if takebacks == 1 {
				return errBoom
			}
			return nil
		}
		r := StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID,
			Error: agentRefusal, Outcome: runtime.OutcomeNoTurnRun}
		if err := h.handle(r); !errors.Is(err, errBoom) {
			t.Fatalf("setup: result A returned %v, want its delivery-only takeback error", err)
		}
		c := h.store.load(h.token)
		if takebacks != 1 || c.Pending == nil || c.Budgets.PromptFailures != 0 || c.Pending.AnsweredFailures != 1 ||
			!slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == r.SendID && s.Answered }) {
			t.Fatalf("setup: result A takebacks=%d budgets=%+v pending=%+v, want its answer and silence reset committed", takebacks, c.Budgets, c.Pending)
		}
		s.delivery = nil
		h.observe(runtime.Alive)
		prompts := h.prompts()
		if len(prompts) != 2 || prompts[1].SendID == first.SendID {
			t.Fatalf("setup: result A was not followed by a distinct send B: %+v", prompts)
		}
		h.advance(testRPC)
		c = h.store.load(h.token)
		if c.Budgets.PromptFailures != 1 || c.Pending == nil || c.Pending.AnsweredFailures != 1 {
			t.Fatalf("setup: send B's genuine silence stored budgets=%+v pending=%+v, want one silent failure", c.Budgets, c.Pending)
		}
		h.store.fail("PutClaim", checkRefusal())
		s.read = func() (bool, error) { return false, errBoom }
		if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil || h.m.rereadOwed == "" {
			t.Fatalf("setup: told=%t err=%v unread=%q, want a refused told mark", told, err, h.m.rereadOwed)
		}
		h.store.fail("PutClaim", nil)
		h.advance(0)
		if s.reads != 1 || h.m.rereadOwed == "" {
			t.Fatalf("setup: reads=%d unread=%q, want a failed deferred read", s.reads, h.m.rereadOwed)
		}
		h.must(r)
		s.read = nil
		h.advance(testProbe)
		h.advance(testProbe)
		if c := h.store.load(h.token); c.Budgets.PromptFailures != 1 {
			t.Fatalf("replaying A's committed reset stored PromptFailures=%d, want 1 for B's genuine silence", c.Budgets.PromptFailures)
		}
	})

	t.Run("provider-run", func(t *testing.T) {
		h, s, first, second := ownershipWorkingResults(t)
		h.pluginTurn(1, true, 529)
		if c := h.store.load(h.token); c.ProviderErrorRun != 1 || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("setup: clean A starts with run=%d pending=%+v, want one prior provider error and no confirmation", c.ProviderErrorRun, c.Pending)
		}
		refused := 0
		s.full = func(_ Claim, d Delivery) error {
			if !d.ConfirmedAt.IsZero() {
				refused++
				return checkRefusal()
			}
			return nil
		}
		if err := h.handle(first); err == nil {
			t.Fatalf("setup: clean A's confirmation was not refused")
		}
		c := h.store.load(h.token)
		if refused != 1 || c.ProviderErrorRun != 0 || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || s.reads != 1 {
			t.Fatalf("setup: clean A refused=%d reads=%d run=%d pending=%+v, want its reset committed and confirmation refused", refused, s.reads, c.ProviderErrorRun, c.Pending)
		}
		s.full = nil
		h.advance(testProbe)
		second.Error, second.HTTPStatus = "overloaded", 529
		h.must(second)
		c = h.store.load(h.token)
		if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 || !c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("setup: provider result B stored run=%d pending=%+v, want a new run and retry at 1", c.ProviderErrorRun, c.Pending)
		}
		h.store.fail("PutClaim", checkRefusal())
		s.read = func() (bool, error) { return false, errBoom }
		if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil || h.m.rereadOwed == "" {
			t.Fatalf("setup: told=%t err=%v unread=%q, want A replayed in a later unread episode", told, err, h.m.rereadOwed)
		}
		h.store.fail("PutClaim", nil)
		h.must(first)
		s.read = nil
		h.advance(0)
		h.advance(testProbe)
		if c := h.store.load(h.token); c.ProviderErrorRun != 1 {
			t.Fatalf("replaying A's committed reset stored ProviderErrorRun=%d, want 1 for B's new run", c.ProviderErrorRun)
		}
	})

	t.Run("provider-run-zero-reset", func(t *testing.T) {
		h, s, first, _ := ownershipWorkingResults(t)
		h.store.fail("MarkDeliveryRan", checkRefusal())
		if err := h.handle(first); err == nil {
			t.Fatal("the clean result's ran mark was not refused")
		}
		c := h.store.load(h.token)
		if c.ProviderErrorRun != 0 || c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran {
			t.Fatalf("setup: zero reset and confirmation did not commit before the refused ran mark: %+v", c)
		}
		h.store.fail("MarkDeliveryRan", nil)
		h.advance(testProbe)
		h.pluginTurn(1, true, 529)
		h.store.fail("PutClaim", checkRefusal())
		s.read = func() (bool, error) { return false, errBoom }
		if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
			t.Fatalf("later told mark did not leave unread recovery: %v", err)
		}
		h.store.fail("PutClaim", nil)
		h.must(first)
		s.read = nil
		h.advance(2 * testProbe)
		if c := h.store.load(h.token); c.ProviderErrorRun != 1 {
			t.Fatalf("replaying the committed zero reset erased the later provider failure: run=%d, want 1", c.ProviderErrorRun)
		}
	})

	t.Run("provider-error-superseded-by-clean-reset", func(t *testing.T) {
		h, s, first, second := ownershipWorkingResults(t)
		first.Error, first.HTTPStatus = "overloaded", 529
		committed := false
		s.full = func(c Claim, d Delivery) error {
			if !committed && c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
				if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
					t.Fatal(err)
				}
				committed = true
			}
			return errBoom
		}
		if err := h.handle(first); !errors.Is(err, errBoom) || !committed {
			t.Fatalf("the provider result did not lose its committed reply: committed=%t err=%v", committed, err)
		}
		s.full = func(c Claim, _ Delivery) error {
			if c.ProviderErrorRun != 0 {
				return errBoom
			}
			return nil
		}
		h.must(second)
		if c := h.store.load(h.token); c.ProviderErrorRun != 0 || c.Pending == nil ||
			c.Pending.ProviderErrorRetries != 1 || !c.Pending.Ran || c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("the later clean result did not commit the reset and the earlier retry: %+v", c)
		}
		s.full = nil
		h.store.fail("PutClaim", checkRefusal())
		s.read = func() (bool, error) { return false, errBoom }
		if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
			t.Fatalf("later told mark did not leave unread recovery: %v", err)
		}
		h.store.fail("PutClaim", nil)
		h.must(first)
		s.read = nil
		h.advance(2 * testProbe)
		if c := h.store.load(h.token); c.ProviderErrorRun != 0 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
			t.Fatalf("the older provider result repeated after its committed clean reset: run=%d pending=%+v", c.ProviderErrorRun, c.Pending)
		}
	})

	t.Run("silent-run-capacity", func(t *testing.T) {
		h := readyHarness(t)
		h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
		s := &resultCheckpointStore{memStore: h.store}
		h.m.deps.Store = s
		for i := range maxIssuedSends + 1 {
			sent := h.prompts()[i]
			takebacks := 0
			s.delivery = func(Delivery) error {
				takebacks++
				if takebacks == 1 {
					return errBoom
				}
				return nil
			}
			r := StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
				Error: agentRefusal, Outcome: runtime.OutcomeNoTurnRun}
			if err := h.handle(r); !errors.Is(err, errBoom) {
				t.Fatalf("result %d returned %v, want its delivery-only takeback error", i, err)
			}
			c := h.store.load(h.token)
			if c.Pending == nil || c.Pending.AnsweredFailures != i+1 || c.Budgets.PromptFailures != 0 {
				t.Fatalf("result %d did not commit its answer/reset: %+v", i, c)
			}
			s.delivery = nil
			h.observe(runtime.Alive)
			got := h.prompts()
			if len(got) != i+2 || got[i+1].SendID == sent.SendID {
				t.Fatalf("completed origin %d prevented a distinct next send: %+v", i, got)
			}
			c = h.store.load(h.token)
			if c.Pending == nil || len(c.Pending.IssuedSends) > maxIssuedSends ||
				!slices.ContainsFunc(c.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == got[i+1].SendID }) {
				t.Fatalf("the distinct next send after origin %d was not durably bounded: %+v", i, c.Pending)
			}
		}
	})
}

func TestUncommittedResultNoticesDoNotBorrowLaterOwnership(t *testing.T) {
	t.Run("provider-notice", func(t *testing.T) {
		h, s, first, second := ownershipWorkingResults(t)
		notices := 0
		countNotices(&notices)(&h.m.deps)
		for sequence := uint64(1); sequence <= 5; sequence++ {
			h.pluginTurn(sequence, true, 529)
		}
		if c := h.store.load(h.token); c.ProviderErrorRun != 5 || notices != 0 {
			t.Fatalf("setup: provider run=%d notices=%d, want 5/0 before A", c.ProviderErrorRun, notices)
		}
		first.Error, first.HTTPStatus = "overloaded", 529
		second.Error, second.HTTPStatus = "overloaded", 529
		s.full = func(Claim, Delivery) error { return checkRefusal() }
		if err := h.handle(first); err == nil {
			t.Fatalf("setup: A's sixth-error write was not refused")
		}
		c := h.store.load(h.token)
		if notices != 0 || c.ProviderErrorRun != 5 || c.Pending == nil || c.Pending.ProviderErrorRetries != 0 || s.reads != 1 {
			t.Fatalf("setup: A notices=%d reads=%d run=%d pending=%+v, want its notice untold and write uncommitted", notices, s.reads, c.ProviderErrorRun, c.Pending)
		}
		s.full = nil
		h.advance(testProbe)
		h.must(second)
		c = h.store.load(h.token)
		if notices != 1 || c.ProviderErrorRun != 6 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
			t.Fatalf("setup: B notices=%d run=%d pending=%+v, want its real sixth-error notice told once", notices, c.ProviderErrorRun, c.Pending)
		}
		h.store.fail("PutClaim", checkRefusal())
		s.read = func() (bool, error) { return false, errBoom }
		if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil || h.m.rereadOwed == "" {
			t.Fatalf("setup: told=%t err=%v unread=%q, want A replayed in a later unread episode", told, err, h.m.rereadOwed)
		}
		h.store.fail("PutClaim", nil)
		h.must(first)
		s.read = nil
		h.advance(0)
		h.advance(testProbe)
		if notices != 1 {
			t.Fatalf("replaying A's uncommitted intention sent provider-error notices=%d, want 1", notices)
		}
	})

	t.Run("task-confirmed", func(t *testing.T) {
		h, s, first, second := ownershipWorkingResults(t)
		confirmed := 0
		h.m.deps.TaskConfirmed = func(Claim) { confirmed++ }
		s.full = func(Claim, Delivery) error { return checkRefusal() }
		if err := h.handle(first); err == nil {
			t.Fatalf("setup: A's confirmation write was not refused")
		}
		c := h.store.load(h.token)
		if confirmed != 0 || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || s.reads != 1 {
			t.Fatalf("setup: A confirmations=%d reads=%d pending=%+v, want no committed confirmation or callback", confirmed, s.reads, c.Pending)
		}
		s.full = nil
		h.advance(testProbe)
		h.must(second)
		c = h.store.load(h.token)
		if confirmed != 1 || c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || !c.Pending.Ran {
			t.Fatalf("setup: B confirmations=%d pending=%+v, want its committed confirmation and one callback", confirmed, c.Pending)
		}
		h.store.fail("PutClaim", checkRefusal())
		s.read = func() (bool, error) { return false, errBoom }
		if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil || h.m.rereadOwed == "" {
			t.Fatalf("setup: told=%t err=%v unread=%q, want A replayed in a later unread episode", told, err, h.m.rereadOwed)
		}
		h.store.fail("PutClaim", nil)
		h.must(first)
		s.read = nil
		h.advance(0)
		h.advance(testProbe)
		if confirmed != 1 {
			t.Fatalf("replaying A's uncommitted intention ran TaskConfirmed=%d times, want 1", confirmed)
		}
	})
}

func ownershipWorkingResults(t *testing.T) (*harness, *resultCheckpointStore, StreamPromptResult, StreamPromptResult) {
	t.Helper()
	h := readyHarness(t)
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.conn.FailPrompt(nil)
	sent := h.prompts()
	c := h.store.load(h.token)
	if len(sent) != 2 || sent[0].SendID == sent[1].SendID || c.State != StateWorking || c.Pending == nil ||
		!c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran || !c.Handshake.ConfirmedAt.IsZero() {
		t.Fatalf("setup: prompts=%+v state=%s pending=%+v, want two distinct issued sends on a working unconfirmed task", sent, c.State, c.Pending)
	}
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	first := StreamPromptResult{Claim: h.token, DeliveryID: sent[0].DeliveryID, SendID: sent[0].SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted}
	second := first
	second.SendID = sent[1].SendID
	return h, s, first, second
}
