package supervise

import "testing"

func TestAConsumedHoldOfAQueuedWorkerThatHeldNoLaunchStartsItOnceInItsSession(t *testing.T) {
	t.Parallel()
	t.Run("no pause", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, heldClaim("operator"))
		session := h.claim().Session

		h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})

		h.wantStarts(h.token, 1)
		if got := h.claim().Session; got != session {
			t.Fatalf("the consumed hold started the claim in session %q, want its kept session %q", got, session)
		}
		h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})
		h.wantStarts(h.token, 1)
	})
	t.Run("an open pause covers the claim", func(t *testing.T) {
		t.Parallel()
		const pause = int64(7)
		h, flag := pauseHarness(t, heldClaim("operator"))
		flag.set(pause)

		h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})

		h.wantStarts(h.token, 0)
		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: pause})
		h.wantStarts(h.token, 1)
	})
	t.Run("control: a claim no hold stands on", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, heldClaim(""))

		h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})

		h.wantStarts(h.token, 0)
	})
}
