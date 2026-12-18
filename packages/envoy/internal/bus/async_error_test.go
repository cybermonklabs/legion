package bus

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

// A KV watcher's ordered consumer reports nats.ErrConsumerNotActive only while its connection is
// not connected - connected, nats.go resets the consumer instead - and every consumer Envoy runs
// with idle heartbeats is such a watcher. The report restates a disconnect the bus has already
// logged, once per watcher: six ERROR lines in one NATS gap of a deployment pin rehearsal. It is a
// WARN. Every other async error stays an ERROR (LEGION-278), "consumer not found" among them,
// bare or wrapped: a shutdown ends each KV watcher and deletes its consumer itself, before the
// connection's drain (kvwatch.Watcher.End), so a delete nats.go's drain reports belongs to a
// watcher nothing ended, and an ordered consumer nats.go failed to recreate wraps the error.
func TestAConsumerNotActiveReportIsAWarning(t *testing.T) {
	t.Parallel()
	logs := captureLogs()

	lines := newCallbackLines(logs.logger, "async-error-test")
	report := options(lines, "async-error-test", nil, connectCallbacks{}, nil).AsyncErrorCB
	report(nil, &nats.Subscription{Subject: "_INBOX.watcher"}, nats.ErrConsumerNotActive)
	report(nil, &nats.Subscription{Subject: "_INBOX.other"}, nats.ErrSlowConsumer)
	report(nil, &nats.Subscription{Subject: "_INBOX.recreate"}, fmt.Errorf("%w: recreating ordered consumer", nats.ErrConsumerNotFound))
	report(nil, &nats.Subscription{Subject: "_INBOX.drained"}, nats.ErrConsumerNotFound)

	// Only records that name the client count, so each report must carry its client's name.
	var levels []string
	for _, record := range recordsHandedBefore(t, lines, logs, "async-error-test") {
		levels = append(levels, fmt.Sprint(record["subject"], "=", record["level"]))
	}
	if got, want := strings.Join(levels, " "), "_INBOX.watcher=WARN _INBOX.other=ERROR _INBOX.recreate=ERROR _INBOX.drained=ERROR"; got != want {
		t.Fatalf("async error levels = %s, want %s", got, want)
	}
}

