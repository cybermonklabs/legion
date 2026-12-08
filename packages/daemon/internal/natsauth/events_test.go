package natsauth_test

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

// signalled is the option, after natsauth.LogEvents, that sends on each channel once the handler
// LogEvents installed has run: the test waits on what it saw logged.
func signalled(asyncErr, disconnected, reconnected, closed chan<- struct{}) nats.Option {
	return func(o *nats.Options) error {
		logErr, logDisconnect, logReconnect, logClose := o.AsyncErrorCB, o.DisconnectedErrCB, o.ReconnectedCB, o.ClosedCB
		o.AsyncErrorCB = func(c *nats.Conn, s *nats.Subscription, err error) {
			logErr(c, s, err)
			notify(asyncErr)
		}
		o.DisconnectedErrCB = func(c *nats.Conn, err error) {
			logDisconnect(c, err)
			if err != nil {
				notify(disconnected)
			}
		}
		o.ReconnectedCB = func(c *nats.Conn) {
			logReconnect(c)
			notify(reconnected)
		}
		o.ClosedCB = func(c *nats.Conn) {
			logClose(c)
			notify(closed)
		}
		return nil
	}
}

// notify sends on ch unless it already holds a signal, so a repeated event never blocks nats.go's
// callback goroutine.
func notify(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// lockedBuffer is a log destination the connection's callback goroutine writes while the test reads.
type lockedBuffer = testlog.Buffer

// wait fails t unless ch receives within 10s.
func wait(t *testing.T, ch <-chan struct{}, what string, out *lockedBuffer) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s was not reported within 10s; log: %s", what, out.String())
	}
}

// A subscription and a publish the server refuses the connection are each logged at error naming
// the subject, from the server's asynchronous refusal: the connection itself stays up, and
// otherwise nats.go's default handler would write them to stderr alone.
func TestAPermissionTheServerRefusesIsLoggedAtError(t *testing.T) {
	seed, public := testnkeys.User(t)
	const denied, deniedPublish = "notifications.envoy.exceptions.notifications.role.>", "notifications.role.denied"
	_, url := testnats.StartNkeyAuthorizedUsers(t, testnats.NkeyUser{
		Public:      public,
		Permissions: `{ subscribe: { deny: ["` + denied + `"] }, publish: { deny: ["` + deniedPublish + `"] } }`,
	})
	var out lockedBuffer
	refused := make(chan struct{}, 2)
	conn, err := natsauth.Connect([]string{url}, seed, t.Name(), nats.Timeout(5*time.Second),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
		signalled(refused, make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)))
	if err != nil {
		t.Fatalf("connect as the user: %v", err)
	}
	t.Cleanup(conn.Close)
	if _, err := conn.SubscribeSync(denied); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := conn.Publish(deniedPublish, []byte("{}")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	for range 2 {
		wait(t, refused, "the server's refusal", &out)
	}
	logged := out.String()
	for _, want := range []string{
		`level=ERROR msg="NATS refused the daemon a permission: its NATS user lacks that grant" operation=subscription subject=` + denied,
		`level=ERROR msg="NATS refused the daemon a permission: its NATS user lacks that grant" operation=publish subject=` + deniedPublish,
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("log = %s\nwant a line containing %s", logged, want)
		}
	}
	if strings.Contains(logged, seed) {
		t.Errorf("log carries the seed: %s", logged)
	}
}

// fakeServer starts a NATS server that admits one client, answers its first PING, and then writes
// the raw protocol lines in then to it; it returns the server's URL.
func fakeServer(t *testing.T, then string) string {
	t.Helper()
	return fakeServerAnswering(t, "PONG\r\n"+then)
}

// fakeServerAnswering starts a NATS server that admits one client and writes answer, raw protocol
// lines, in reply to its first PING; it returns the server's URL.
func fakeServerAnswering(t *testing.T, answer string) string {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.WriteString(c, `INFO {"server_id":"fake","version":"2.10.0","proto":1,"max_payload":1048576}`+"\r\n")
		lines := bufio.NewReader(c)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "PING") {
				break
			}
		}
		_, _ = io.WriteString(c, answer)
		_, _ = io.Copy(io.Discard, c)
	}()
	return "nats://" + ln.Addr().String()
}

