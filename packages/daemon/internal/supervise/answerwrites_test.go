package supervise

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type answerForm struct {
	name         string
	busy         bool
	answersFirst bool
	terminal     bool
	answer       func(h *harness)
}

func answerForms() []answerForm {
	sweep := func(h *harness) { _ = h.handle(h.sweepEvent()) }
	resend := func(h *harness) string {
		h.t.Helper()
		before := len(h.prompts())
		sweep(h)
		return h.wantPrompts(before + 1)[before].SendID
	}
	settles := func(h *harness, ev Event) {
		h.t.Helper()
		if err := h.handle(ev); !errors.Is(err, errBoom) {
			h.t.Fatalf("control: handling the answer returned %v, want the error of its failed settlement write", err)
		}
	}
	return []answerForm{
		{name: "the prompt RPC refuses the re-send", answer: func(h *harness) {
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
			sweep(h)
			h.conn.FailPrompt(nil)
		}},
		{name: "the prompt RPC refuses the re-send with no code", answer: func(h *harness) {
			h.conn.RefusePrompt("the model provider refused the request")
			sweep(h)
			h.conn.FailPrompt(nil)
		}},
		{name: "the prompt RPC runs no turn for the re-send", answer: func(h *harness) {
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomeNoTurnRun))
			sweep(h)
			h.conn.FailPrompt(nil)
		}},
		{name: "the agent refuses the acknowledged re-send", answer: func(h *harness) {
			send := resend(h)
			settles(h, StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, SendID: send, Error: "No API key found for anthropic.",
				Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the agent refuses the acknowledged re-send busy", busy: true, answer: func(h *harness) {
			send := resend(h)
			settles(h, StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, SendID: send, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the agent refuses a re-send after its send's wait ran out", answer: func(h *harness) {
			h.conn.FailPrompt(unansweredFrame)
			send := resend(h)
			h.conn.FailPrompt(nil)
			settles(h, StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: "the model provider refused the request",
				Outcome: runtime.OutcomePromptRefused, Unanswered: true, SendID: send})
		}},
		{name: "Oh My Pi runs no turn for the re-send", terminal: true, answer: func(h *harness) {
			send := resend(h)
			settles(h, StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, SendID: send, AgentInvoked: false, Error: "the command ran locally",
				Outcome: runtime.OutcomeNoTurnRun})
		}},
		{name: "Oh My Pi runs no turn for the re-send, busy", terminal: true, busy: true, answer: func(h *harness) {
			send := resend(h)
			settles(h, StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, SendID: send, AgentInvoked: false, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy})
		}},
		{name: "a late answer to the prompt whose wait ran out", terminal: true, answersFirst: true, answer: func(h *harness) {
			first := h.prompts()[0]
			settles(h, StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, SendID: first.SendID, AgentInvoked: false, Error: "the command ran locally",
				Outcome: runtime.OutcomeNoTurnRun})
		}},
	}
}

func TestNoAnswerKindsMarkOrCountReachesTheStoreWhileItsSettlementWriteIsOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range answerForms() {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing})
			h.wantPrompts(1)
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.wantBudgets(Budgets{PromptFailures: 2})

			h.store.fail("PutClaim", errBoom)
			tc.answer(h)
			if b := h.claim().Budgets; b.PromptFailures != 0 {
				t.Fatalf("control: the machine holds %+v after the answer, want the run ended in memory: the answer was not read", b)
			}
			before := len(h.prompts())
			if tc.busy {
				_ = h.handle(StreamTurnStart{Claim: testToken})
				_ = h.handle(StreamTurnEnd{Claim: testToken})
			}
			_ = h.handle(h.sweepEvent())
			prompts := h.prompts()
			if tc.terminal {
				if len(prompts) != before {
					t.Fatalf("an unfinished terminal checkpoint sent %d prompts, want none", len(prompts)-before)
				}
			} else if len(prompts) <= before {
				t.Fatalf("control: no send after the answer (%d prompts, %d before it), so no write of the delivery alone came after it (state %s)", before, len(prompts), h.claim().State)
			}
			stored := h.store.load(testToken)
			last := prompts[len(prompts)-1].SendID
			if stored.Pending == nil || !slices.ContainsFunc(stored.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == last }) {
				t.Fatalf("control: the store does not hold the send after the answer, so no write of the delivery came after it")
			}
			if stored.Budgets.PromptFailures == 0 {
				t.Fatalf("control: the store's run is %d, want the run of 2 the failed claim write left", stored.Budgets.PromptFailures)
			}
			if slices.ContainsFunc(stored.Pending.IssuedSends, func(s IssuedSend) bool { return s.Answered }) {
				t.Errorf("the row holds an answer's mark beside a run of %d silent failures: %+v", stored.Budgets.PromptFailures, stored.Pending.IssuedSends)
			}
			if stored.Pending.AnsweredFailures != 0 {
				t.Errorf("the row counts %d answered failures beside a run of %d silent failures", stored.Pending.AnsweredFailures, stored.Budgets.PromptFailures)
			}
		})
	}
}

