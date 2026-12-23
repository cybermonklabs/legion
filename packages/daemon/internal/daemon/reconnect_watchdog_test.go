package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fakeConnStatus is reconnectWatchdog's test double for *nats.Conn: a test sets connected and err
// directly, without a real connection or a NATS server.
type fakeConnStatus struct {
	mu        sync.Mutex
	connected bool
	closed    bool
	err       error
}

func (c *fakeConnStatus) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// IsClosed reports closed, which a test sets to end the watchdog as a closed connection does.
func (c *fakeConnStatus) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *fakeConnStatus) LastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *fakeConnStatus) set(connected bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected, c.err = connected, err
}

// The watchdog of a connection ends when the connection closes, with no context to end it: a
// fresh generation's watchdog is started from its dial with none (workflowRuntime.connect), and
// the consumers close that connection when the record stops selecting it. A closed connection
// reports itself disconnected, so a watchdog that did not stop would warn about it forever, and
// one goroutine would be left for each generation the daemon ever dialled. The control is the
// watchdog without its IsClosed exit, under which this row's watchdog never returns.
func TestReconnectWatchdogEndsWhenItsConnectionCloses(t *testing.T) {
	t.Parallel()
	logBuf := &logtest.Buffer{}
	w := &workflowRuntime{log: slog.New(slog.NewTextHandler(logBuf, nil)), reconnectPollInterval: 5 * time.Millisecond, reconnectWarnEvery: 20 * time.Millisecond}
	conn := &fakeConnStatus{connected: true}
	done := make(chan struct{})
	go func() {
		w.reconnectWatchdogWith(context.Background(), conn, "legion-go-CAPTURE-github/RFuDfoOI3HLgXUdIZvZnZx")
		close(done)
	}()
	conn.mu.Lock()
	conn.connected, conn.closed = false, true
	conn.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("the watchdog of a closed connection was still watching after 5 s; it logged:\n%s", logBuf.String())
	}
	if strings.Contains(logBuf.String(), "NATS has not reconnected") {
		t.Fatalf("the watchdog warned about a connection that closed: %q", logBuf.String())
	}
}

// A NATS reconnect that keeps failing a non-auth handshake — a server that accepts the TCP
// connection but never completes the protocol handshake, say — retries forever under
// natsauth.ReconnectForever behind one "NATS connection lost" line, stuck in RECONNECTING, since
// LogEvents' DisconnectedErrCB and ReconnectedCB each fire once per disconnect/reconnect pair and
// say nothing while stuck between them. reconnectWatchdog is what gives an operator a periodic
// signal instead: a warn every reconnectWarnEvery naming the downtime so far and the connection's
// own LastError, and none at all while connected.
func TestReconnectWatchdogWarnsWhileDisconnectedNotWhileConnected(t *testing.T) {
	t.Parallel()
	logBuf := &logtest.Buffer{}
	log := slog.New(slog.NewTextHandler(logBuf, nil))
	conn := &fakeConnStatus{connected: true}
	w := &workflowRuntime{log: log, reconnectPollInterval: 5 * time.Millisecond, reconnectWarnEvery: 20 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE"); close(done) }()

	time.Sleep(40 * time.Millisecond)
	if strings.Contains(logBuf.String(), "NATS has not reconnected") {
		t.Fatal("the watchdog warned while connected")
	}

	conn.set(false, errors.New("nats: protocol exception, INFO not received"))
	testwait.Eventually(t, "the watchdog warns while disconnected", func() bool {
		return strings.Contains(logBuf.String(), "NATS has not reconnected")
	})
	cancel()
	testwait.Receive(t, "the watchdog to return after its cancel", done)

	msg := logBuf.String()
	if !strings.Contains(msg, "downtime=") {
		t.Fatalf("warn log = %q, want it to name the downtime so far", msg)
	}
	if !strings.Contains(msg, "protocol exception, INFO not received") {
		t.Fatalf("warn log = %q, want it to name conn.LastError()", msg)
	}
}

// Once NATS reconnects, the watchdog's downtime clock and its own warn throttle both reset: a
// later disconnect waits out its own fresh warnEvery before its first warn, rather than reusing
// a downtime or a last-warned time left over from the previous disconnect. The connected interval
// here outlasts warnEvery itself, so a broken reset's leftover clocks would already be overdue the
// moment the second disconnect begins, and would warn within one poll tick of it — which the
// no-warn check below would catch. The two outages' errors print as two classes
// (natsconn.ConnectionClass), which tell their warns apart.
func TestReconnectWatchdogResetsAfterReconnecting(t *testing.T) {
	t.Parallel()
	const firstOutage, secondOutage = "nats: no servers available for connection", "connection refused"
	logBuf := &logtest.Buffer{}
	log := slog.New(slog.NewTextHandler(logBuf, nil))
	conn := &fakeConnStatus{connected: false, err: nats.ErrNoServers}
	warnEvery := 1200 * time.Millisecond
	w := &workflowRuntime{log: log, reconnectPollInterval: 5 * time.Millisecond, reconnectWarnEvery: warnEvery}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE"); close(done) }()

	testwait.Eventually(t, "the watchdog warns about the first outage", func() bool {
		return strings.Contains(logBuf.String(), firstOutage)
	})
	conn.set(true, nil)
	time.Sleep(3 * warnEvery / 2)
	logBuf.Reset()
	conn.set(false, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})

	// With a broken reset, disconnectedSince and warnedAt would still be the first outage's —
	// already more than warnEvery stale by now — so the very next poll tick would warn. A quarter
	// of warnEvery is many poll ticks (poll interval is 5ms here), long enough to catch that.
	time.Sleep(warnEvery / 4)
	if strings.Contains(logBuf.String(), secondOutage) {
		t.Fatalf("warned about the second outage before its own fresh warnEvery elapsed (the reset is broken): %q", logBuf.String())
	}

	testwait.Eventually(t, "the watchdog warns about the second outage once its own warnEvery elapses", func() bool {
		return strings.Contains(logBuf.String(), secondOutage)
	})
	msg := logBuf.String()
	match := reconnectDowntimeRe.FindStringSubmatch(msg)
	if match == nil {
		t.Fatalf("warn log = %q, want a parseable downtime=", msg)
	}
	downtime, err := time.ParseDuration(match[1])
	if err != nil {
		t.Fatalf("parse downtime %q: %v", match[1], err)
	}
	// Counted from the second disconnect alone, downtime is close to warnEvery. Counted
	// cumulatively from the first disconnect (connected interval included, as a broken reset
	// would), it would be well over twice that.
	if downtime >= 2*warnEvery {
		t.Fatalf("second outage's downtime = %v, want close to warnEvery (%v), not cumulative since the first outage began", downtime, warnEvery)
	}
	cancel()
	testwait.Receive(t, "the watchdog to return after its cancel", done)
}

