package bus

import (
	"context"
	"errors"
	"testing"
)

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
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || sends != 0 {
		t.Fatalf("a request made after nats.go closed the connection answered %v (unsent: %t) after %d sends, want ErrRequestLostWithConnection, unsent, and no send", err, RequestUnsent(err), sends)
	}
}