func TestAStreamResultThatRanNoTurnCountsOnceWhenReplayedAfterItsWriteFailed(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	sent := h.wantPrompts(1)[0]
	result := func() error {
		return h.handle(StreamPromptResult{Claim: testToken, DeliveryID: sent.DeliveryID, SendID: sent.SendID, AgentInvoked: false,
			Error: "the command ran locally", Outcome: runtime.OutcomeNoTurnRun})
	}

	h.store.fail("PutClaim", errBoom)
	if err := result(); !errors.Is(err, errBoom) {
		t.Fatalf("control: handling the result returned %v, want the error of its failed settlement write", err)
	}
	before := len(h.prompts())
	_ = h.handle(h.sweepEvent())
	prompts := h.prompts()
	if len(prompts) != before {
		t.Fatalf("an unfinished terminal checkpoint sent %d prompts, want none", len(prompts)-before)
	}
	stored := h.store.load(testToken)
	if stored.Pending == nil || !slices.ContainsFunc(stored.Pending.IssuedSends, func(s IssuedSend) bool { return s.Request == prompts[len(prompts)-1].SendID }) {
		t.Fatalf("control: the store does not hold the send after the result, so no write of the delivery came after it")
	}

	if stored.Pending.AnsweredFailures != 0 ||
		slices.ContainsFunc(stored.Pending.IssuedSends, func(s IssuedSend) bool { return s.ResultApplied || s.Answered }) {
		t.Fatalf("the failed full checkpoint leaked terminal accounting: %+v", stored.Pending)
	}
	h.store.fail("PutClaim", nil)
	h.restart()
	if err := result(); err != nil {
		t.Fatalf("the replayed result: %v", err)
	}
	if p := h.pending(); p.AnsweredFailures != 1 {
		t.Errorf("after the restart and the result's replay the task counts %d answered failures, want the result counted once", p.AnsweredFailures)
	}
}

func TestNoAnswerKindTellsTheArchitectBeforeItsSettlementWriteLands(t *testing.T) {
	t.Parallel()
	for _, tc := range answerForms() {
		if tc.busy || tc.answersFirst {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			answers := tellAnsweredNoticesOf(h)
			h.restart()
			h.reach(StateReady)
			limit := h.m.deps.Limits.PromptFailures
			h.conn.FailPrompt(promptRefusal(agentRefusal))
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			for range limit - 2 {
				h.observe(runtime.Alive)
			}
			h.conn.FailPrompt(nil)
			wantAnsweredFailures(t, h, limit-1, false)

			h.store.fail("PutClaim", errBoom)
			sentBefore := h.pending().SendFailures
			tc.answer(h)
			if got := h.pending().SendFailures; got <= sentBefore {
				t.Fatalf("control: the task records %d failed sends, %d before the answer: the answer that reaches the limit was not read", got, sentBefore)
			}
			if got := answers.notices(); len(got) != 0 {
				t.Errorf("the architect was told %d times though the write of the answer that reached the limit failed", len(got))
			}
			prompts := h.prompts()
			last := prompts[len(prompts)-1].SendID
			if stored, ok := h.store.delivery(testToken); !ok || stored.AnsweredFailures != limit-1 || stored.AnsweredTold ||
				slices.ContainsFunc(stored.IssuedSends, func(s IssuedSend) bool { return s.Request == last && s.Answered }) {
				t.Errorf("the stored pending task = %+v (held %t), want %d answered failures, not told, and %s unmarked", stored, ok, limit-1, last)
			}
		})
	}
}
