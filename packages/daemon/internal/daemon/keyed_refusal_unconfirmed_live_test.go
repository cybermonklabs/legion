//go:build e2e

package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalBeforeTheCardIsConfirmedLeavesTheTaskOwedLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-REFUSAL-" + randomSuffix(t)
	p.coolRoute(1)
	r := p.refuseBeforeConfirmation(nonce)

	var kept *supervise.Delivery
	retiredFirst := false
	retried := testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool {
		if len(p.cards(r.delivery)) > 1 {
			return true
		}
		switch d := p.stored().Pending; {
		case d == nil || d.ID != r.delivery:
			retiredFirst = true
		case kept == nil && d.ProviderErrorRetries == 1 && d.ConfirmedAt.IsZero() && !d.Ran:
			held := *d
			kept = &held
		}
		return false
	})
	status, answeredAt := p.front.answer(r.report)
	if !retried {
		c := p.stored()
		p.note("after the publish answer: pending %s; retired before any retry: %t; the daemon answered the refusal %d at %s; cards of %s: %d; model requests carrying it: %d",
			keyedTaskPendingText(c.Pending), retiredFirst, status, answeredAt.UTC().Format(time.RFC3339Nano), r.delivery,
			len(p.cards(r.delivery)), p.model.turnsHolding(nonce))
		p.confirmedFirstControl(2)
		t.Fatalf("FAIL refusal-before-confirmation: the daemon received the refusal of %s under key %s before the card's publish answer, and session %s received no retry card within %s",
			r.delivery, r.first.DedupeKey, p.session, keyedTaskRetryWindow)
	}
	retry := p.cards(r.delivery)[1]
	if kept == nil || retiredFirst || retry.EventID == r.first.EventID || retry.DedupeKey == r.first.DedupeKey {
		t.Fatalf("FAIL refusal-before-confirmation: retry card %s (key %s) after card %s (key %s); store kept the task unconfirmed with one charged retry: %t; retired before the retry: %t",
			retry.EventID, retry.DedupeKey, r.first.EventID, r.first.DedupeKey, kept != nil, retiredFirst)
	}
	if r.answered || status != http.StatusOK || answeredAt.Before(r.released) {
		t.Fatalf("the refusal of the ordinary task must be acknowledged only after its publish reply: answered early=%t, status=%d, reply=%s, acknowledgement=%s",
			r.answered, status, r.released.UTC().Format(time.RFC3339Nano), answeredAt.UTC().Format(time.RFC3339Nano))
	}
	p.note("the store kept %s before the retry: %s; the daemon answered the refusal %d at %s, %s after the publish answer",
		r.delivery, keyedTaskPendingText(kept), status, answeredAt.UTC().Format(time.RFC3339Nano), answeredAt.Sub(r.released).Round(time.Millisecond))
	p.note("retry card %s (key %s) reached session %s at RPC line %d", retry.EventID, retry.DedupeKey, p.session, retry.line)
	p.drain(r.delivery, nonce, 2)
	p.note("session %s answered the retry and retired %s; model requests carrying it: %d", p.session, r.delivery, p.model.turnsHolding(nonce))
}
