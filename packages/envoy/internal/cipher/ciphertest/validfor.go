package ciphertest

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

const (
	validForCap  = 6 * time.Second
	validForSkew = time.Second
)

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
