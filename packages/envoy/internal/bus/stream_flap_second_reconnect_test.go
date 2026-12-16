package bus

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
// flapProxy (stream_flap_request_test.go) drops the reconnect at its first $JS.API.STREAM request
// and refuses connections for 3 s; nats.go reconnects within a second or so of that. A hook added
// after the client's own records each run; this asks that a run begins within 3 s of the
// connection being back.
func TestASecondReconnectRunsItsHooksWithoutWaitingOutTheFirstRunsRequest(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	// No shared wait: the row's defect is a run held behind the first run's request for the client's own wait, RequestTimeout.
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, answered(t, WithName(t.Name()), WithRequestWait(RequestTimeout))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var mu sync.Mutex
	var runs []time.Time
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		mu.Lock()
		runs = append(runs, time.Now())
		mu.Unlock()
		return nil
	})

	proxy.cutAndArm(time.Second)
	dropped := testwait.Receive(t, "a stream request to reach the proxy after the first outage", proxy.dropped)
	// The connection is back once the proxy's 3 s refusal ends and nats.go reconnects.
	testwait.Until(t, "the connection to be back after the second outage (the last read is its status)", func() (string, bool) {
		conn := client.Connection()
		if conn == nil {
			return "no connection", false
		}
		return conn.Status().String(), conn.IsConnected() && time.Since(dropped) > 3*time.Second
	})
	back := time.Now()
	// The reading is each run's moment, so the give-up names when the hooks ran, or that none did.
	testwait.Until(t, "the reconnect's hooks to run after the connection was back (the last read is each run's moment)", func() ([]time.Time, bool) {
		mu.Lock()
		defer mu.Unlock()
		for _, at := range runs {
			if !at.After(back) && !at.After(dropped.Add(3*time.Second)) {
				continue
			}
			late := at.Sub(back)
			if late > 3*time.Second {
				t.Fatalf("the hooks first ran %s after the connection was back (%s after the second outage began), want within 3s: the reconnect's run waited for the first run's unanswered request", late, at.Sub(dropped))
			}
			t.Logf("the hooks ran %s after the connection was back", late)
			return slices.Clone(runs), true
		}
		return slices.Clone(runs), false
	})
}
