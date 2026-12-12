package oauth

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestALiveAnswerHoldsUntilItsSoonestBoundRoundedDown holds validFor's count, on a clock this
// test names, to the bounds of a live answer: the soonest of eight seconds from now, one second
// before the token's exp, and the person's not_held_until, in whole seconds rounded down and never
// below 0. A token far from its expiry holds eight seconds, and one nine seconds from it holds
// eight too, the cap and its expiry less a second meeting. Nearer its expiry it holds a second
// less than it has left, 3.999 seconds hold 3, and less than a second holds 0, as does a token a
// second or less from its expiry. A not-held deadline nearer than both bounds it alike, and at
// or past it, or at the deadline the gate writes for one it judged passed
// (oauthwire.NotHeldUntilPassed), the answer holds 0. Of an expiry and a deadline the sooner
// bounds it. An answer naming no exp holds 0 whatever else it says, and a held answer holds as any
// other: a hold revokes nothing. Eight seconds is written here as the requirement states it,
// apart from oauthwire.MaxValidFor.
//
// Controls: a count rounded up (math.Ceil of the seconds left) holds 4 at 3.999 seconds and 1 at
// half a second; a count with no second off the expiry holds 5 five seconds from it; a count that
// ignores not_held_until holds eight before a nearer deadline and after a passed one; a cap of
// twelve seconds holds twelve far from the expiry; and a count that reads no exp as no bound holds
// eight. Each fails its row.
func TestALiveAnswerHoldsUntilItsSoonestBoundRoundedDown(t *testing.T) {
	t.Parallel()
	// at is a whole second on the test's clock, and every row's now is at or a fraction past it.
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	second := func(offset int64) int64 { return at.Unix() + offset }
	for _, row := range []struct {
		name   string
		answer oauthwire.Introspection
		now    time.Time
		want   int64
	}{
		{"a token a quarter hour from its expiry holds eight seconds",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900)}, at, 8},
		{"a token nine seconds from its expiry holds eight, its expiry less a second",
			oauthwire.Introspection{Active: true, ExpiresAt: second(9)}, at, 8},
		{"a token five seconds from its expiry holds four",
			oauthwire.Introspection{Active: true, ExpiresAt: second(5)}, at, 4},
		{"3.999 seconds before its expiry less a second holds 3",
			oauthwire.Introspection{Active: true, ExpiresAt: second(5)}, at.Add(time.Millisecond), 3},
		{"half a second before its expiry less a second holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(2)}, at.Add(500 * time.Millisecond), 0},
		{"a token a second from its expiry holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(1)}, at, 0},
		{"a token past its expiry holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(-5)}, at, 0},
		{"a not-held deadline five seconds away holds five",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: second(5)}, at, 5},
		{"3.999 seconds before a not-held deadline holds 3",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: second(4)}, at.Add(time.Millisecond), 3},
		{"half a second before a not-held deadline holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: second(1)}, at.Add(500 * time.Millisecond), 0},
		{"at a not-held deadline holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: second(0)}, at, 0},
		{"past a not-held deadline holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: second(-1)}, at, 0},
		{"a deadline the gate judged passed holds 0",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: oauthwire.NotHeldUntilPassed}, at, 0},
		{"the passed sentinel is exhausted even on a clock before Unix second 1",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: oauthwire.NotHeldUntilPassed}, time.Unix(0, 0), 0},
		{"of an expiry and a later deadline the expiry bounds it",
			oauthwire.Introspection{Active: true, ExpiresAt: second(5), NotHeldUntil: second(7)}, at, 4},
		{"of a deadline and a later expiry the deadline bounds it",
			oauthwire.Introspection{Active: true, ExpiresAt: second(7), NotHeldUntil: second(3)}, at, 3},
		{"a deadline later than eight seconds leaves the cap",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900), NotHeldUntil: second(60)}, at, 8},
		{"an answer naming no expiry holds 0",
			oauthwire.Introspection{Active: true, NotHeldUntil: second(60)}, at, 0},
		{"a held answer far from its expiry holds eight seconds",
			oauthwire.Introspection{Active: true, Held: true, ExpiresAt: second(900)}, at, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := validFor(row.answer, row.now); got != row.want {
				t.Errorf("validFor(exp %d, not_held_until %d, held %t) at %s = %d, want %d",
					row.answer.ExpiresAt, row.answer.NotHeldUntil, row.answer.Held, row.now.Format(time.RFC3339Nano), got, row.want)
			}
		})
	}
}
