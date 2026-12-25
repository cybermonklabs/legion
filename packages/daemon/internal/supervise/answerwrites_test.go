package supervise

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type answerForm struct {
	name         string
	busy         bool
	failed       bool
	answersFirst bool
	answer       func(h *harness, first, firstSend string)
}

func answerForms() []answerForm {
	sweep := func(h *harness) { _ = h.handle(h.sweepEvent()) }
	lastSend := func(h *harness) string { return h.prompts()[len(h.prompts())-1].SendID }
	return []answerForm{
		{name: "the prompt RPC refuses the re-send", failed: true, answer: func(h *harness, _, _ string) {
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
			sweep(h)
			h.conn.FailPrompt(nil)
		}},
		{name: "the prompt RPC refuses the re-send with no code", failed: true, answer: func(h *harness, _, _ string) {
			h.conn.RefusePrompt("the model provider refused the request")
			sweep(h)
			h.conn.FailPrompt(nil)
		}},
		{name: "the prompt RPC runs no turn for the re-send", failed: true, answer: func(h *harness, _, _ string) {
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomeNoTurnRun))
			sweep(h)
			h.conn.FailPrompt(nil)
		}},
		{name: "the agent refuses the acknowledged re-send", failed: true, answer: func(h *harness, _, _ string) {
			sweep(h)
			_ = h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, SendID: lastSend(h), Error: "No API key found for anthropic.",
				Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the agent refuses the acknowledged re-send busy", busy: true, answer: func(h *harness, _, _ string) {
			sweep(h)
			_ = h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, SendID: lastSend(h), Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
		}},
		{name: "the agent refuses a re-send after its send's wait ran out", failed: true, answer: func(h *harness, _, _ string) {
			h.conn.FailPrompt(unansweredFrame)
			sweep(h)
			h.conn.FailPrompt(nil)
			_ = h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: "the model provider refused the request",
				Outcome: runtime.OutcomePromptRefused, Unanswered: true, SendID: lastSend(h)})
		}},
		{name: "Oh My Pi runs no turn for the re-send", failed: true, answer: func(h *harness, _, _ string) {
			sweep(h)
			_ = h.handle(StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, SendID: lastSend(h), AgentInvoked: false, Error: "the command ran locally",
				Outcome: runtime.OutcomeNoTurnRun})
		}},
		{name: "Oh My Pi runs no turn for the re-send, busy", busy: true, answer: func(h *harness, _, _ string) {
			sweep(h)
			_ = h.handle(StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, SendID: lastSend(h), AgentInvoked: false, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy})
		}},
		{name: "a late answer to the prompt whose wait ran out", failed: true, answersFirst: true, answer: func(h *harness, first, firstSend string) {
			_ = h.handle(StreamPromptResult{Claim: testToken, DeliveryID: first, SendID: firstSend, AgentInvoked: false, Error: "the command ran locally",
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
			firstPrompt := h.wantPrompts(1)[0]
			h.advance(testRPC)
			h.observe(runtime.Alive)
			h.advance(testRPC)
			h.wantBudgets(Budgets{PromptFailures: 2})

			h.store.fail("PutClaim", errBoom)
			tc.answer(h, firstPrompt.DeliveryID, firstPrompt.SendID)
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
			if len(prompts) <= before {
				t.Fatalf("control: no send after the answer (%d prompts, %d before it), so no write of the delivery alone came after it (state %s)", len(prompts), before, h.claim().State)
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

func TestNoAnswerKindTellsTheArchitectBeforeItsSettlementWriteLands(t *testing.T) {
	t.Parallel()
	for _, tc := range answerForms() {
		if !tc.failed || tc.answersFirst {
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
			tc.answer(h, "", "")
			if got := h.pending().SendFailures; got <= sentBefore {
				t.Fatalf("control: the task records %d failed sends, %d before the answer: the answer that reaches the limit was not read", got, sentBefore)
			}
			if got := answers.notices(); len(got) != 0 {
				t.Errorf("the architect was told %d times though the write of the answer that reached the limit failed", len(got))
			}
			if stored, ok := h.store.delivery(testToken); !ok || stored.AnsweredFailures != limit-1 || stored.AnsweredTold {
				t.Errorf("the stored pending task holds %d answered failures, told %t; want %d, not told", stored.AnsweredFailures, stored.AnsweredTold, limit-1)
			}
		})
	}
}
