package supervise

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func resultProvenanceHarness(t *testing.T) (*harness, *resultCheckpointStore, []StreamPromptResult) {
	t.Helper()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.openUpdate(testRound, testReasons)
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	var results []StreamPromptResult
	for _, send := range h.wantPrompts(3) {
		results = append(results, StreamPromptResult{Claim: h.token, DeliveryID: send.DeliveryID,
			SendID: send.SendID, AgentInvoked: true, Error: "overloaded", HTTPStatus: 529})
	}
	return h, s, results
}

func TestAnUncertainIncrementCannotBorrowAnotherOriginsReplayedCounter(t *testing.T) {
	h, s, results := resultProvenanceHarness(t)
	s.delivery = func(Delivery) error { return checkRefusal() }
	if err := h.handle(results[0]); err == nil || s.reads != 1 {
		t.Fatalf("setup: A's ordinary takeback was not refused and rebuilt: reads=%d err=%v", s.reads, err)
	}
	s.delivery = nil
	h.advance(testProbe)
	s.full = func(Claim, Delivery) error { return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom) }
	if err := h.handle(results[1]); err == nil {
		t.Fatal("setup: B's uncommitted combined write did not remain uncertain")
	}
	c := h.store.load(h.token)
	if c.ProviderErrorRun != 0 || c.Pending == nil || c.Pending.ProviderErrorRetries != 0 || h.pending().ProviderErrorRetries != 1 {
		t.Fatalf("setup: B did not leave stored/live run-retries 0/0 and 1/1: stored=%+v live=%+v", c, h.pending())
	}
	priorFailures := c.Pending.SendFailures
	s.full = func(_ Claim, d Delivery) error {
		if d.SendFailures == priorFailures {
			return errBoom
		}
		return checkRefusal()
	}
	s.read = func() (bool, error) { return false, errBoom }
	third := results[2]
	third.AgentInvoked, third.HTTPStatus, third.Outcome, third.Error = false, 0, runtime.OutcomeNoTurnRun, agentRefusal
	h.conn.SetStreaming(false)
	if err := h.handle(third); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: C's answer did not leave unread recovery: %v", err)
	}
	c = h.store.load(h.token)
	if c.ProviderErrorRun != 0 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 || c.Pending.SendFailures == 0 {
		t.Fatalf("setup: C did not store B's retry without its claim increment: %+v", c)
	}
	h.must(results[0])
	h.must(results[1])
	s.full, s.read = nil, nil
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if c.ProviderErrorRun != 2 || c.Pending == nil || c.Pending.ProviderErrorRetries != 2 {
		t.Fatalf("B borrowed A's replayed counter: run=%d pending=%+v, want 2/2", c.ProviderErrorRun, c.Pending)
	}
}

func TestACombinedLostReplySurvivesPartialMismatchAndUnrelatedClaimWrites(t *testing.T) {
	for _, unrelated := range []bool{false, true} {
		t.Run(fmt.Sprintf("unrelated-claim-write=%t", unrelated), func(t *testing.T) {
			h, s, results := resultProvenanceHarness(t)
			committed := false
			s.full = func(c Claim, d Delivery) error {
				if !committed && c.ProviderErrorRun == 1 && d.ProviderErrorRetries == 1 {
					if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
						t.Fatal(err)
					}
					committed = true
				}
				return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
			}
			if err := h.handle(results[1]); err == nil || !committed {
				t.Fatalf("setup: B did not lose its committed combined reply: committed=%t err=%v", committed, err)
			}
			deliveryWrites := 0
			s.delivery = func(d Delivery) error {
				deliveryWrites++
				if unrelated {
					return nil
				}
				if err := s.memStore.PutDelivery(h.ctx, h.token, d); err != nil {
					t.Fatal(err)
				}
				return errors.Join(pg.ErrCommitOutcomeUnknown, errBoom)
			}
			priorFailures := h.store.load(h.token).Pending.SendFailures
			s.full = func(_ Claim, d Delivery) error {
				if d.SendFailures == priorFailures {
					return errBoom
				}
				return checkRefusal()
			}
			s.read = func() (bool, error) { return false, errBoom }
			third := results[2]
			third.AgentInvoked, third.HTTPStatus, third.Outcome, third.Error = false, 0, runtime.OutcomeNoTurnRun, agentRefusal
			h.conn.SetStreaming(false)
			if err := h.handle(third); err == nil || h.m.rereadOwed == "" || deliveryWrites == 0 {
				t.Fatalf("setup: C did not overwrite delivery accounting before its refused answer: writes=%d err=%v", deliveryWrites, err)
			}
			c := h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 || c.Pending.SendFailures == 0 {
				t.Fatalf("setup: no partially mismatching combined candidate: %+v", c)
			}
			s.read, s.delivery, s.full = nil, nil, nil
			if unrelated {
				h.advance(testProbe)
				h.advance(testProbe)
				h.must(StreamTurnStart{Claim: h.token, DeliveryID: third.DeliveryID})
				if h.store.load(h.token).Pending.ConfirmedAt.IsZero() {
					t.Fatal("setup: the unrelated labelled confirmation did not commit")
				}
				h.store.fail("PutClaim", checkRefusal())
				s.read = func() (bool, error) { return false, errBoom }
				if _, err := h.m.PodUpdateTold(h.ctx, testRound); err == nil || h.m.rereadOwed == "" {
					t.Fatalf("setup: the later told mark did not leave unread recovery: %v", err)
				}
				h.store.fail("PutClaim", nil)
			}
			h.must(results[1])
			s.read = nil
			h.advance(2 * testProbe)
			c = h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("partial mismatch or unrelated claim write discarded B's uncertainty: run=%d pending=%+v, want 1/1", c.ProviderErrorRun, c.Pending)
			}
		})
	}
}
