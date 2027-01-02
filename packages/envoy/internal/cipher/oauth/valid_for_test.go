package oauth

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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
		{"a token a quarter hour from its expiry holds six seconds",
			oauthwire.Introspection{Active: true, ExpiresAt: second(900)}, at, 6},
		{"a token nine seconds from its expiry still holds six",
			oauthwire.Introspection{Active: true, ExpiresAt: second(9)}, at, 6},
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
		{"an answer naming no expiry holds 0",
			oauthwire.Introspection{Active: true}, at, 0},
		{"a held answer far from its expiry holds six seconds",
			oauthwire.Introspection{Active: true, Held: true, ExpiresAt: second(900)}, at, 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := validFor(row.answer, row.now); got != row.want {
				t.Errorf("validFor(exp %d, held %t) at %s = %d, want %d",
					row.answer.ExpiresAt, row.answer.Held, row.now.Format(time.RFC3339Nano), got, row.want)
			}
		})
	}
}
