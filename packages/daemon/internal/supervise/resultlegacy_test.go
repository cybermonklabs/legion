package supervise

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestALegacyUnacknowledgedBusyCheckpointKeepsPrompted(t *testing.T) {
	h := readyHarness(t)
	h.openUpdate(testRound, testReasons)
	gated, delivery, _ := h.sendGated(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	s := &resultCheckpointStore{memStore: h.store}
	h.m.deps.Store = s
	c := h.store.load(h.token)
	if c.Pending == nil || c.Pending.ID != delivery || c.Pending.Prompted || !c.Pending.DeliveredAt.IsZero() ||
		c.Pending.MarkedBy != "" || !c.Pending.ConfirmedAt.IsZero() || c.Budgets != (Budgets{}) ||
		c.ProviderErrorRun != 0 || c.Pending.SendFailures != 0 || c.Pending.AnsweredFailures != 0 || c.Pending.ProviderErrorRetries != 0 {
		t.Fatalf("setup: fresh unacknowledged send stored claim=%+v pending=%+v", c, c.Pending)
	}
	h.store.fail("PutClaim", checkRefusal())
	if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil {
		t.Fatalf("setup: told mark returned told=%t err=%v, want a refusal", told, err)
	}
	h.store.fail("PutClaim", nil)
	if h.m.rereadOwed == "" || s.reads != 0 {
		t.Fatalf("setup: unread claim owes %q after %d reads", h.m.rereadOwed, s.reads)
	}
	r := StreamPromptResult{Claim: h.token, DeliveryID: delivery, Outcome: runtime.OutcomeAgentBusy, Error: busyWords}
	if err := h.m.Handle(h.ctx, r); err != nil {
		t.Fatalf("setup: legacy busy result returned %v while unread", err)
	}
	h.releaseSend(gated)
	if got := gated.Prompts(); len(got) != 1 || got[0].DeliveryID != delivery || s.reads != 0 {
		t.Fatalf("setup: unread send reached prompts=%+v reads=%d, want one unacknowledged send and no read", got, s.reads)
	}
	attempts := 0
	s.full = func(Claim, Delivery) error {
		attempts++
		switch attempts {
		case 1:
			return errBoom
		case 2:
			return checkRefusal()
		default:
			return nil
		}
	}
	h.advance(0)
	c = h.store.load(h.token)
	if attempts != 1 || s.reads != 1 || c.Pending == nil || c.Pending.Prompted || !c.Pending.DeliveredAt.IsZero() || c.Pending.MarkedBy != "" {
		t.Fatalf("setup: first uncommitted checkpoint attempts=%d reads=%d pending=%+v", attempts, s.reads, c.Pending)
	}
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if attempts < 2 || s.reads < 2 || c.State != StateWorking || c.Pending == nil || c.Pending.ID != delivery {
		t.Fatalf("setup: refused repair recovered attempts=%d reads=%d state=%s pending=%+v", attempts, s.reads, c.State, c.Pending)
	}
	if !c.Pending.DeliveredAt.IsZero() || c.Pending.MarkedBy != "" || !c.Pending.ConfirmedAt.IsZero() ||
		c.Budgets != (Budgets{}) || c.ProviderErrorRun != 0 || c.Pending.ProviderErrorRetries != 0 || len(gated.Prompts()) != 1 {
		t.Errorf("busy recovery changed read marks, budgets or sends: claim=%+v pending=%+v sends=%d, want unread, zero budgets and one send", c, c.Pending, len(gated.Prompts()))
	}
	if !c.Pending.Prompted || c.ServingRun() != 0 {
		t.Fatalf("recovered busy delivery has Prompted=%t ServingRun=%d, want true/0", c.Pending.Prompted, c.ServingRun())
	}
}

func TestARetainedBusyRejectionPreservesTurnOwnership(t *testing.T) {
	t.Run("unlabelled-start-before-cooldown", func(t *testing.T) {
		h := readyHarness(t)
		h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
		sent := h.wantPrompts(1)[0]
		h.openUpdate(testRound, testReasons)
		s := &resultCheckpointStore{memStore: h.store}
		h.m.deps.Store = s
		h.store.fail("PutClaim", checkRefusal())
		if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil {
			t.Fatalf("setup: told mark returned told=%t err=%v, want a refusal", told, err)
		}
		h.store.fail("PutClaim", nil)
		if h.m.rereadOwed == "" || s.reads != 0 {
			t.Fatalf("setup: busy result would arrive with unread=%q reads=%d", h.m.rereadOwed, s.reads)
		}
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
			Outcome: runtime.OutcomeAgentBusy, Error: busyWords})
		h.advance(0)
		c := h.store.load(h.token)
		if s.reads != 1 || c.State != StateReady || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() ||
			!c.Pending.DeliveredAt.IsZero() || !slices.ContainsFunc(c.Pending.IssuedSends, func(send IssuedSend) bool {
			return send.Request == sent.SendID && send.ResultApplied
		}) {
			t.Fatalf("setup: deferred busy checkpoint reads=%d state=%s pending=%+v", s.reads, c.State, c.Pending)
		}
		if _, waits := h.m.writesWait(); !waits {
			t.Fatalf("setup: the unlabelled start would arrive after the reread cooldown")
		}
		if err := h.handleQuiet(StreamTurnStart{Claim: h.token}); err != nil && !errors.Is(err, errWritesWait) {
			t.Fatalf("setup: unlabelled start returned %v, want only the reread write cooldown", err)
		}
		h.advance(testProbe)
		c = h.store.load(h.token)
		if c.Pending == nil {
			t.Fatalf("the unlabelled turn lost the rejected task, want it pending and unconfirmed")
		}
		if !c.Pending.ConfirmedAt.IsZero() || c.ServingRun() != 0 {
			t.Errorf("unlabelled turn left confirmed=%t ServingRun=%d, want false/0", !c.Pending.ConfirmedAt.IsZero(), c.ServingRun())
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		got := h.prompts()
		if len(got) != 2 || got[1].DeliveryID != sent.DeliveryID || got[1].SendID == sent.SendID {
			t.Fatalf("unrelated turn end sent %d prompts, want 2 with a distinct resend of the rejected task: %+v", len(got), got)
		}
	})

	t.Run("restored-working-plain-task-missed-end", func(t *testing.T) {
		h := readyHarness(t)
		h.busyRecorded()
		sent := h.wantPrompts(1)[0]
		c := h.store.load(h.token)
		if c.State != StateWorking || c.Pending == nil || c.Pending.Phase != "" || !c.Pending.ConfirmedAt.IsZero() ||
			!c.Pending.DeliveredAt.IsZero() || !c.Pending.Prompted {
			t.Fatalf("setup: working claim does not hold a plain unread rejected task: claim=%+v pending=%+v", c, c.Pending)
		}
		h.openUpdate(testRound, testReasons)
		s := &resultCheckpointStore{memStore: h.store}
		h.m.deps.Store = s
		h.store.fail("PutClaim", checkRefusal())
		if told, err := h.m.PodUpdateTold(h.ctx, testRound); told || err == nil {
			t.Fatalf("setup: told mark returned told=%t err=%v, want a refusal", told, err)
		}
		h.store.fail("PutClaim", nil)
		if h.m.rereadOwed == "" || s.reads != 0 {
			t.Fatalf("setup: working claim is not unread: owed=%q reads=%d", h.m.rereadOwed, s.reads)
		}
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, Outcome: runtime.OutcomeAgentBusy, Error: busyWords})
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if c := h.store.load(h.token); c.State != StateWorking || !c.LastTurnEnd.IsZero() || s.reads != 0 {
			t.Fatalf("setup: the unread claim did not miss the turn end: state=%s end=%s reads=%d", c.State, c.LastTurnEnd, s.reads)
		}
		h.advance(0)
		c = h.store.load(h.token)
		if s.reads != 1 || s.checkpoints != 1 || c.State != StateWorking || c.Pending == nil || c.Pending.Phase != "" || !c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("setup: working rebuild reads=%d checkpoints=%d state=%s pending=%+v", s.reads, s.checkpoints, c.State, c.Pending)
		}
		if err := h.handleQuiet(StreamHello{Claim: h.token, Generation: h.generation()}); err != nil && !errors.Is(err, errWritesWait) {
			t.Fatal(err)
		}
		if c := h.claim(); c.State != StateIdle || c.LastTurnEnd.IsZero() {
			t.Fatalf("the restored-turn query did not discover the end during cooldown: state=%s end=%s", c.State, c.LastTurnEnd)
		}
		h.advance(testProbe)
		got := h.prompts()
		c = h.store.load(h.token)
		if len(got) != 2 || got[1].DeliveryID != sent.DeliveryID || got[1].SendID == sent.SendID || c.State != StateIdle {
			t.Fatalf("idle agent received %d prompts with stored state=%s, want 2 prompts and state=%s: %+v", len(got), c.State, StateIdle, got)
		}
	})
}

