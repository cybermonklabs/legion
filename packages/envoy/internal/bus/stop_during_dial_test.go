package bus_test

import (
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gatedRelay relays NATS connections to a server, so a test can hold a client's dial in flight.
// Once hold is called it holds each new connection before it dials the server, reporting it on
// held: the client's dial has connected and waits for the server's INFO, which is how a dial to a
// server that has not answered yet looks. open relays the connections held and every later one.
// Those still held when the test ends are closed.
type gatedRelay struct {
	listener net.Listener
	target   string
	relayed  string
	holding  atomic.Bool
	// held receives once for each connection the relay holds.
	held   chan struct{}
	opened chan struct{}
	open   func()
	// done is closed when the test ends.
	done chan struct{}
}

// startGatedRelay relays to the server uri names, from a loopback address of its own
// (testport.LoopbackIP), relaying every connection until hold. Its url is uri pointed at the
// relay.
func startGatedRelay(t *testing.T, uri string) *gatedRelay {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %q: %v", uri, err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	opened := make(chan struct{})
	r := &gatedRelay{
		listener: listener,
		target:   server.Host,
		relayed:  relayed.String(),
		held:     make(chan struct{}, 16),
		opened:   opened,
		open:     sync.OnceFunc(func() { close(opened) }),
		done:     make(chan struct{}),
	}
	t.Cleanup(func() {
		_ = listener.Close()
		close(r.done)
	})
	go r.serve()
	return r
}

func (r *gatedRelay) url() string { return r.relayed }

// hold holds each connection made from now on until open.
func (r *gatedRelay) hold() { r.holding.Store(true) }

func (r *gatedRelay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *gatedRelay) relay(client net.Conn) {
	defer func() { _ = client.Close() }()
	if r.holding.Load() {
		select {
		case r.held <- struct{}{}:
		case <-r.done:
			return
		}
		select {
		case <-r.opened:
		case <-r.done:
			return
		}
	}
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	_, _ = io.Copy(client, server)
}

// A recovery that is dialling when Drain stops the client neither installs the connection its dial
// produces nor reports the stop as a failure: the connection would be one nothing drains, and the
// stop is a shutdown. client.Conn.Close() stands in for nats.go closing the connection itself (the
// same authorization error twice, or an unclassified server -ERR), which is what starts that
// recovery in production. The relay holds the recovery's dial until Drain has returned, so the
// dial is in flight at the stop and connects only after it.
func TestARecoveryStoppedMidDialInstallsNothingAndLogsNoError(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startGatedRelay(t, uri)
	clientLogs := captureBusLogs()
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.WithLogger(clientLogs.logger))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := clientLogs.fromHere()

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	_ = client.Drain(5 * time.Second)
	relay.open()

	// The abandoned dial connects once the relay lets it through, and connectTrying closes the
	// connection it made, whose close callback logs a second "connection closed", the first being
	// the close above; a recovery that installed it instead leaves the client connected. The
	// recovery Drain stopped has written all it writes once a "recovery cancelled" is logged:
	// recoveries run one at a time (recover), and each writes that line last.
	waitFor(t, "the connection the abandoned dial made to be closed or installed, and the stopped recovery to end", func() bool {
		if client.Connected() {
			return true
		}
		written := logs.String()
		return strings.Count(written, `"msg":"envoy nats connection closed"`) >= 2 &&
			strings.Contains(written, "envoy nats recovery cancelled")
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
// a server that is gone leaves it, until nats.go's handshake times out. client.Conn.Close() stands
// in for nats.go closing the connection itself, as in the test above.
func TestARecoveryDiallingALostServerEndsAtTheStop(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startGatedRelay(t, uri)
	clientLogs := captureBusLogs()
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.WithLogger(clientLogs.logger))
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
	// writes. One that dials on waits out the held dial's handshake and connectRetryWait and then
	// dials again, which the relay reports on held before that recovery can log its end.
	waitFor(t, "the recovery to log its cancellation or an error, or to dial again", func() bool {
		return len(relay.held) > 0 || logs.errorLine() != "" ||
			strings.Contains(logs.String(), "envoy nats recovery cancelled")
	})
	if dials := len(relay.held); dials > 0 {
		t.Fatalf("the recovery dialled %d more times after Close stopped the client", dials)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a recovery stopped by Close logged an error: %s", line)
	}
}