// The grant probe (SessionConsumers.ProbeConsumerCalls) asks the notification stream's consumer
// list ($JS.API.CONSUMER.LIST.<stream>) to learn whether the connection's user holds the session
// consumers' calls, which Dispatch's and every host's user do not (natsgrant.Dispatch,
// natsgrant.Host): their listener's probe draws the server's refusal, as the listener's sweep
// list does on such a user, and each caller reads that refusal from its own answer
// (ErrConsumerNotGranted) and logs its episode once (cmd/listener's grantRefusal). The async error
// report of that refusal restated it as an ERROR, about six an hour on Dispatch's listener. It is
// a DEBUG. Every other permissions violation stays an ERROR: the list of another stream, another
// consumer call on the stream, a subject that only begins with the list's, and a refusal of a
// subscription to the list's subject.
func TestARefusedSessionConsumerListIsNoError(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	lines := newCallbackLines(logs.logger, "consumer-list-refusal-test")
	report := options(lines, "consumer-list-refusal-test", nil, connectCallbacks{}, nil).AsyncErrorCB
	violation := func(text string) error { return fmt.Errorf("%w: %s", nats.ErrPermissionViolation, text) }
	for _, text := range []string{
		fmt.Sprintf("Permissions Violation for Publish to %q", "$JS.API.CONSUMER.LIST."+Stream),
		fmt.Sprintf("Permissions Violation for Publish to %q", "$JS.API.CONSUMER.LIST.OTHER"),
		fmt.Sprintf("Permissions Violation for Publish to %q", "$JS.API.CONSUMER.INFO."+Stream+".s-ses_a"),
		fmt.Sprintf("Permissions Violation for Publish to %q", "$JS.API.CONSUMER.LIST."+Stream+"_OTHER"),
		fmt.Sprintf("Permissions Violation for Subscription to %q", "$JS.API.CONSUMER.LIST."+Stream),
	} {
		report(nil, nil, violation(text))
	}

	var got []string
	for _, record := range recordsHandedBefore(t, lines, logs, "consumer-list-refusal-test") {
		got = append(got, fmt.Sprint(record["level"], " ", record["error"]))
	}
	want := []string{
		`ERROR nats: permissions violation: Permissions Violation for Publish to "$JS.API.CONSUMER.LIST.OTHER"`,
		`ERROR nats: permissions violation: Permissions Violation for Publish to "$JS.API.CONSUMER.INFO.` + Stream + `.s-ses_a"`,
		`ERROR nats: permissions violation: Permissions Violation for Publish to "$JS.API.CONSUMER.LIST.` + Stream + `_OTHER"`,
		`ERROR nats: permissions violation: Permissions Violation for Subscription to "$JS.API.CONSUMER.LIST.` + Stream + `"`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("async errors logged at INFO or above:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A server that closes or resets the connection during a reconnect's handshake - one restarting,
// as in TestListenerFollowsTheInterestRegistryAcrossNATSRestarts - makes nats.go report the read's
// error (io.EOF, or "connection reset by peer") to the async error callback with no subscription,
// and to nothing else. That is a failed reconnect attempt, logged as one: a WARN on the reconnect
// throttle, never an ERROR, which an operator's alert reads as a fault. The server here is a fake
// that completes the first handshake, drops that connection, and closes or resets every later one
// after reading its CONNECT, so the client's real reconnect loop reports exactly that read's
// error. Every other async error stays an ERROR: the same EOF reported for a connected
// connection, and a slow consumer.
func TestAHandshakeTheServerClosedIsAFailedReconnectAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// end ends a reconnect's connection once its CONNECT is read.
		end func(net.Conn)
		// read is what the client's failed read reports.
		read string
	}{
		{name: "closed", end: func(conn net.Conn) { _ = conn.Close() }, read: "EOF"},
		{name: "reset", end: func(conn net.Conn) {
			// No linger: the close sends a reset rather than a FIN.
			_ = conn.(*net.TCPConn).SetLinger(0)
			_ = conn.Close()
		}, read: "connection reset by peer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := captureLogs()
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			connected := make(chan net.Conn, 1)
			go func() {
				for first := true; ; first = false {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					_, _ = io.WriteString(conn, `INFO {"server_id":"fake","version":"2.10.29","proto":1,"max_payload":1048576}`+"\r\n")
					reader := bufio.NewReader(conn)
					// The CONNECT and the PING are both read before the connection ends: a close
					// that left the PING unread would reach the client as a reset, not an EOF.
					if _, err := reader.ReadString('\n'); err != nil { // CONNECT
						_ = conn.Close()
						continue
					}
					if _, err := reader.ReadString('\n'); err != nil { // PING
						_ = conn.Close()
						continue
					}
					if !first {
						row.end(conn) // the handshake's PING is never answered
						continue
					}
					_, _ = io.WriteString(conn, "PONG\r\n")
					connected <- conn
				}
			}()

			name := "handshake-" + row.name + "-test"
			url := "nats://" + listener.Addr().String()
			opts := options(newCallbackLines(logs.logger, name), name, []string{url}, connectCallbacks{}, nil)
			opts.ReconnectWait = 50 * time.Millisecond
			nc, err := opts.Connect()
			if err != nil {
				t.Fatalf("connect to the fake server: %v", err)
			}
			t.Cleanup(nc.Close)
			_ = (<-connected).Close()

			lines := func() []string {
				var out []string
				for _, record := range logs.records(t) {
					// The disconnect's own INFO line carries the EOF that ended the first
					// connection.
					text, _ := record["error"].(string)
					if record["name"] == name && strings.Contains(text, row.read) && record["msg"] != "envoy nats disconnected" {
						out = append(out, fmt.Sprint(record["level"], " ", record["msg"]))
					}
				}
				return out
			}
			testwait.UntilPolling(t, 20*time.Millisecond, "the client to report the handshake the server "+row.name, func() ([]string, bool) {
				reported := lines()
				return reported, len(reported) > 0
			})
			if got, want := lines()[0], "WARN envoy nats reconnect attempt failed"; got != want {
				t.Fatalf("a reconnect handshake the server %s logged %q, want %q", row.name, got, want)
			}
			for _, line := range lines() {
				if strings.HasPrefix(line, "ERROR") {
					t.Fatalf("a reconnect handshake the server %s logged %q", row.name, line)
				}
			}
		})
	}

	// The same EOF for a connection that is connected, and a slow consumer, stay ERRORs.
	other := captureLogs()
	otherLines := newCallbackLines(other.logger, "other-async-error-test")
	report := options(otherLines, "other-async-error-test", nil, connectCallbacks{}, nil).AsyncErrorCB
	report(&nats.Conn{}, nil, io.EOF)
	report(nil, &nats.Subscription{Subject: "_INBOX.slow"}, nats.ErrSlowConsumer)
	var levels []string
	for _, record := range recordsHandedBefore(t, otherLines, other, "other-async-error-test") {
		levels = append(levels, fmt.Sprint(record["level"], " ", record["msg"], " ", record["error"]))
	}
	if got, want := strings.Join(levels, " | "), "ERROR envoy nats async error EOF | ERROR envoy nats async error nats: slow consumer, messages dropped"; got != want {
		t.Fatalf("other async errors logged %q, want %q", got, want)
	}
}

