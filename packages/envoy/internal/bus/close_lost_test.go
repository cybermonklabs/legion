package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// bindRequest is a request made now under ctx on c's connection, as each helper makes one: the
// connection's watch (watchConnection), the context the request waits under, which ends at the
// watch's loss (connWatch.bound), and the func that releases that wait and names the request's
// answer as the helper names it (connWatch.lossOf).
func (c *Client) bindRequest(ctx context.Context) (context.Context, func(error) error) {
	watch := c.watchConnection()
	bound, stop := watch.bound(ctx)
	return bound, func(err error) error {
		stop()
		named, _ := watch.lossOf(ctx, bound, err)
		return named
	}
}

// connectionCloses is nats.go's answer for a request whose connection closed, is closing or was
// forced to reconnect under it, one row each, and one of them wrapped as a caller wraps it: the
// classes bindRequest names a lost request on a running client (closedUnder). nats.ErrDisconnected
// is nats.go v1.55.0's answer for a request a forced reconnect cut off (newRequest, nats.go
// :4962-4966).
var connectionCloses = []error{
	nats.ErrConnectionClosed,
	nats.ErrConnectionDraining,
	nats.ErrDrainTimeout,
	nats.ErrNoServers,
	nats.ErrDisconnected,
	fmt.Errorf("nats: the reply's channel was closed: %w", nats.ErrConnectionClosed),
}

// The same KV read without the gate, made fifty times by its -count, answers
// ErrRequestLostWithConnection whichever of nats.go's answer and the end of the connection's life
// comes first, so the close of a running client's connection never reaches a caller as
// nats.ErrConnectionClosed.
func TestAReadARunningClientsConnectionCloseCutOffIsLost(t *testing.T) {
	t.Parallel()
	client, relay := heldClient(t)
	kv := lostReplyBucket(t, client)
	held := relay.Hold("$JS.API.DIRECT.GET.KV_envoy_lost_reply")
	answered := make(chan error, 1)
	go func() {
		_, _, err := BoundedOn(t.Context(), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold a reply", held.Withheld())
	client.Connection().Close()
	err := testwait.Receive(t, "an answer of the read the connection's close cut off", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read a running client's connection close cut off answered %v, want ErrRequestLostWithConnection", err)
	}
	relay.Drop()
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the row's wait: %v", err)
	}
}
