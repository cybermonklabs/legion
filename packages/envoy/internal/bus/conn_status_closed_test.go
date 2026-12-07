package bus

import (
	"context"
	"errors"
	"testing"
)

// A request on a withLossAtOnce client made once nats.go has closed its connection is never sent:
// connForRequest reads the connection down and RequestOnConnection answers
// ErrRequestLostWithConnection, unsent, without calling send. The proxy refuses every dial from
// its cut on, so recovery cannot replace the connection before the request.
//
// The control disables connForRequest's fast failure for a closed connection: the request waits
// for a replacement rather than answering the loss.
func TestARequestMadeAfterNatsGoClosedTheConnectionIsNeverSent(t *testing.T) {
	t.Parallel()
	client, proxy := proxiedClient(t, withLossAtOnce())
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if _, err := RequestOnConnection(ctx, client, func(context.Context) (struct{}, error) { return struct{}{}, nil }); err != nil {
		t.Fatalf("the request that begins the life answered %v", err)
	}
	proxy.Cut()
	client.Connection().Close()
	sends := 0
	_, err := RequestOnConnection(ctx, client, func(context.Context) (struct{}, error) {
		sends++
		return struct{}{}, nil
	})
	if !errors.Is(err, ErrRequestLostWithConnection) || !requestUnsent(err) || sends != 0 {
		t.Fatalf("a request made after nats.go closed the connection answered %v (unsent: %t) after %d sends, want ErrRequestLostWithConnection, unsent, and no send", err, requestUnsent(err), sends)
	}
}
