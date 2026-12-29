package bus

import (
	"errors"
	"net"
	"net/url"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testsocks5"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestASeverableDialThroughTheProxyKeepsItsTCPSocket(t *testing.T) {
	t.Parallel()
	parsed, err := url.Parse(testnats.URL(t))
	if err != nil {
		t.Fatalf("parse the server's URL: %v", err)
	}
	proxy := testsocks5.Start(t, parsed.Host)
	proxied, err := socks5Proxy(proxiedLookup(proxy.Addr))
	if err != nil {
		t.Fatalf("read the proxy setting: %v", err)
	}
	dialer := newSeverableDialer(proxied.DialContext)
	conn, err := dialer.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatalf("dial the server through the proxy: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	kept := conn.(*severableConn)
	if _, ok := kept.socket.(*net.TCPConn); !ok {
		t.Fatalf("the dialer keeps a %T as the proxied connection's socket, want the *net.TCPConn under it", kept.socket)
	}
	if kept.socket == kept.Conn {
		t.Fatal("control: the proxy's dialer returned the TCP socket itself, so the row reads nothing it unwraps")
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it reads back something the whole process shares, every goroutine's stack, which HoldStalledWrite reads to find its stalled write, and that read stops the world.
func TestASeveredConnectionSendsNothingAPublishWaitedBehindAHeldWrite(t *testing.T) {
	testnats.RequireSocketQueues(t)
	const subject = "testbus.sever.marker"
	start := func(t *testing.T) (*Client, *testnats.HandshakeHold, *nats.Conn, chan *nats.Msg, chan error, func()) {
		t.Helper()
		client, hold := heldHandshakeClient(t)
		subscriber := testnats.Connect(t, testnats.URL(t))
		received := make(chan *nats.Msg, 16)
		if _, err := subscriber.ChanSubscribe(subject, received); err != nil {
			t.Fatalf("subscribe to the marker: %v", err)
		}
		if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the marker's subscription: %v", err)
		}
		conn := client.Connection()
		thaw := hold.HoldStalledWrite(t, conn)
		published := make(chan error, 1)
		go func() { published <- conn.Publish(subject, []byte("before")) }()
		testnats.RequireLockHeld(t, conn)
		select {
		case err := <-published:
			t.Fatalf("control: the marker's publish answered %v while a write held nats.go's lock", err)
		default:
		}
		return client, hold, conn, received, published, thaw
	}

	t.Run("the link moves", func(t *testing.T) {
		_, _, _, received, published, thaw := start(t)
		thaw()
		if err := testwait.Receive(t, "control: the marker's publish to answer once the link moved", published); err != nil {
			t.Fatalf("control: the marker's publish answered %v once the link moved", err)
		}
		if msg := testwait.Receive(t, "control: the marker to reach the subscriber once the link moved", received); string(msg.Data) != "before" {
			t.Fatalf("control: the subscriber received %q, want the marker", msg.Data)
		}
	})

	t.Run("severed while the publish waits", func(t *testing.T) {
		client, _, conn, received, published, thaw := start(t)
		severed := make(chan struct{})
		go func() {
			client.Sever()
			close(severed)
		}()
		testwait.Receive(t, "Sever to return while a write holds nats.go's lock", severed)
		testwait.Receive(t, "the marker's publish to answer after the sever", published)
		if !conn.IsClosed() {
			t.Fatalf("the severed connection is %v, want CLOSED", conn.Status())
		}
		thaw()
		testwait.Until(t, "the client's connection of its own after the sever", func() (bool, bool) {
			own := client.Connected() && client.Connection() != conn
			return own, own
		})
		replacement := client.Connection()
		if err := replacement.Publish(subject, []byte("after")); err != nil {
			t.Fatalf("publish the second marker on the replacement connection: %v", err)
		}
		if err := replacement.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the replacement connection: %v", err)
		}
		if msg := testwait.Receive(t, "control: the second marker to reach the subscriber", received); string(msg.Data) != "after" {
			t.Fatalf("the subscriber received %q before the second marker: the severed connection sent the publish that waited behind the held write", msg.Data)
		}
	})
}

func TestConfirmMarkedByConfirmsThroughTheCallersFlush(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect to the test's server: %v", err)
	}
	t.Cleanup(client.Close)
	written := client.MarkUnconfirmed()
	written()
	ended := errors.New("the caller's bound ended")
	var flushes int
	if client.ConfirmMarkedBy(func(*nats.Conn) error { flushes++; return ended }) {
		t.Error("ConfirmMarkedBy confirmed the marks although the caller's flush failed")
	}
	if !client.CarriesUnconfirmed() {
		t.Error("a failed flush cleared the mark of a write it had not confirmed")
	}
	var flushed error
	if !client.ConfirmMarkedBy(func(conn *nats.Conn) error {
		flushes++
		flushed = conn.FlushWithContext(testnats.Context(t))
		return flushed
	}) {
		t.Errorf("control: ConfirmMarkedBy did not confirm a taken write through the caller's flush (the flush answered %v)", flushed)
	}
	if client.CarriesUnconfirmed() {
		t.Error("control: a mark is left after a flush that confirmed every marked write")
	}
	if flushes != 2 {
		t.Errorf("ConfirmMarkedBy called the caller's flush %d times over two confirmations, want 2", flushes)
	}
}
