package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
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

type watchdogRig struct {
	t     *testing.T
	clock *clocktest.Fake
	conn  *fakeConnStatus
	logs  *syncBuffer
	stop  context.CancelFunc
	done  chan struct{}
}

func startWatchdog(t *testing.T, conn *fakeConnStatus) *watchdogRig {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	r := &watchdogRig{t: t, clock: clocktest.New(time.Now()), conn: conn, logs: &syncBuffer{}, stop: stop, done: make(chan struct{})}
	w := &workflowRuntime{log: jsonLogger(r.logs), reconnectClock: r.clock}
	go func() {
		w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE")
		close(r.done)
	}()
	r.awaitPoll()
	return r
}

func (r *watchdogRig) awaitPoll() {
	r.t.Helper()
	next := r.clock.Now().Add(reconnectPollInterval)
	testwait.Until(r.t, fmt.Sprintf("the watchdog's one poll armed for %s", next), func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(next)
	})
}

func (r *watchdogRig) poll(n int) {
	r.t.Helper()
	for range n {
		r.clock.Advance(reconnectPollInterval)
		r.awaitPoll()
	}
}

func (r *watchdogRig) end() {
	r.t.Helper()
	r.stop()
	testwait.Receive(r.t, "the watchdog to return after its cancel", r.done)
}

func (r *watchdogRig) warns() []map[string]any {
	r.t.Helper()
	return loggedMessages(r.t, r.logs.String(), "NATS has not reconnected")
}

const pollsToWarn = int(reconnectWarnEvery / reconnectPollInterval)

// The watchdog of a connection ends when the connection closes, with no context to end it: a
// fresh generation's watchdog is started from its dial with none (workflowRuntime.connect), and
// the consumers close that connection when the record stops selecting it. A closed connection
// reports itself disconnected, so a watchdog that did not stop would warn about it forever, and
// one goroutine would be left for each generation the daemon ever dialled. The control is the
// watchdog without its IsClosed exit, under which this row's watchdog never returns.
func TestReconnectWatchdogEndsWhenItsConnectionCloses(t *testing.T) {
	t.Parallel()
	r := startWatchdog(t, &fakeConnStatus{connected: true})
	r.conn.mu.Lock()
	r.conn.connected, r.conn.closed = false, true
	r.conn.mu.Unlock()
	r.clock.Advance(reconnectPollInterval)
	testwait.Receive(t, "the watchdog of a closed connection to return at its next poll", r.done)
	if warns := r.warns(); len(warns) != 0 {
		t.Fatalf("the watchdog warned about a connection that closed: %v", warns)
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
	r := startWatchdog(t, &fakeConnStatus{connected: true})
	r.poll(2 * pollsToWarn)
	if warns := r.warns(); len(warns) != 0 {
		t.Fatalf("the watchdog warned while connected: %v", warns)
	}

	r.conn.set(false, errors.New("nats: protocol exception, INFO not received"))
	r.poll(1 + pollsToWarn)
	r.end()
	warns := r.warns()
	if len(warns) != 1 || warns[0]["level"] != "WARN" || warns[0]["connection"] != "legion-daemon CAPTURE" ||
		warns[0]["downtime"] != reconnectWarnEvery.String() || warns[0]["error"] != "nats: protocol exception, INFO not received" {
		t.Fatalf("the warns after %s disconnected = %v, want one WARN naming the connection, the downtime so far and conn.LastError()", reconnectWarnEvery, warns)
	}
}

// Once NATS reconnects, the watchdog's downtime clock and its own warn throttle both reset: a
// later disconnect waits out its own fresh warnEvery before its first warn, rather than reusing
// a downtime or a last-warned time left over from the previous disconnect. The connected interval
// here outlasts warnEvery itself, so a broken reset's leftover clocks would already be overdue the
// moment the second disconnect begins, and would warn within one poll of it. The two outages'
// errors print as two classes (natsconn.ConnectionClass), which tell their warns apart.
func TestReconnectWatchdogResetsAfterReconnecting(t *testing.T) {
	t.Parallel()
	r := startWatchdog(t, &fakeConnStatus{err: nats.ErrNoServers})
	r.poll(1 + pollsToWarn)
	if warns := r.warns(); len(warns) != 1 || warns[0]["error"] != nats.ErrNoServers.Error() {
		t.Fatalf("the warns about the first outage = %v, want one naming %q", warns, nats.ErrNoServers)
	}

	r.conn.set(true, nil)
	r.poll(3 * pollsToWarn / 2)
	r.conn.set(false, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})
	r.poll(pollsToWarn)
	if warns := r.warns(); len(warns) != 1 {
		t.Fatalf("the watchdog warned again before the second outage's own fresh warnEvery elapsed (the reset is broken): %v", warns)
	}

	r.poll(1)
	r.end()
	warns := r.warns()
	if len(warns) != 2 || !strings.Contains(fmt.Sprint(warns[1]["error"]), "connection refused") || warns[1]["downtime"] != reconnectWarnEvery.String() {
		t.Fatalf("the warns = %v, want a second naming connection refused at a downtime of %s, counted from the second disconnect alone", warns, reconnectWarnEvery)
	}
}

// A watchdog that warned on the very first poll after a disconnect — downtime=0s, rounded down
// from whatever the poll interval happened to be — would be close to as noisy as nats.go's own
// default 2s reconnect wait: the deep review measured about one ordinary reconnect in five
// tripping it. The first warn must wait for the downtime itself to reach warnEvery, exactly as
// pollHoldReleaseWith holds its own first warn for holdWarnAfter, then warn every warnEvery after.
func TestReconnectWatchdogWarnsOnlyOnceDowntimeReachesWarnEvery(t *testing.T) {
	t.Parallel()
	r := startWatchdog(t, &fakeConnStatus{connected: true})
	r.conn.set(false, errors.New("handshake failure"))
	r.poll(pollsToWarn)
	if warns := r.warns(); len(warns) != 0 {
		t.Fatalf("warned before downtime reached warnEvery: %v", warns)
	}

	r.poll(1)
	r.end()
	if warns := r.warns(); len(warns) != 1 || warns[0]["downtime"] != reconnectWarnEvery.String() {
		t.Fatalf("the warns once downtime reached warnEvery = %v, want one at a downtime of %s", warns, reconnectWarnEvery)
	}
}
