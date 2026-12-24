package bus_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"github.com/sjawhar/envoy/internal/testwait"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	"github.com/sjawhar/envoy/internal/testnats"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
)

// connectedClearedWithin is how long Connected may go on reading up after the link was cut while
// a run of the reconnect hooks is under way. The clear is one atomic store from the connection's
// own disconnect callback, so this is scheduling alone. A flag that reads up for as long as a
// hook runs reports a cut link as live to its readers (/healthz, the listener's self-health
// monitor, dispatch/outbox's lease) for as long again.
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
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	proxy := startRelayProxy(t, uri)
	client, err := bus.Connect([]string{proxy.url()}, bus.WithName(t.Name()))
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

	// The hooks end and the link comes back: the flag is kept by the callbacks throughout, so the
	// client reads connected again.
	if ended.CompareAndSwap(false, true) {
		close(finish)
	}
	proxy.delay.Store(0)
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
