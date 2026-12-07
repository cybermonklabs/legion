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

// connectedClearedWithin is how long Connected may go on reading up after the link was cut while
// a run of the reconnect hooks is under way. The clear is one atomic store from the connection's
// own disconnect callback, so this is scheduling alone. A flag that reads up for as long as a
// hook runs reports a cut link as live to its readers (/healthz, the keeper's pass,
// dispatch/outbox's lease) for as long again.
const connectedClearedWithin = time.Second

// A cut must not wait behind the reconnect hooks. nats.go runs every callback of a connection one
// at a time on that connection's own dispatcher goroutine, so a reconnect callback that ran the
// hooks there - restoring the subscriptions and making the hooks' real requests - held the next
// disconnect callback behind it: the client read connected for as long as the hooks ran, which a
// deep review saw last 12.19 s after a cut. The client runs the hooks on a goroutine of its own
// instead, so the callback returns at once and the cut's clear lands on the dispatcher behind it.
func TestConnectedReadsDownAtACutWhileTheReconnectHooksRun(t *testing.T) {
	// Not parallel: Connected must read down within connectedClearedWithin (1 s) of the cut, a
	// wall-clock bound.
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.Answered(t, bus.WithName(t.Name()), bus.WithReconnectWait(bus.ShortReconnectWait))...)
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
	testwait.Receive(t, "the reconnect hooks to run after the reconnect", running)
	if !client.Connected() {
		t.Fatal("the client reads disconnected while the reconnect's hooks run on a live connection")
	}

	// Every connection from here is held before the proxy dials the server, so the reconnect that
	// follows the cut cannot put the flag back up while the row reads it.
	proxy.hold()
	cut := time.Now()
	proxy.drop()
	// The wait ends where the client reads the cut, and fails the row as soon as a read finds the
	// client still connected past connectedClearedWithin.
	took := testwait.Until(t, "the client to read the cut while its reconnect hooks run", func() (time.Duration, bool) {
		connected := client.Connected()
		took := time.Since(cut)
		if connected && took > connectedClearedWithin {
			t.Fatalf("the client still reads connected %s after the link was cut while its reconnect hooks run, want the cut read within %s", took.Round(time.Millisecond), connectedClearedWithin)
		}
		return took, !connected
	})
	t.Logf("the client read the cut %s after it, with the reconnect hooks still running", took.Round(time.Millisecond))

	// The hooks end and the link comes back: the flag is kept by the callbacks throughout, so the
	// client reads connected again.
	if ended.CompareAndSwap(false, true) {
		close(finish)
	}
	proxy.open()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
