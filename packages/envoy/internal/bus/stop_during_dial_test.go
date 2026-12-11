package bus_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A recovery that is dialling when Drain stops the client neither installs the connection its dial
// produces nor reports the stop as a failure: the connection would be one nothing drains, and the
// stop is a shutdown. client.Conn.Close() stands in for nats.go closing the connection itself (the
// same authorization error twice, or an unclassified server -ERR), which is what starts that
// recovery in production. The relay holds the recovery's dial until Drain has returned. Its
// handshake either completes once the relay opens, or has already ended at nats.go's connect
// timeout (connectTimeout, 5 s, on the real clock). The dial clock (WithDialClock) stands still
// after bus.CallOnDialClock builds the client, so a try that times out before Drain cannot redial:
// the held link is the only recovery dial whose end the row must await.
func TestARecoveryStoppedMidDialInstallsNothingAndLogsNoError(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	clientLogs := captureBusLogs()
	const name = "recovery-stopped-mid-dial"
	dialClock := clocktest.New(time.Now())
	client, err := bus.CallOnDialClock(t, dialClock, "the constructor", func() (*bus.Client, error) {
		return bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithName(name), bus.WithLogger(clientLogs.logger), bus.WithDialClock(dialClock))...)
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := clientLogs.fromHere()

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	_ = client.Drain(bus.UntilGiveUp(t))
	relay.open()

	// The relay reports whether it delivered the server's PONG before reading the abandoned
	// dial's end. If it did, also await nats.go's DisconnectedErrCB then ClosedCB: the second
	// "connection closed" log, after the original connection's, orders both callbacks' lines
	// before the error read. Without PONG, a first handshake can fail at nats.go's connect timeout,
	// which closes it with callbacks disabled, so only the link's end is needed. The fixture
	// cannot tell when the deadline passes after the relay writes PONG but before nats.go reads
	// it: that failed handshake runs no callbacks, and this row would give up waiting for them.
	// A recovery that installed the connection instead leaves the client connected and the link
	// open. The stopped recovery writes its "recovery cancelled" line last, and recoveries run
	// one at a time (recover).
	linkEnded, pongDelivered := false, false
	waitFor(t, "the abandoned dial's link and any close callbacks to end or its connection to be installed, and the stopped recovery to end", func() bool {
		if client.Connected() {
			return true
		}
		if !linkEnded {
			select {
			case pongDelivered = <-relay.heldEnded:
				linkEnded = true
			default:
			}
		}
		return linkEnded && logs.count(name, "envoy nats recovery cancelled") > 0 &&
			(!pongDelivered || logs.count(name, "envoy nats connection closed") >= 2)
	})

	if client.Connected() {
		t.Fatal("the recovery installed the connection it dialled after Drain stopped the client")
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a recovery stopped by Drain logged an error: %s", line)
	}
}

// A recovery whose dial is in flight when Close stops the client ends at the stop: it logs the
// cancellation, dials no more, and never logs a reconnect failure. Its dial retries a lost server
// for up to ten attempts, connectRetryWait apart, so without that the recovery would outlive the
// client by seconds and then report a shutdown as an ERROR. The relay holds the dial unanswered, as
// a server that is gone leaves it, until nats.go's handshake times out (connectTimeout, 5 s from
// the dial, on the real clock). client.Conn.Close() stands in for nats.go closing the connection
// itself, as in the test above. The client waits between its dials on a dial clock of its own
// (WithDialClock), a fake that bus.CallOnDialClock moves past each wait the constructor arms and
// that nothing moves once the constructor has returned: a held dial whose handshake times out
// before the row's Close arms its wait there and dials no more, where on the real clock it would
// dial again a second later, before a Close that a loaded machine held up.
func TestARecoveryDiallingALostServerEndsAtTheStop(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	clientLogs := captureBusLogs()
	const name = "recovery-dialling-a-lost-server"
	dialClock := clocktest.New(time.Now())
	client, err := bus.CallOnDialClock(t, dialClock, "the constructor", func() (*bus.Client, error) {
		return bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithName(name), bus.WithLogger(clientLogs.logger), bus.WithDialClock(dialClock))...)
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := clientLogs.fromHere()

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	client.Close()

	// A recovery that ends at the stop logs its cancellation as it returns, the last line it
	// writes. One that dials on past the stop waits out the held dial's handshake and then the
	// wait after it on the dial clock, which nothing moves: it then never logs its end, and the
	// wait below gives up naming what it waited for; one that skips that wait dials again, which
	// the relay reports on held before that recovery can log its end.
	waitFor(t, "the recovery to log its cancellation or an error, or to dial again", func() bool {
		return len(relay.held) > 0 || logs.errorLine() != "" ||
			logs.count(name, "envoy nats recovery cancelled") > 0
	})
	if dials := len(relay.held); dials > 0 {
		t.Fatalf("the recovery dialled %d more times after Close stopped the client", dials)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a recovery stopped by Close logged an error: %s", line)
	}
}
