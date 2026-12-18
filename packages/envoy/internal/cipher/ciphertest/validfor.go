// packages/envoy/internal/cipher/ciphertest/validfor.go

package ciphertest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// validForCap and validForSkew are the bounds of a live introspection answer's valid_for as the
// requirement states them: at most eight seconds, and no later than one second before the
// token's expiry. They are written here rather than read from the broker's own
// oauthwire.MaxValidFor, so a broker that widens that figure fails every test that holds its
// answers to RequireValidFor.
const (
	validForCap  = 8 * time.Second
	validForSkew = time.Second
)

// RequireValidFor fails t unless answer, which the broker wrote at some moment between sent and
// received on the clock this test shares with it, says how long it holds as the broker must. An
// answer that is not active carries no valid_for. An active one carries the whole seconds from
// that moment until the soonest of eight seconds later, one second before its exp, and its
// not_held_until, rounded down and never below 0, and 0 where it names no exp. The moment itself
// is unknown, so what passes is the count at received up to the count at sent: a broker that
// leaves the member out, counts past the expiry or the deadline, rounds a fraction up or widens
// the cap answers outside that range. The expiry and the deadline are read from the answer, so a
// test holds those two members to what it set on its own.
func RequireValidFor(t testing.TB, answer oauthwire.Introspection, sent, received time.Time) {
	t.Helper()
	if !answer.Active {
		if answer.ValidFor != nil {
			t.Errorf("an answer that is not active carries valid_for %d, want none: only a live answer says how long it holds", *answer.ValidFor)
		}
		return
	}
	if answer.ValidFor == nil {
		t.Errorf("a live answer (exp %d, not_held_until %d) carries no valid_for, want how long it holds", answer.ExpiresAt, answer.NotHeldUntil)
		return
	}
	least, most := heldFor(answer, received), heldFor(answer, sent)
	if got := *answer.ValidFor; got < least || got > most {
		t.Errorf("a live answer (exp %d, not_held_until %d) written between %s and %s carries valid_for %d, want %d to %d: whole seconds, rounded down, at most %s, and no later than %s before exp or than not_held_until",
			answer.ExpiresAt, answer.NotHeldUntil, sent.Format(time.RFC3339Nano), received.Format(time.RFC3339Nano), got, least, most, validForCap, validForSkew)
	}
}

// heldFor is the whole seconds answer may say it holds when its broker read now on its clock.
func heldFor(answer oauthwire.Introspection, now time.Time) int64 {
	if answer.ExpiresAt == 0 {
		return 0
	}
	left := min(validForCap, time.Unix(answer.ExpiresAt, 0).Add(-validForSkew).Sub(now))
	if answer.NotHeldUntil != 0 {
		left = min(left, time.Unix(answer.NotHeldUntil, 0).Sub(now))
	}
	return max(0, int64(left/time.Second))
}
