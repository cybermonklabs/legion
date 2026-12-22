package supervise

import (
	"testing"
	"time"
)

func TestAClaimRecordsItsLastProviderErrorAndCleanTurn(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	failedAt := h.clock.Now()
	h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529})
	stored := h.store.load(h.token)
	if stored.ProviderErrorRun != 1 || !stored.ProviderErrorAt.Equal(failedAt) {
		t.Fatalf("stored error run = %d, last error = %s; want 1 error at %s", stored.ProviderErrorRun, stored.ProviderErrorAt, failedAt)
	}
	if !stored.CleanTurnAt.IsZero() {
		t.Fatalf("recorded a clean turn during a failed turn: %s", stored.CleanTurnAt)
	}

	h.climbs(1, 30*time.Second)
	cleanAt := h.clock.Now()
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: h.pending().ID, AgentInvoked: true})
	stored = h.store.load(h.token)
	if stored.ProviderErrorRun != 0 || !stored.CleanTurnAt.Equal(cleanAt) || !stored.ProviderErrorAt.Equal(failedAt) {
		t.Fatalf("after a clean turn, run = %d, clean = %s, last error = %s; want 0, %s, %s", stored.ProviderErrorRun, stored.CleanTurnAt, stored.ProviderErrorAt, cleanAt, failedAt)
	}

	// No daemon prompt runs this turn. The supervisor must write its clean timestamp
	// even though the preceding clean turn already cleared the count.
	h.advance(time.Second)
	cleanAt = h.clock.Now()
	h.report(1, false, "")
	stored = h.store.load(h.token)
	if !stored.CleanTurnAt.Equal(cleanAt) || !stored.ProviderErrorAt.Equal(failedAt) {
		t.Fatalf("after an unprompted clean turn, clean = %s, error = %s; want %s, %s", stored.CleanTurnAt, stored.ProviderErrorAt, cleanAt, failedAt)
	}
}
