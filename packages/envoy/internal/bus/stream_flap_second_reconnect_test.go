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

// The case beside TestAFlapDuringTheEnsuresRequestRunsTheSecondDisconnectHookAtOnce: the run of
// the reconnect hooks that met the second outage is off nats.go's callback goroutine now, so the
// second disconnect's hooks run at once; but its stream request is still unanswered on the
// connection that dropped. When the connection is back, the reconnect that brings it back is due a
// run of the hooks of its own, which re-watch the KV caches the second disconnect told to stop
// following and ensure the stream on the server reached. Runs take turns (rewatch), so a first run
// that waits out its request's whole bound (the JetStream context's MaxWait, the test's give-up
// here) holds the second reconnect's run behind it, and every cache answers from a bucket it does
// not follow for that long while the connection is up.
//
// flapProxy (stream_flap_request_test.go) drops the reconnect at its first $JS.API.STREAM request
// and refuses connections until the test admits them. A hook added after the client's own reports
// each run that reaches it once the test has admitted the reconnect after the second outage, and
// that is not over (RunEnded): the first run's context ended with its connection, so such a run is
// the second reconnect's, and it comes before the test's give-up only where the first run did not
// wait out its request.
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