// handshakeReadFailed takes every way a real read of a connection fails, read from real sockets:
// the peer's close, the peer's reset and a read past its deadline. An error the handshake builds
// itself, as a credentials callback's, is none of them.
func TestAHandshakeReadFailsTheWaysARealReadFails(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	readOf := func(t *testing.T, peer func(net.Conn), deadline time.Time) error {
		t.Helper()
		accepted := make(chan net.Conn, 1)
		go func() {
			conn, err := listener.Accept()
			if err == nil {
				accepted <- conn
			}
		}()
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		server := <-accepted
		t.Cleanup(func() { _ = server.Close() })
		peer(server)
		if !deadline.IsZero() {
			_ = conn.SetReadDeadline(deadline)
		}
		_, err = bufio.NewReader(conn).ReadString('\n')
		return err
	}
	closed := readOf(t, func(conn net.Conn) { _ = conn.Close() }, time.Time{})
	reset := readOf(t, func(conn net.Conn) {
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}, time.Time{})
	timedOut := readOf(t, func(net.Conn) {}, time.Now().Add(-time.Second))
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"the peer closed", closed, true},
		{"the peer reset", reset, true},
		{"the read's deadline passed", timedOut, true},
		{"a credentials callback failed", errors.New("nkey seed: bad file"), false},
	} {
		if row.err == nil {
			t.Fatalf("%s: the read did not fail", row.name)
		}
		if got := handshakeReadFailed(row.err); got != row.want {
			t.Errorf("%s (%v): handshakeReadFailed = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}

// A connection whose peer closes or resets it - a NATS server restarting, or a link dropped
// between the two - fails both of its loops: the read loop reports the loss as a disconnect, and
// nats.go's flusher reports a write of what the client had buffered to the async error callback,
// with no subscription (nats.go v1.55.0 flusher). Whichever runs first, it is one drop, so the
// flusher's report is a WARN; reported before the read loop marks the connection RECONNECTING it
// was an ERROR, which failed TestListenerReconnectWithBindInFlightShutsDownAfterForwardingRoles at
// its deliberate drop (`envoy nats async error … error="broken pipe"`). The errors are the
// kernel's own, read from writes to a real socket the peer reset. A write that failed for another
// reason, its deadline passed, stays an ERROR, as do a read reset and a write reported with a
// subscription. The last row sends the peer's reset through nats.go's own flusher on a connected
// client, as the drop did.
func TestAWriteThePeersCloseFailedIsAWarning(t *testing.T) {
	t.Parallel()
	reset, timedOut := realWriteErrors(t)
	// The flusher row sends the last of them, the "broken pipe" the listener logged in CI.
	if !errors.Is(reset[len(reset)-1], syscall.EPIPE) {
		t.Fatalf("the kernel failed the writes to the connection its peer reset with %v, want EPIPE last", reset)
	}
	_, uri := testnats.Start(t)
	connected, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(connected.Close)
	if status := connected.Status(); status != nats.CONNECTED {
		t.Fatalf("client is %v, want CONNECTED", status)
	}

	logs := captureLogs()
	const name = "peer-closed-write-test"
	lines := newCallbackLines(logs.logger, name)
	report := options(lines, name, nil, connectCallbacks{}, nil).AsyncErrorCB
	var want []string
	for _, err := range reset {
		report(connected, nil, err)
		want = append(want, "WARN "+natsconn.ConnectionClass(err))
	}
	report(connected, nil, timedOut)
	want = append(want, "ERROR "+natsconn.ConnectionClass(timedOut))
	report(connected, nil, io.EOF)
	want = append(want, "ERROR EOF")
	readReset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	report(connected, nil, readReset)
	want = append(want, "ERROR "+natsconn.ConnectionClass(readReset))
	report(connected, &nats.Subscription{Subject: "peer.closed.write"}, reset[len(reset)-1])
	want = append(want, "ERROR "+natsconn.ConnectionClass(reset[len(reset)-1]))
	var got []string
	for _, record := range recordsHandedBefore(t, lines, logs, name) {
		got = append(got, fmt.Sprint(record["level"], " ", record["error"]))
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("async errors of a connected client logged %q, want %q", got, want)
	}

	t.Run("through the flusher", func(t *testing.T) {
		t.Parallel()
		logs := captureLogs()
		const name = "peer-closed-flush-test"
		var fail atomic.Pointer[error]
		opts := options(newCallbackLines(logs.logger, name), name, []string{uri}, connectCallbacks{}, nil)
		opts.CustomDialer = dialerFunc(func(network, address string) (net.Conn, error) {
			conn, err := net.Dial(network, address)
			if err != nil {
				return nil, err
			}
			return &writeFailingConn{Conn: conn, fail: &fail}, nil
		})
		nc, err := opts.Connect()
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(nc.Close)
		// From here each write fails as the kernel failed a write to the connection its peer
		// reset, while the read side still reads: the flusher meets the reset first.
		fail.Store(&reset[len(reset)-1])
		if err := nc.Publish("peer.closed.flush", []byte("buffered")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		record := testwait.Until(t, "the flusher to report its failed write", func() (map[string]any, bool) {
			for _, record := range logs.records(t) {
				if record["name"] == name && record["msg"] == "envoy nats async error" {
					return record, true
				}
			}
			return nil, false
		})
		if status := nc.Status(); status != nats.CONNECTED {
			t.Fatalf("the client is %v once the flusher reported, want CONNECTED: the read loop ran first", status)
		}
		if got, want := fmt.Sprint(record["level"], " ", record["error"]), "WARN "+natsconn.ConnectionClass(reset[len(reset)-1]); got != want {
			t.Fatalf("the flusher's failed write was logged %q, want %q", got, want)
		}
	})
}

// realWriteErrors returns the errors the kernel gave writes to a loopback connection whose peer
// reset it, until two had failed (ECONNRESET, then EPIPE, on Linux), and the error of a write
// whose deadline had passed.
func realWriteErrors(t *testing.T) (reset []error, timedOut error) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	pair := func() (net.Conn, net.Conn) {
		accepted := make(chan net.Conn, 1)
		go func() {
			conn, err := listener.Accept()
			if err == nil {
				accepted <- conn
			}
		}()
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		peer := testwait.Receive(t, "the loopback peer to accept", accepted)
		t.Cleanup(func() { _ = peer.Close() })
		return conn, peer
	}
	conn, peer := pair()
	_ = peer.(*net.TCPConn).SetLinger(0)
	_ = peer.Close()
	testwait.Until(t, "two writes to the connection its peer reset to fail", func() (string, bool) {
		if _, err := conn.Write([]byte("PUB x 0\r\n\r\n")); err != nil {
			reset = append(reset, err)
		}
		return fmt.Sprint(reset), len(reset) >= 2
	})
	stalled, _ := pair()
	_ = stalled.SetWriteDeadline(time.Now().Add(-time.Second))
	if _, timedOut = stalled.Write([]byte("PUB x 0\r\n\r\n")); timedOut == nil {
		t.Fatal("a write past its deadline did not fail")
	}
	return reset, timedOut
}

// dialerFunc is a nats.CustomDialer made of a function.
type dialerFunc func(network, address string) (net.Conn, error)

func (f dialerFunc) Dial(network, address string) (net.Conn, error) { return f(network, address) }

// writeFailingConn is a connection whose writes fail with the error fail holds once a row stores
// one, while its reads go on.
type writeFailingConn struct {
	net.Conn
	fail *atomic.Pointer[error]
}

func (c *writeFailingConn) Write(b []byte) (int, error) {
	if err := c.fail.Load(); err != nil {
		return 0, *err
	}
	return c.Conn.Write(b)
}

// Only the server's refusal of the client's core subscription, on its subject and in its queue
// group, reported by the connection the client holds, marks it refused (CoreSubOK), and so does a
// reload's revocation of its subject, which names a sid and no queue group. A refusal of a publish,
// of another subscription, of the same subject in another queue group or outside one, a revocation
// of another subject, and one a connection the client has replaced reports late, leave it as it
// is. The server quotes each name with %q, so a queue group holding a double quote is still its
// own. The errors are built as nats.go builds the one it hands the async error callback for a
// server's -ERR (processErr).
func TestOnlyTheServersRefusalOfTheCoreSubscriptionMarksItRefused(t *testing.T) {
	t.Parallel()
	violation := func(text string) error { return fmt.Errorf("%w: %s", nats.ErrPermissionViolation, text) }
	own := violation(`Permissions Violation for Subscription to "notifications.>" using queue "live"`)
	current := &nats.Conn{}
	for _, tc := range []struct {
		name  string
		queue string
		conn  *nats.Conn
		err   error
		want  bool
	}{
		{name: "its own refusal", conn: current, err: own, want: true},
		{name: "a publish refusal", conn: current, err: violation(`Permissions Violation for Publish to "notifications.>"`)},
		{name: "another subject", conn: current, err: violation(`Permissions Violation for Subscription to "notifications.role.>" using queue "live"`)},
		{name: "another queue group", conn: current, err: violation(`Permissions Violation for Subscription to "notifications.>" using queue "other"`)},
		{name: "no queue group", conn: current, err: violation(`Permissions Violation for Subscription to "notifications.>"`)},
		{name: "a reload's revocation", conn: current, err: violation(`Permissions Violation for Subscription to "notifications.>" (sid "3")`), want: true},
		{name: "a reload's revocation of another subject", conn: current, err: violation(`Permissions Violation for Subscription to "notifications.role.>" (sid "3")`)},
		{name: "a revocation from a replaced connection", conn: &nats.Conn{}, err: violation(`Permissions Violation for Subscription to "notifications.>" (sid "3")`)},
		{name: "its own refusal of a queue group holding a double quote", queue: `li"ve`, conn: current, err: violation(fmt.Sprintf("Permissions Violation for Subscription to %q using queue %q", "notifications.>", `li"ve`)), want: true},
		{name: "a replaced connection", conn: &nats.Conn{}, err: own},
		{name: "not a permissions violation", conn: current, err: errors.New(own.Error())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queue := cmp.Or(tc.queue, "live")
			client := &Client{Conn: current}
			client.subscriptions[coreSubscription] = recoverableSubscription{
				transport: coreSubscription,
				subject:   "notifications.>",
				queue:     queue,
				handler:   func(*nats.Msg) {},
			}
			client.onAsyncError(tc.conn, tc.err)
			if got := client.subscriptions[coreSubscription].refused; got != tc.want {
				t.Fatalf("refused = %t after %v, want %t", got, tc.err, tc.want)
			}
		})
	}
}