// A server's fatal -ERR closes the connection and, in nats.go v1.55.0, passes its cause to the
// async error handler before the close, so the close is logged once at error with it, and an
// error that ends the daemon's consumers names it from the connection.
func TestAFatalServerErrorIsNamedFromTheConnection(t *testing.T) {
	var out lockedBuffer
	closed := make(chan struct{}, 1)
	conn, err := natsauth.Connect([]string{fakeServer(t, "-ERR 'Maximum Control Line Exceeded'\r\n")}, "", t.Name(), nats.Timeout(5*time.Second),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
		signalled(make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1), closed))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	wait(t, closed, "the close", &out)
	stopped := errors.New("consume: the connection closed")
	got := natsauth.WithLastError(stopped, conn)
	if !errors.Is(got, stopped) || !strings.Contains(got.Error(), "Maximum Control Line Exceeded") {
		t.Errorf("WithLastError = %q, want it to wrap %q and name the server's -ERR", got, stopped)
	}
	want := `level=ERROR msg="NATS connection closed" error="nats: Maximum Control Line Exceeded"`
	if logged := out.String(); strings.Count(logged, "NATS connection closed") != 1 || !strings.Contains(logged, want) {
		t.Errorf("log = %s\nwant exactly one line containing %s", logged, want)
	}
}

// A server's bytes the NATS client cannot parse end the connection with an error the client
// formats from them - its parser's (`nats: Parse Error [0]: '…'`), processMsgArgs' for a MSG line
// it cannot read, processErr's for a -ERR it names no refusal for, and the CONNECT handshake's for
// a line in place of PONG - and a made-up secret in those bytes prints nowhere: not in the `NATS
// connection lost` line of a connection that reconnects, not in the `NATS connection closed` line
// of one that does not, and not in Connect's error; each names the failure as a protocol error from
// the server. The control is the same server sending a valid PING after the handshake: the
// connection stays up, and no line names a protocol error.
func TestAServersUnreadableBytesPrintNoneOfThem(t *testing.T) {
	const secret = "madeUpServerBytesSecret0123456789"
	requireNoRun := func(t *testing.T, what, text string) {
		t.Helper()
		for i := 0; i+10 <= len(secret); i++ {
			if run := secret[i : i+10]; strings.Contains(text, run) {
				t.Fatalf("%s holds %q, a run of the made-up secret: %s", what, run, text)
			}
		}
	}
	for _, tc := range []struct {
		name, bytes string
		reconnects  bool // a connection that reconnects reports the error as the disconnect's cause
	}{
		{"a protocol operation the parser does not know", "XYZ " + secret + "\r\n", true},
		{"a MSG line processMsgArgs cannot read", "MSG legion.x " + secret + "\r\n", true},
		{"a -ERR nats.go names no refusal for", "-ERR 'Unknown Refusal " + secret + "'\r\n", false},
	} {
		t.Run(tc.name+", the connection closed", func(t *testing.T) {
			var out lockedBuffer
			closed := make(chan struct{}, 1)
			conn, err := natsauth.Connect([]string{fakeServer(t, tc.bytes)}, "", t.Name(), nats.Timeout(5*time.Second), nats.NoReconnect(),
				natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
				signalled(make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1), closed))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			wait(t, closed, "the close", &out)
			requireNoRun(t, "the log", out.String())
			requireNoRun(t, "WithLastError", natsauth.WithLastError(errors.New("consume: the connection closed"), conn).Error())
			if want := `level=ERROR msg="NATS connection closed" error="a protocol error from the server"`; !strings.Contains(out.String(), want) {
				t.Errorf("log = %s\nwant a line containing %s", out.String(), want)
			}
		})
		if !tc.reconnects {
			continue
		}
		t.Run(tc.name+", the connection lost", func(t *testing.T) {
			var out lockedBuffer
			lost := make(chan struct{}, 1)
			conn, err := natsauth.Connect([]string{fakeServer(t, tc.bytes)}, "", t.Name(), nats.Timeout(time.Second),
				nats.ReconnectWait(10*time.Millisecond), nats.MaxReconnects(1),
				natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
				signalled(make(chan struct{}, 1), lost, make(chan struct{}, 1), make(chan struct{}, 1)))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			wait(t, lost, "the lost connection", &out)
			conn.Close()
			requireNoRun(t, "the log", out.String())
			if want := `level=WARN msg="NATS connection lost" error="a protocol error from the server"`; !strings.Contains(out.String(), want) {
				t.Errorf("log = %s\nwant a line containing %s", out.String(), want)
			}
		})
	}
	t.Run("control: a valid PING after the handshake", func(t *testing.T) {
		var out lockedBuffer
		closed := make(chan struct{}, 1)
		conn, err := natsauth.Connect([]string{fakeServer(t, "PING\r\n")}, "", t.Name(), nats.Timeout(5*time.Second), nats.NoReconnect(),
			natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
			signalled(make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1), closed))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(conn.Close)
		select {
		case <-closed:
			t.Fatalf("the connection closed on a valid PING: %s", out.String())
		case <-time.After(time.Second):
		}
		if !conn.IsConnected() || strings.Contains(out.String(), "a protocol error from the server") {
			t.Errorf("connected %t, log = %s; want connected and no protocol error", conn.IsConnected(), out.String())
		}
	})
	t.Run("a line in place of PONG, Connect's error", func(t *testing.T) {
		conn, err := natsauth.Connect([]string{fakeServerAnswering(t, "XYZ "+secret+"\r\n")}, "", t.Name(), nats.Timeout(5*time.Second), nats.NoReconnect())
		if err == nil {
			conn.Close()
			t.Fatal("Connect connected to a server that answered PING with no PONG")
		}
		requireNoRun(t, "Connect's error", err.Error())
		if err.Error() != "a protocol error from the server" {
			t.Errorf("Connect = %q, want a protocol error from the server", err)
		}
	})
}

