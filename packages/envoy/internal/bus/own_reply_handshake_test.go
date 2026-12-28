//go:build unix

package bus

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARequestOnItsOwnReplyEndsWithItsContextDuringAHeldHandshake: nats.go holds its connection lock through a reconnect's
// handshake. Control: call askOnOwnReply in the caller's own goroutine.
func TestARequestOnItsOwnReplyEndsWithItsContextDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]func(context.Context, *Client) error{
		"a session access request": func(ctx context.Context, client *Client) error {
			_, err := NewDispatchSessionAccess(client).Request(ctx, DispatchSessionAccessRequest{Session: "asking"})
			return err
		},
		"a read of the privacy answer": func(ctx context.Context, client *Client) error {
			_, err := ReadPrivacyAnswer(ctx, client)
			return err
		},
		"a write of the privacy answer": func(ctx context.Context, client *Client) error {
			_, err := WritePrivacyAnswer(ctx, client, PrivacyAnswerRestricted, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t)
			testnats.OwnConnectTimeout(t, client.Connection())
			hold.HoldReconnect(t, client.Connection())
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			var err error
			testwait.Returns(t, name+" under a context of 200 ms while the handshake is held", func() { err = ask(ctx, client) })
			if err == nil {
				t.Fatal("the request was answered through a held handshake")
			}
		})
	}
}
