//go:build infra8447pending

package bus

import (
	"context"
	"errors"
	"testing"
	"time"
)

// heldAnswerWait is the timeout a row gives a Drain it makes while a handshake is held
// (testnats.HandshakeHold). No row waits on it for an answer: a row decides by order,
// an answer while the handshake is still held, and bounds the wait only by the test's deadline.
const heldAnswerWait = 10 * time.Second

// endRunningLife ends the life of client's connection that requests are bound to, if one runs, so
// the row's next request begins one.
func endRunningLife(client *Client) {
	client.mu.Lock()
	end := client.takeLifeLocked()
	client.mu.Unlock()
	client.endLifeNow(end)
}

// A request made once nats.go has closed the connection is never sent, though a life of the
// connection a request of the client's start began still runs: every request reads whether the
// connection is connected (requestLife), which nats.go set CLOSED before Close returned, so Request
// answers ErrRequestLostWithConnection, unsent, without calling send. The proxy refuses every dial
// from its cut on, so the client's recovery cannot replace the connection before the request.
//
// The control is this row with requestLife taking a running life without reading the connection's
// status: the request is sent, and send is called.
func TestARequestMadeAfterNatsGoClosedTheConnectionIsNeverSent(t *testing.T) {
	t.Parallel()
	client, proxy := proxiedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if _, err := Request(ctx, client, func(context.Context) (struct{}, error) { return struct{}{}, nil }); err != nil {
		t.Fatalf("the request that begins the life answered %v", err)
	}
	proxy.Cut()
	client.Connection().Close()
	sends := 0
	_, err := Request(ctx, client, func(context.Context) (struct{}, error) {
		sends++
		return struct{}{}, nil
	})
	if !errors.Is(err, ErrRequestLostWithConnection) || !requestUnsent(err) || sends != 0 {
		t.Fatalf("a request made after nats.go closed the connection answered %v (unsent: %t) after %d sends, want ErrRequestLostWithConnection, unsent, and no send", err, requestUnsent(err), sends)
	}
}