// A permission refusal stays the connection's LastError while it lives, and is no cause of
// anything later: WithLastError does not name it on the live connection, and the daemon's own
// Close afterwards logs no close.
func TestTheDaemonsOwnCloseAfterARefusalLogsNoClose(t *testing.T) {
	var out lockedBuffer
	refused, closed := make(chan struct{}, 1), make(chan struct{}, 1)
	conn, err := natsauth.Connect([]string{fakeServer(t, "-ERR 'Permissions Violation for Subscription to \"legion.denied\"'\r\n")}, "", t.Name(), nats.Timeout(5*time.Second),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
		signalled(refused, make(chan struct{}, 1), make(chan struct{}, 1), closed))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	wait(t, refused, "the refusal", &out)
	if conn.LastError() == nil {
		t.Fatal("the refusal is not the connection's LastError, so this test proves nothing")
	}
	stopped := errors.New("consume: stopped")
	if got := natsauth.WithLastError(stopped, conn); got != stopped {
		t.Errorf("WithLastError on the live connection = %q, want %q alone", got, stopped)
	}
	conn.Close()
	// A close callback, when there is one, is dispatched at once; a second is ample.
	select {
	case <-closed:
	case <-time.After(time.Second):
	}
	if logged := out.String(); strings.Contains(logged, "NATS connection closed") {
		t.Errorf("the daemon's own close was logged:\n%s", logged)
	}
}

// A connection lost with no reconnect to follow is a terminal close, logged once at error with the
// connection's cause.
func TestAConnectionLostWithoutReconnectLogsOneClose(t *testing.T) {
	proxy := dropProxy(t, strings.TrimPrefix(testnats.URL(t), "nats://"))
	var out lockedBuffer
	closed := make(chan struct{}, 1)
	conn, err := natsauth.Connect([]string{"nats://" + proxy.addr}, "", t.Name(), nats.Timeout(5*time.Second), nats.NoReconnect(),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
		signalled(make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1), closed))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	proxy.drop()
	wait(t, closed, "the close", &out)
	logged := out.String()
	if strings.Count(logged, "NATS connection closed") != 1 || !strings.Contains(logged, `level=ERROR msg="NATS connection closed" error=`) {
		t.Errorf("log = %s\nwant exactly one line containing the closed error line", logged)
	}
}