var reconnectDowntimeRe = regexp.MustCompile(`downtime=(\S+)`)

// A watchdog that warned on the very first poll after a disconnect — downtime=0s, rounded down
// from whatever the poll interval happened to be — would be close to as noisy as nats.go's own
// default 2s reconnect wait: the deep review measured about one ordinary reconnect in five
// tripping it. The first warn must wait for the downtime itself to reach warnEvery, exactly as
// pollHoldReleaseWith holds its own first warn for holdWarnAfter, then warn every warnEvery after.
func TestReconnectWatchdogWarnsOnlyOnceDowntimeReachesWarnEvery(t *testing.T) {
	t.Parallel()
	logBuf := &logtest.Buffer{}
	log := slog.New(slog.NewTextHandler(logBuf, nil))
	conn := &fakeConnStatus{connected: true}
	warnEvery := 1200 * time.Millisecond
	w := &workflowRuntime{log: log, reconnectPollInterval: 50 * time.Millisecond, reconnectWarnEvery: warnEvery}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE"); close(done) }()

	conn.set(false, errors.New("handshake failure"))
	time.Sleep(warnEvery / 2)
	if strings.Contains(logBuf.String(), "NATS has not reconnected") {
		t.Fatalf("warned before downtime reached warnEvery: %q", logBuf.String())
	}

	testwait.Eventually(t, "the watchdog warns once downtime reaches warnEvery", func() bool {
		return strings.Contains(logBuf.String(), "NATS has not reconnected")
	})
	cancel()
	testwait.Receive(t, "the watchdog to return after its cancel", done)

	msg := logBuf.String()
	match := reconnectDowntimeRe.FindStringSubmatch(msg)
	if match == nil {
		t.Fatalf("warn log = %q, want a parseable downtime=", msg)
	}
	downtime, err := time.ParseDuration(match[1])
	if err != nil {
		t.Fatalf("parse downtime %q: %v", match[1], err)
	}
	if downtime < time.Second {
		t.Fatalf("first warn's downtime = %v (logged %q), want >= warnEvery (%v) — a downtime this low means it warned near the first poll, not once downtime reached warnEvery", downtime, match[1], warnEvery)
	}
}
