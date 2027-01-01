//go:build testhooks

package bus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// If this test fails because it is brittle, delete it.
func TestAFlapRunsTheSecondDisconnectHookAtOnce(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	var armed atomic.Bool
	secondOutage := make(chan time.Time, 1)
	read := func(ctx context.Context, conn *nats.Conn) (string, error) {
		if armed.CompareAndSwap(true, false) {
			server.Stop(t)
			for conn.IsConnected() {
				time.Sleep(5 * time.Millisecond)
			}
			secondOutage <- time.Now()
		}
		return natsversion.ConnectedVersion(ctx, conn)
	}
	client, err := ConnectOwningStream([]string{uri}, WithName(t.Name()), WithConnectedVersion(read))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	disconnects := make(chan time.Time, 8)
	client.AddDisconnectHook(func() { disconnects <- time.Now() })

	server.Stop(t)
	testwait.Receive(t, "the first disconnect hook to run once the server stopped", disconnects)
	armed.Store(true)
	server.Start(t)
	down := testwait.Receive(t, "the reconnect's ensure to read the server version", secondOutage)
	if late := testwait.Receive(t, "the second disconnect hook to run", disconnects).Sub(down); late > 2*time.Second {
		t.Fatalf("the second disconnect hook ran %s after the second outage began, want at once: the ensure hook held nats.go's callback goroutine", late)
	}
	server.Start(t)
}