// The asynchronous error lines name their error by its class (natsconn.ConnectionClass), as every
// NATS line does: an error nats.go formatted from what the server sent (its parser's, quoting the
// bytes), or any other it has no class for, prints none of its text; nats.go's own fixed words print
// as they are. The control is the slow consumer's error, which prints whole.
func TestAnAsynchronousErrorPrintsItsClass(t *testing.T) {
	const marker = "madeUpAsyncErrorMarker0123456789"
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"the parser's error, quoting the bytes the server sent", errors.New("nats: Parse Error [0]: 'XYZ " + marker + "'"), "a protocol error from the server"},
		{"an error with no class", errors.New("websocket read of " + marker + " failed"), natsconn.ConnectionUnprinted},
		{"control: the slow consumer's error", nats.ErrSlowConsumer, nats.ErrSlowConsumer.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out lockedBuffer
			var o nats.Options
			if err := natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil)))(&o); err != nil {
				t.Fatalf("LogEvents: %v", err)
			}
			o.AsyncErrorCB(nil, nil, tc.err)
			for i := 0; i+10 <= len(marker); i++ {
				if run := marker[i : i+10]; strings.Contains(out.String(), run) {
					t.Fatalf("the log holds %q, a run of the made-up marker: %s", run, out.String())
				}
			}
			if want := `msg="NATS reported an asynchronous error" subject="" error="` + tc.want + `"`; !strings.Contains(out.String(), want) {
				t.Errorf("log = %s\nwant a line containing %s", out.String(), want)
			}
		})
	}
}

// An asynchronous error other than a permission refusal is logged at warn with the subject of the
// subscription it names: a slow consumer here.
func TestAnAsynchronousErrorIsLoggedWithItsSubscriptionSubject(t *testing.T) {
	var out lockedBuffer
	asyncErr := make(chan struct{}, 1)
	conn, err := natsauth.Connect([]string{testnats.URL(t)}, "", t.Name(), nats.Timeout(5*time.Second),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
		signalled(asyncErr, make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	const subject = "legion.test.slow"
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		t.Fatalf("set pending limits: %v", err)
	}
	for range 5 {
		if err := conn.Publish(subject, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	wait(t, asyncErr, "the slow consumer", &out)
	want := `level=WARN msg="NATS reported an asynchronous error" subject=` + subject + ` error="nats: slow consumer, messages dropped`
	if !strings.Contains(out.String(), want) {
		t.Errorf("log = %s\nwant a line containing %s", out.String(), want)
	}
}

// A connection the network drops is logged at warn with its cause, and its reconnect at info naming
// the server by its position in the servers the connection was configured with, never its URL.
func TestADisconnectAndItsReconnectAreLogged(t *testing.T) {
	upstream := strings.TrimPrefix(testnats.URL(t), "nats://")
	proxy := dropProxy(t, upstream)
	var out lockedBuffer
	disconnected, reconnected := make(chan struct{}, 1), make(chan struct{}, 1)
	conn, err := natsauth.Connect([]string{"nats://" + proxy.addr}, "", t.Name(), nats.Timeout(5*time.Second),
		nats.ReconnectWait(10*time.Millisecond), nats.ReconnectJitter(0, 0),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))),
		signalled(make(chan struct{}, 1), disconnected, reconnected, make(chan struct{}, 1)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	proxy.drop()
	wait(t, disconnected, "the disconnect", &out)
	wait(t, reconnected, "the reconnect", &out)
	conn.Close()
	logged := out.String()
	for _, want := range []string{
		`level=WARN msg="NATS connection lost" error=`,
		`level=INFO msg="NATS connection restored" server="1 of 1"` + "\n",
	} {
		if strings.Count(logged, want) != 1 {
			t.Errorf("log = %s\nwant exactly one line containing %s", logged, want)
		}
	}
	if strings.Contains(logged, proxy.addr) {
		t.Errorf("log = %s\nwant no line naming the server's address %s", logged, proxy.addr)
	}
}

// proxy forwards every connection to its address on to upstream until drop closes them.
type proxy struct {
	addr  string
	mu    sync.Mutex
	conns []net.Conn
}

// dropProxy is a proxy to upstream, closed with t.
func dropProxy(t *testing.T, upstream string) *proxy {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{addr: ln.Addr().String()}
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", upstream)
			if err != nil {
				client.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(server, client); server.Close() }()
			go func() { _, _ = io.Copy(client, server); client.Close() }()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		p.drop()
	})
	return p
}

// drop closes every connection forwarded so far.
func (p *proxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}
