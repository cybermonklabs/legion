package bus_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// own disconnect callback, so this is scheduling alone. The bound it stands for is cmd/listener's
// delivery lease: its holder releases the machine's record once the receive signal has been down
// for 3 s (leaseReceiveLost), and a flag that reads up for as long as a hook runs pushes that
// release out by as long again.
const connectedClearedWithin = time.Second

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // Connected must read down within connectedClearedWithin (1 s) of the cut, a wall-clock bound.
func TestConnectedReadsDownAtACutWhileTheReconnectHooksRun(t *testing.T) {
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	running := make(chan struct{}, 1)
	finish := make(chan struct{})
	var ended atomic.Bool
	t.Cleanup(func() {
		if ended.CompareAndSwap(false, true) {
			close(finish)
		}
	})
	var runs atomic.Int32
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		if runs.Add(1) == 1 {
			running <- struct{}{}
			<-finish
		}
		return nil
	})

	proxy.drop()
	testwait.Receive(t, "the reconnect hooks to run after the reconnect", running)
	if !client.Connected() {
		t.Fatal("the client reads disconnected while the reconnect's hooks run on a live connection")
	}

	proxy.delay.Store(int64(time.Minute))
	cut := time.Now()
	proxy.drop()
	for client.Connected() {
		if took := time.Since(cut); took > connectedClearedWithin {
			t.Fatalf("the client still reads connected %s after the link was cut while its reconnect hooks run, want the cut read within %s", took.Round(time.Millisecond), connectedClearedWithin)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("the client read the cut %s after it, with the reconnect hooks still running", time.Since(cut).Round(time.Millisecond))

	if ended.CompareAndSwap(false, true) {
		close(finish)
	}
	proxy.delay.Store(0)
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
