package bus

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A server at its own connection limit (a top-level max_connections) sends its INFO, then
// -ERR 'maximum connections exceeded', and closes the socket without reading the client's CONNECT
// (nats-server's createClient). nats.go writes CONNECT and PING apart (sendConnect's writeDirect),
// so the close can refuse the PING's write, "broken pipe" or "connection reset by peer", and
// nats.go returned that write's error, not the server's words it had already been sent. Each of 20
// connects through a bus dial (severableDialer) must end with the server's words. It catches a
// severableConn that returns a handshake write the server's close refused.
func TestAConnectAServerRefusesAtItsConnectionLimitEndsWithTheServersWords(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "max_connections: 1\n", nil, true)
	held := testwait.Until(t, "a held connection to take the server's one slot", func() (*nats.Conn, bool) {
		conn, err := nats.Connect(uri, nats.NoReconnect())
		return conn, err == nil
	})
	t.Cleanup(held.Close)
	limit := errors.New("nats: maximum connections exceeded")
	for try := 1; try <= 20; try++ {
		conn, err := nats.Connect(uri, nats.SetCustomDialer(newSeverableDialer((&net.Dialer{}).DialContext)),
			nats.NoReconnect(), nats.Timeout(5*time.Second))
		if err == nil {
			conn.Close()
			t.Fatalf("connect %d: the server took a connection past its max_connections of 1", try)
		}
		if !errors.Is(err, limit) {
			t.Fatalf("connect %d ended with %q, want the server's %q", try, err, limit)
		}
	}
}

// refusedConn is a socket whose peer has closed: each write fails with EPIPE, or with failure when
// one is set.
type refusedConn struct {
	net.Conn
	failure error
}

func (c refusedConn) Write([]byte) (int, error) {
	if c.failure != nil {
		return 0, c.failure
	}
	return 0, &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}
}

func (refusedConn) SetDeadline(time.Time) error { return nil }

// repliedThenClosedConn is a socket whose peer read the client's writes, sent replies, and closed:
// reads return replies, then io.EOF, and the close refuses each write that begins with refused
// (EPIPE), as a write after it would be. It is a whole net.Conn, so no method nats.go calls on
// the socket is left to a nil one.
type repliedThenClosedConn struct {
	replies *strings.Reader
	refused []byte
}

func (c *repliedThenClosedConn) Read(b []byte) (int, error) { return c.replies.Read(b) }

func (c *repliedThenClosedConn) Write(b []byte) (int, error) {
	if bytes.HasPrefix(b, c.refused) {
		return refusedConn{}.Write(b)
	}
	return len(b), nil
}

func (*repliedThenClosedConn) Close() error { return nil }

func (*repliedThenClosedConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
}

func (*repliedThenClosedConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4222}
}

func (*repliedThenClosedConn) SetDeadline(time.Time) error { return nil }

func (*repliedThenClosedConn) SetReadDeadline(time.Time) error { return nil }

func (*repliedThenClosedConn) SetWriteDeadline(time.Time) error { return nil }

// A peer that answers the connect's PING with a PING of its own and then its PONG, and closes, has
// refused the PONG nats.go writes to its PING (readConnectReply). The connect through a bus dial
// must end with that refusal: reported written, the refused PONG let nats.go read on to the peer's
// PONG and return a connection on a closed socket with no error (Review2404big, 3 of 3 at
// 95460f1f). It catches a severableConn that reports a refused PONG of the handshake written.
func TestAConnectWhosePeerClosedOnTheClientsPongEndsWithThatRefusal(t *testing.T) {
	t.Parallel()
	peer := &repliedThenClosedConn{
		replies: strings.NewReader("INFO {\"server_id\":\"peer\",\"version\":\"2.15.4\",\"proto\":1,\"max_payload\":1048576}\r\n" +
			"PING\r\nPONG\r\n"),
		refused: []byte("PONG\r\n"),
	}
	dial := func(context.Context, string, string) (net.Conn, error) { return peer, nil }
	conn, err := nats.Connect("nats://127.0.0.1:4222", nats.SetCustomDialer(newSeverableDialer(dial)),
		nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err == nil {
		conn.Close()
		t.Fatal("the connect returned a connection, and no error, on a socket whose peer's close refused the client's PONG")
	}
	if !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("the connect ended with %v, want the refused PONG's %v", err, syscall.EPIPE)
	}
}

// A bus socket reports written only a write of a plaintext connect's handshake that the peer's
// close refused, the CONNECT or the PING after it. A PONG's write and a TLS record's are returned
// as they failed: nats.go reads past a refused PONG itself (readConnectReply), and a TLS record is no
// NATS protocol line. nats.go clears the handshake's deadline when the handshake ends
// (processConnectInit); from then on a refused write is returned as it failed, as is a handshake
// write that failed for any other reason. It catches a severableConn that hides every refused
// write, which would leave nats.go writing into a closed socket after it connected.
func TestABusSocketReportsWrittenOnlyAHandshakeWriteThePeersCloseRefused(t *testing.T) {
	t.Parallel()
	conn := &severableConn{Conn: refusedConn{}, socket: refusedConn{}}
	if n, err := conn.Write([]byte("PING\r\n")); err != nil || n != len("PING\r\n") {
		t.Fatalf("a handshake write the peer's close refused = %d, %v; want it reported written", n, err)
	}
	if _, err := conn.Write([]byte("PONG\r\n")); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("a PONG's write the peer's close refused = %v, want %v: nats.go reads past that refusal itself, and a PONG reported written lets a PONG the server sent before its close finish the connect", err, syscall.EPIPE)
	}
	if _, err := conn.Write([]byte{0x16, 0x03, 0x01, 0x00, 0x05}); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("a TLS record's write the peer's close refused = %v, want %v", err, syscall.EPIPE)
	}
	timedOut := &severableConn{Conn: refusedConn{failure: os.ErrDeadlineExceeded}, socket: refusedConn{}}
	if _, err := timedOut.Write([]byte("PING\r\n")); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a handshake write past its deadline = %v, want %v", err, os.ErrDeadlineExceeded)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		t.Fatalf("clear the handshake's deadline: %v", err)
	}
	if _, err := conn.Write([]byte("PUB a 0\r\n\r\n")); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("a write after the handshake the peer's close refused = %v, want %v", err, syscall.EPIPE)
	}
}
