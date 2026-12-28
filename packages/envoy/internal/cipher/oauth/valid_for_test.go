package oauth

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestALiveAnswerHoldsUntilItsSoonestBoundRoundedDown(t *testing.T) {
	t.Parallel()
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
