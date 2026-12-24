package bus_test

import (
	"context"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestConnectedReadsDownAtACutWhileTheReconnectHooksRun(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.Answered(t, bus.WithName(t.Name()))...)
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

	proxy.hold()
	proxy.drop()
	waitFor(t, "the client to read the cut while its reconnect hooks' first run is held", func() bool { return !client.Connected() })
	if got := runs.Load(); got != 1 {
		t.Fatalf("the reconnect hooks ran %d times by the time the client read the cut, want only the first run, still held", got)
	}

	if ended.CompareAndSwap(false, true) {
		close(finish)
	}
	proxy.open()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
