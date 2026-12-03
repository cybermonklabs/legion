package supervise

import "testing"

// A claim whose sixth provider-error turn in a row fails it sends no provider-errors notice
// (tellOfProviderErrors). For a phase worker's claim, the architect that owns the issue receives
// the failure. For a child's own architect, the architect above the child receives it.
// For the tree root's architect, the controller receives a worker-died notice.
// The failed claim keeps its run at six. Admitting the retry
// resets the run to zero (retry). When the architect retries the claim in the same session and
// its next six turns end in a provider error that can clear, the controller is told of that run once.
func TestARetriedClaimThatFailedAtItsSixthProviderErrorTellsTheRunAfterTheRetry(t *testing.T) {
	var reasons []string
	h := workingClaim(t, func(d *Deps) {
		d.ProviderErrorRunReached = func(_ Claim, reason string) { reasons = append(reasons, reason) }
	})
	for turn := range providerErrorRunTold - 1 {
		h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529})
		h.climbs(turn+1, promptRetryDelay(turn+1))
	}
	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
	h.wantState(StateFailed)
	beforeRetry := len(reasons)

	h.must(RequestRetry{Claim: h.token, Decided: true})
	h.relaunched()
	h.must(StreamTurnStart{Claim: h.token})
	for turn := range providerErrorRunTold {
		h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529, Model: "claude-opus-4-8"})
		if turn < providerErrorRunTold-1 {
			h.advance(promptRetryMax)
			h.must(StreamTurnStart{Claim: h.token})
		}
	}

	if after := reasons[beforeRetry:]; len(after) != 1 {
		t.Fatalf("got %d provider-errors notices over the six provider errors after the retry, want 1: %q (the claim's run reads %d)",
			len(after), after, h.claim().ProviderErrorRun)
	}
}

// A claim suspended with its run of provider errors at six, and resumed in the same session, is
// told of its next run of six: the resume's admission puts the run back to zero (revive), whoever
// suspended it, so the notice that goes only at six is not lost to a run that counts on past it.
// The operator's resume and a rule's resume of a released claim each take that path.
func TestAResumedClaimTellsTheNewRunOfProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name        string
		suspendedBy SuspendSource
		resume      Event
	}{
		{"operator", SuspendedByOperator, RequestResume{Claim: testToken, By: SuspendedByOperator}},
		{"rule", SuspendedByReleased, RequestRuleResume{Claim: testToken, Reason: "a wake for the released pod"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notices := 0
			h := ladderStuck(t, &notices)
			h.must(RequestSuspend{Claim: h.token, By: tc.suspendedBy})
			h.wantState(StateSuspended)
			if got := h.claim().ProviderErrorRun; got != providerErrorRunTold {
				t.Fatalf("the claim's run reads %d while suspended, want %d", got, providerErrorRunTold)
			}

			beforeResume := notices
			h.must(tc.resume)
			h.relaunched()
			h.wantPrompts(ladderSends + 1)
			h.must(StreamTurnStart{Claim: h.token})
			for turn := range providerErrorRunTold {
				h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529})
				if turn+1 < providerErrorRunTold {
					h.climbs(ladderSends+1+turn, promptRetryMax)
				}
			}

			if got, run := notices-beforeResume, h.claim().ProviderErrorRun; got != 1 || run != providerErrorRunTold {
				t.Fatalf("got %d provider-errors notices over the six provider errors after the resume, want 1 (the claim's run reads %d, want %d)",
					got, run, providerErrorRunTold)
			}
		})
	}
}
