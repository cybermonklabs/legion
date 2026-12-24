package bus

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestASecondReconnectRunsItsHooksWithoutWaitingOutTheFirstRunsRequest(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, answered(t, WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var admitted atomic.Bool
	runs := make(chan struct{}, 1)
	client.AddReconnectHook(func(ctx context.Context, conn *nats.Conn) error {
		if admitted.Load() && !RunEnded(ctx, conn) {
			select {
			case runs <- struct{}{}:
			default:
			}
		}
		return nil
	})

	proxy.cutAndArm()
	proxy.admit()
	testwait.Receive(t, "a stream request to reach the proxy after the first outage", proxy.dropped)
	admitted.Store(true)
	proxy.admit()
	testwait.Receive(t, "a run of the reconnect hooks for the reconnect after the second outage", runs)
}
