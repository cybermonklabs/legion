package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func proxiedClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := Connect([]string{hold.URL()}, options...)
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	testnats.OwnConnectTimeout(t, client.Connection())
	return client, hold
}

func awaitHeld(t *testing.T, held <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "a reconnect's CONNECT to reach the server through the hold", held)
}

func TestARequestDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t, withLossAtOnce())
	awaitHeld(t, hold.Hold())
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	var sends atomic.Int64
	answered := make(chan error, 1)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(context.Context) (struct{}, error) {
			sends.Add(1)
			return struct{}{}, nil
		})
		answered <- err
	}()
	err := testwait.Receive(t, "an answer of a request made during the held handshake (one that waits for nats.go's connection lock, which the handshake holds, gives none)", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || sends.Load() != 0 {
		t.Fatalf("a request made during the held handshake answered %v (unsent: %t) after %d sends, want ErrRequestLostWithConnection, unsent, and no send", err, RequestUnsent(err), sends.Load())
	}
	select {
	case <-hold.Ended():
		t.Fatal("the request answered only once the held handshake had ended")
	default:
	}
}
