package bus

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The case beside TestAFlapDuringTheEnsuresRequestRunsTheSecondDisconnectHookAtOnce: the run of
// the reconnect hooks that met the second outage is off nats.go's callback goroutine now, so the
// second disconnect's hooks run at once; but its stream request is still unanswered on the
// connection that dropped. When the connection is back a moment later, the reconnect that brings it
// back is due a run of the hooks of its own, which re-watch the KV caches the second disconnect
// told to stop following and ensure the stream on the server reached. Runs take turns (rewatch),
// so a first run that waits out its request's whole bound (the JetStream context's MaxWait, 10 s)
// holds the second reconnect's run behind it, and every cache answers from a bucket it does not
// follow for that long while the connection is up.
//
// flapProxy (stream_flap_request_test.go) drops the reconnect at its first $JS.API.STREAM request,
// and nats.go redials a few milliseconds later. The proof is by order. Nothing but the run's own
// context ends the dropped request within the row (flapClientOptions), so a first run that waits
// for its answer holds every later run behind it for the rest of the row. A hook added after the
// client's own records each run with the connection's reconnect count at the run. The row waits
// until the connection is back after the second outage, connected at a count two past the one
// before the cut (the first outage's reconnect, on the connection the proxy then dropped, and the
// second's), and then for a run recorded at such a count. The first run never records one: its
// ensure, the hook before the row's, ends with the dropped request. A run held behind that request
// never begins inside the row, and the row gives up naming it: the reconnect's run waited for the
// first run's unanswered request.
func TestASecondReconnectRunsItsHooksWithoutWaitingOutTheFirstRunsRequest(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, flapClientOptions(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var runs testwait.Stream[uint64]
	client.AddReconnectHook(func(_ context.Context, conn *nats.Conn) error {
		runs.Add(conn.Stats().Reconnects)
		return nil
	})

	conn := client.Connection()
	back := conn.Stats().Reconnects + 2
	proxy.cutAndArm()
	testwait.Receive(t, "a stream request to reach the proxy after the first outage", proxy.dropped)
	testwait.Until(t, "the connection to be back after the second outage, connected at two reconnects past the cut (the last read is its status and count)", func() (string, bool) {
		reconnects := conn.Stats().Reconnects
		return fmt.Sprintf("%s at %d reconnects, back at %d", conn.Status(), reconnects, back), conn.IsConnected() && reconnects >= back
	})
	testwait.Next(t, "a run of the hooks at the reconnect after the second outage (the last read is the reconnect count of the last run recorded): a run held behind the first run's unanswered request never begins", &runs, func(reconnects uint64) bool {
		return reconnects >= back
	})
}