func TestALegacyProviderCheckpointKeepsItsCommittedInternalAttempt(t *testing.T) {
	h, s, r := resultRecoveryHarness(t)
	r.SendID, r.AgentInvoked, r.Error, r.HTTPStatus = "", true, "overloaded", 529
	if c := h.store.load(h.token); h.m.rereadOwed == "" || s.reads != 0 || c.Pending == nil || c.ProviderErrorRun != 0 || c.Pending.ProviderErrorRetries != 0 {
		t.Fatalf("setup: legacy provider result has unread=%q reads=%d run=%d pending=%+v", h.m.rereadOwed, s.reads, c.ProviderErrorRun, c.Pending)
	}
	attempts := 0
	s.full = func(c Claim, d Delivery) error {
		attempts++
		switch attempts {
		case 1:
			if _, err := s.memStore.PutClaimAndDelivery(h.ctx, c, d); err != nil {
				t.Fatalf("setup: first bounded attempt did not commit: %v", err)
			}
			return cutAfterTheBegin
		case 2:
			return checkRefusal()
		default:
			return nil
		}
	}
	h.must(r)
	h.advance(0)
	c := h.store.load(h.token)
	if attempts != 2 || s.reads != 2 || c.Pending == nil || c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 || c.Budgets.PromptFailures != 0 {
		t.Fatalf("setup: committed first attempt and refused internal retry left attempts=%d reads=%d run=%d pending=%+v budgets=%+v", attempts, s.reads, c.ProviderErrorRun, c.Pending, c.Budgets)
	}
	h.advance(testProbe)
	c = h.store.load(h.token)
	if c.Pending == nil {
		t.Fatalf("legacy provider recovery lost the task, want its committed run/retries=1/1")
	}
	if c.ProviderErrorRun != 1 || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("legacy provider recovery stored run/retries=%d/%d, want 1/1", c.ProviderErrorRun, c.Pending.ProviderErrorRetries)
	}
}
