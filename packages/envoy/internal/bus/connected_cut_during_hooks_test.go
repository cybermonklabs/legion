package bus_test

import (
	"context"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A cut must not wait behind the reconnect hooks. nats.go runs every callback of a connection one
// at a time on that connection's own dispatcher goroutine, so a reconnect callback that ran the
// hooks there - restoring the subscriptions and making the hooks' real requests - held the next
// disconnect callback behind it: the client read connected for as long as the hooks ran, which a
// deep review saw last 12.19 s after a cut. The client runs the hooks on a goroutine of its own
// instead, so the callback returns at once and the cut's clear lands on the dispatcher behind it.
// The row holds the hooks' first run until the client has read the cut, so a clear that waited
// behind the hooks would never come before the test's give-up.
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
		// Only the first run holds: the hooks run again for the cut below, and a second hook
		// stuck here would outlive the test.
		if runs.Add(1) == 1 {
			running <- struct{}{}
			<-finish
		}
		return nil
	})

	// The first cut: the relay forwards again at once, so nats.go reconnects in place and the
	// reconnect's run of the hooks blocks in the hook above.
	proxy.drop()
	// The hooks' first run is the row's setup, not what it asserts, so the wait for it is the
	// shared wait, which gives up 30 s before the test binary's deadline and names what it waited
	// for.
	testwait.Receive(t, "the reconnect hooks to run after the reconnect", running)
	if !client.Connected() {
		t.Fatal("the client reads disconnected while the reconnect's hooks run on a live connection")
	}

	// Every connection from here is held before the proxy dials the server, so the reconnect that
	// follows the cut cannot put the flag back up while the row reads it.
	proxy.hold()
	proxy.drop()
	waitFor(t, "the client to read the cut while its reconnect hooks' first run is held", func() bool { return !client.Connected() })
	if got := runs.Load(); got != 1 {
		t.Fatalf("the reconnect hooks ran %d times by the time the client read the cut, want only the first run, still held", got)
	}

	// The hooks end and the link comes back: the flag is kept by the callbacks throughout, so the
	// client reads connected again.
	if ended.CompareAndSwap(false, true) {
		close(finish)
	}
	proxy.open()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
