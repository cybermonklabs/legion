package oauthstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
)

// A legacy agent-sessions pod holds its session name as the shared legacy account. Outside a
// move, the person's own principal, which a person's Engineering pod trades as, takes it only by a
// declared handover.
func TestALegacyPodsSessionNameGoesToItsPersonOnlyByADeclaredHandover(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Add(time.Hour)
	const (
		session = "01a20000-0000-7000-8000-00000000a917"
		legacy  = "account:system:serviceaccount:agent-sessions:agent-session"
		sami    = "person:sami@theorem.dev"
	)
	for _, c := range []struct {
		name      string
		handovers []oauthstore.SessionHandover
		want      error
	}{
		{name: "no entry", want: oauthstore.ErrSessionHeld},
		{name: "an entry to the person", handovers: []oauthstore.SessionHandover{{Session: session, From: legacy, To: sami}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, pool := newStore(t)
			s.SetSessionHandovers(c.handovers)
			if _, err := s.BindSession(ctx, session, legacy, false, hour); err != nil {
				t.Fatalf("the legacy account claims %s: %v", session, err)
			}
			take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: session, Principal: sami, Expires: hour})
			if !errors.Is(err, c.want) {
				t.Fatalf("the person's claim over the legacy account = %+v, %v, want %v", take, err, c.want)
			}
			want := legacy
			if c.want == nil {
				want = sami
				if take.From != legacy || !take.HandedOver {
					t.Fatalf("the person's claim = %+v, want it handed over from %q", take, legacy)
				}
			}
			if got, _, _ := heldBy(t, pool, session); got != want {
				t.Fatalf("%s is held by %q, want %q", session, got, want)
			}
		})
	}
}
