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
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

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
	logBuf := &syncBuffer{}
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
//
// The watchdog reads time.NewTicker, time.Now and time.Since itself and no clock.Clock, and this
// test drives it through fakeConnStatus and a log buffer alone, so it runs in a synctest bubble:
// each span is on the bubble's clock, and synctest.Sleep returns once the watchdog has handled
// every tick up to that moment. The first tick after the disconnect starts the downtime and the
// first tick at warnEvery past it warns, so by warnEvery and two ticks after the disconnect the
// warn is logged.
func TestReconnectWatchdogWarnsWhileDisconnectedNotWhileConnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logBuf := &syncBuffer{}
		log := slog.New(slog.NewTextHandler(logBuf, nil))
		conn := &fakeConnStatus{connected: true}
		w := &workflowRuntime{log: log, reconnectPollInterval: 5 * time.Millisecond, reconnectWarnEvery: 20 * time.Millisecond}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE"); close(done) }()

		synctest.Sleep(40 * time.Millisecond)
		if strings.Contains(logBuf.String(), "NATS has not reconnected") {
			t.Fatal("the watchdog warned while connected")
		}

		conn.set(false, errors.New("nats: protocol exception, INFO not received"))
		synctest.Sleep(w.reconnectWarnEvery + 2*w.reconnectPollInterval)
		if !strings.Contains(logBuf.String(), "NATS has not reconnected") {
			t.Fatalf("the watchdog did not warn %v after the disconnect, warnEvery and two ticks: %q", w.reconnectWarnEvery+2*w.reconnectPollInterval, logBuf.String())
		}
		cancel()
		testwait.ReceiveWithin(t, time.Minute, "the watchdog to return after its cancel", "the watchdog went on watching after its context was cancelled", done)

		msg := logBuf.String()
		if !strings.Contains(msg, "downtime=") {
			t.Fatalf("warn log = %q, want it to name the downtime so far", msg)
		}
		if !strings.Contains(msg, "protocol exception, INFO not received") {
			t.Fatalf("warn log = %q, want it to name conn.LastError()", msg)
		}
	})
}

// Once NATS reconnects, the watchdog's downtime clock and its own warn throttle both reset: a
// later disconnect waits out its own fresh warnEvery before its first warn, rather than reusing
// a downtime or a last-warned time left over from the previous disconnect. The connected interval
// here outlasts warnEvery itself, so a broken reset's leftover clocks would already be overdue the
// moment the second disconnect begins, and would warn within one poll tick of it — which the
// no-warn check below would catch. The two outages' errors print as two classes
// (natsconn.ConnectionClass), which tell their warns apart. Every span is on a synctest bubble's
// clock, as in TestReconnectWatchdogWarnsWhileDisconnectedNotWhileConnected.
func TestReconnectWatchdogResetsAfterReconnecting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const firstOutage, secondOutage = "nats: no servers available for connection", "connection refused"
		logBuf := &syncBuffer{}
		log := slog.New(slog.NewTextHandler(logBuf, nil))
		conn := &fakeConnStatus{connected: false, err: nats.ErrNoServers}
		warnEvery := 1200 * time.Millisecond
		w := &workflowRuntime{log: log, reconnectPollInterval: 5 * time.Millisecond, reconnectWarnEvery: warnEvery}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE"); close(done) }()

		synctest.Sleep(warnEvery + 2*w.reconnectPollInterval)
		if !strings.Contains(logBuf.String(), firstOutage) {
			t.Fatalf("the watchdog did not warn about the first outage within warnEvery and two ticks: %q", logBuf.String())
		}
		conn.set(true, nil)
		synctest.Sleep(3 * warnEvery / 2)
		logBuf.Reset()
		conn.set(false, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})

		// With a broken reset, disconnectedSince and warnedAt would still be the first outage's —
		// already more than warnEvery stale by now — so the very next poll tick would warn. A
		// quarter of warnEvery is many poll ticks (poll interval is 5ms here), long enough to catch
		// that.
		synctest.Sleep(warnEvery / 4)
		if strings.Contains(logBuf.String(), secondOutage) {
			t.Fatalf("warned about the second outage before its own fresh warnEvery elapsed (the reset is broken): %q", logBuf.String())
		}

		synctest.Sleep(warnEvery + 2*w.reconnectPollInterval)
		msg := logBuf.String()
		if !strings.Contains(msg, secondOutage) {
			t.Fatalf("the watchdog did not warn about the second outage once its own warnEvery elapsed: %q", msg)
		}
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
		testwait.ReceiveWithin(t, time.Minute, "the watchdog to return after its cancel", "the watchdog went on watching after its context was cancelled", done)
	})
}

var reconnectDowntimeRe = regexp.MustCompile(`downtime=(\S+)`)

// A watchdog that warned on the very first poll after a disconnect — downtime=0s, rounded down
// from whatever the poll interval happened to be — would be close to as noisy as nats.go's own
// default 2s reconnect wait: the deep review measured about one ordinary reconnect in five
// tripping it. The first warn must wait for the downtime itself to reach warnEvery, exactly as
// pollHoldReleaseWith holds its own first warn for holdWarnAfter, then warn every warnEvery after.
// Every span is on a synctest bubble's clock, as in
// TestReconnectWatchdogWarnsWhileDisconnectedNotWhileConnected.
func TestReconnectWatchdogWarnsOnlyOnceDowntimeReachesWarnEvery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logBuf := &syncBuffer{}
		log := slog.New(slog.NewTextHandler(logBuf, nil))
		conn := &fakeConnStatus{connected: true}
		warnEvery := 1200 * time.Millisecond
		w := &workflowRuntime{log: log, reconnectPollInterval: 50 * time.Millisecond, reconnectWarnEvery: warnEvery}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE"); close(done) }()

		conn.set(false, errors.New("handshake failure"))
		synctest.Sleep(warnEvery / 2)
		if strings.Contains(logBuf.String(), "NATS has not reconnected") {
			t.Fatalf("warned before downtime reached warnEvery: %q", logBuf.String())
		}

		synctest.Sleep(warnEvery + 2*w.reconnectPollInterval)
		if !strings.Contains(logBuf.String(), "NATS has not reconnected") {
			t.Fatalf("the watchdog did not warn once downtime reached warnEvery: %q", logBuf.String())
		}
		cancel()
		testwait.ReceiveWithin(t, time.Minute, "the watchdog to return after its cancel", "the watchdog went on watching after its context was cancelled", done)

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
	})
}
