package bus

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestASecondReconnectRunsItsHooksWithoutWaitingOutTheFirstRunsRequest(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var mu sync.Mutex
	var runs []time.Time
	hookRan := make(chan struct{}, 1)
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		mu.Lock()
		runs = append(runs, time.Now())
		mu.Unlock()
		select {
		case hookRan <- struct{}{}:
		default:
		}
		return nil
	})

	proxy.cutAndArm(time.Second)
	dropped := testwait.Receive(t, "a stream request to reach the proxy after the first outage", proxy.dropped)
	testwait.Until(t, "the connection to be back after the second outage (the last read is its status)", func() (string, bool) {
		conn := client.Connection()
		if conn == nil {
			return "no connection", false
		}
		return conn.Status().String(), conn.IsConnected() && time.Since(dropped) > 3*time.Second
	})
	back := time.Now()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for {
		mu.Lock()
		for _, at := range runs {
			if at.After(back) || at.After(dropped.Add(3*time.Second)) {
				late := at.Sub(back)
				mu.Unlock()
				if late > 3*time.Second {
					t.Fatalf("the hooks first ran %s after the connection was back (%s after the second outage began), want within 3s: the reconnect's run waited for the first run's unanswered request", late, at.Sub(dropped))
				}
				t.Logf("the hooks ran %s after the connection was back", late)
				return
			}
		}
		mu.Unlock()
		select {
		case <-hookRan:
		case <-deadline.C:
			t.Fatal("the hooks did not run within 15s of the connection being back")
		}
	}
}
