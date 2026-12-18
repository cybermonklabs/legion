package bus

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/clock"
)

// awaitingFirstConnection reports whether the client connects in the background and nats.go has
// yet to connect it for the first time.
func (c *Client) awaitingFirstConnection() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.awaitingConnection
}

// JS is the client's JetStream context. Its requests wait for no connection: one nats.go refuses
// while it reconnects the connection fails at once as ErrReconnecting (namedRequests), so a caller
// names no error of it again.
func (c *Client) JS() nats.JetStreamContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.js
}

// jetStreamHandle is the client's connection and the jetstream handle on it (jetStreamOn), read
// together: a send that reads them after the client replaced its connection goes out on the new
// one.
func (c *Client) jetStreamHandle() (*nats.Conn, jetstream.JetStream) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn, c.jetStream
}

// Connected reports whether the client currently has a live NATS connection. It reads the flag
// the connection's events keep (connectedConn, noteConnection) rather than the connection
// itself, so it waits neither on the client's lock nor on nats.go's, which nats.go holds through a
// reconnect's dial and handshake, up to the connect timeout at a time. So a Connected call made
// during a handshake answers at once, and no other call waits behind it. The keeper's pass, an
// outbox batch's check and a /healthz read call it.
func (c *Client) Connected() bool {
	return c.ConnectedConn() != nil
}

// ConnectedConn is the connection the client is installed on and connected over now, and nil
// while it has none: the flag Connected reads, as the connection it names. A caller that holds a
// connection of its own compares the two to tell whether it is still the client's, which no read
// of nats.Conn can answer: a connection the client replaced goes on reading connected while
// nats.go reconnects it. It is one atomic load, so it waits on no lock either.
func (c *Client) ConnectedConn() *nats.Conn {
	return c.connectedConn.Load()
}

type connectionReport struct {
	up         bool
	maxPayload int64
}

// noteConnection records what a connection's own events report: the connected flag and, on a
// connect or reconnect, the advertised payload limit. It records the report for nc, installed
// or not, so an install that comes after it reads it (markConnected), and updates the atomics
// only when nc is the connection the client has installed: nats.go reports the connect of a
// connection the client dialled before the client has made it c.Conn, and a flag set then would
// read connected while c.Conn still names the connection before it. A late report of a
// connection the client has since replaced moves nothing, and a report cannot land after a later
// one of its own connection: nats.go runs a connection's callbacks in order on one goroutine of
// that connection's, the client dials a replacement only for a connection that is closed, and
// the close is the last event of one.
func (c *Client) noteConnection(nc *nats.Conn, connected bool) {
	c.noteConnectionFlag(nc, connected)
	if !connected {
		return
	}
	// Report the state first. Sampling the payload limit can wait for a socket write.
	maxPayload := nc.MaxPayload()
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	report, known := c.connReports[nc]
	if !known || maxPayload <= 0 {
		return
	}
	report.maxPayload = maxPayload
	c.connReports[nc] = report
	if c.installedConn == nc {
		c.maxPayload.Store(maxPayload)
	}
}

func (c *Client) noteConnectionFlag(nc *nats.Conn, connected bool) {
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	if c.connReports == nil {
		c.connReports = make(map[*nats.Conn]connectionReport)
	}
	report := c.connReports[nc]
	report.up = connected
	c.connReports[nc] = report
	if c.installedConn != nc {
		return
	}
	if connected {
		c.connectedConn.Store(nc)
	} else {
		c.connectedConn.Store(nil)
	}
}

// markConnected records nc as the connection the client has installed and sets the connected
// flag from what nc's events have reported so far (noteConnection), or from dialedUp, how the dial
// returned nc, when they have reported nothing yet. It runs under c.mu, after c.Conn names nc, so a
// reader that sees the flag sees c.Conn too. An event of nc that the install did not see takes
// connFlagMu after it and moves the flag itself, so no order of the two leaves the flag at odds
// with nc's last event. It forgets every other connection's reports: none of them moves the flag
// again. A limit reported by its events takes precedence over the foreground dial's snapshot.
func (c *Client) markConnected(nc *nats.Conn, dialedUp bool, maxPayload int64) {
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	report, reported := c.connReports[nc]
	if !reported {
		report.up = dialedUp
	}
	if report.maxPayload == 0 {
		report.maxPayload = maxPayload
	}
	c.maxPayload.Store(report.maxPayload)
	c.connReports = map[*nats.Conn]connectionReport{nc: report}
	c.installedConn = nc
	if report.up {
		c.connectedConn.Store(nc)
		return
	}
	c.connectedConn.Store(nil)
}

// afterInstallForTest runs the client's afterInstall test hook, when one is set, once an install
// has set the connected flag and let go of c.mu: the moment a connection event can land after the
// install. Nothing outside a test sets it.
func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.afterInstall != nil {
		c.afterInstall(nc)
	}
}

// log is the logger the client writes its lines to: WithLogger's, or followsDefault, which also
// answers a zero-value Client (nil logger) rather than leaving a line to panic, and a nil one, which
// is what clientOwning finds for a connection no client owns.
func (c *Client) log() *slog.Logger {
	if c == nil {
		return followsDefault
	}
	return cmp.Or(c.logger, followsDefault)
}

// ownClock is the clock the client's own timers run on (WithClock): clock.Real for a client that
// set none, a zero-value Client, and a nil one, which is what clientOwning finds for a connection
// no client owns.
func (c *Client) ownClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.clock, clock.Real())
}

// ownDialClock is the clock the wait between the client's connect tries runs on (WithDialClock):
// clock.Real for a client that set none, a zero-value Client, and a nil one.
func (c *Client) ownDialClock() clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return cmp.Or(c.dialClock, clock.Real())
}

// jetStreamWait is the wait of a JetStream request nats.go runs for the client: WithRequestWait's,
// or RequestTimeout, the bus's own, for a client that set none, a zero-value Client, and a nil one
// (clientOwning's for a connection no client owns).
func (c *Client) jetStreamWait() time.Duration {
	if c == nil {
		return RequestTimeout
	}
	return cmp.Or(c.requestWait, RequestTimeout)
}

// flushWait is nats.go's own wait for Flush: nats.Conn.Flush is FlushTimeout(10 * time.Second). It
// bounds a flush the client makes for its own subscriptions (flushWithinRequestWait) when no
// WithRequestWait set the client's wait, so every deployed client keeps nats.go's 10 s.
const flushWait = 10 * time.Second

// flushWithinRequestWait flushes conn, waiting for the server's answer to its PING up to the
// client's request wait (WithRequestWait), or flushWait for a client that set none, a zero-value
// Client and a nil one. It is the wait for one answer of the NATS server, as a JetStream request's
// is (jetStreamWait), so a test client whose requests wait to the shared give-up waits that long
// for its flush too. what names the flush, and the subject or lane it was for, in the error of one
// that ran out or failed.
func (c *Client) flushWithinRequestWait(conn *nats.Conn, what string) error {
	wait := flushWait
	if c != nil {
		wait = cmp.Or(c.requestWait, flushWait)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("bus: flush %s within %s: %w", what, wait, err)
	}
	return nil
}

// RequestWait is the client's own WithRequestWait wait: 0 for a client that set none, a zero-value
// Client and a nil one. No deployment sets WithRequestWait, so a deployed client answers 0 and its
// caller keeps a wait of its own. cmd/listener's publish route takes a wait set here, in place of
// its roleForwardTimeout, as a role forward's wait for the stream's acknowledgement, which is a wait
// for one answer of the NATS server.
func (c *Client) RequestWait() time.Duration {
	if c == nil {
		return 0
	}
	return c.requestWait
}

// confirmedWait bounds a request of the client's requestConfirmed whose caller set no deadline of
// its own: WithRequestWait's, or storedMessageWait for a client that set none, a zero-value
// Client, and a nil one. A test's client built through its connect helper so ends such a request
// at the test's give-up, not at the bus's ten seconds, which a loaded runner can pass.
func (c *Client) confirmedWait() time.Duration {
	if c == nil {
		return storedMessageWait
	}
	return cmp.Or(c.requestWait, storedMessageWait)
}

// streamReadWait bounds one read of the stream's state that SessionConsumers shares among its
// callers (sendStreamRead): WithRequestWait's, or sessionStreamReadWait for a client that set
// none, a zero-value Client, and a nil one.
func (c *Client) streamReadWait() time.Duration {
	if c == nil {
		return sessionStreamReadWait
	}
	return cmp.Or(c.requestWait, sessionStreamReadWait)
}

// ownStartGuard is the start's hang guard of the client (WithStartHangGuard): startHangGuard for a
// client that set none or one of zero or less, a zero-value Client, and a nil one (clientOwning's
// for a connection no client owns).
func (c *Client) ownStartGuard() time.Duration {
	if c == nil || c.startGuard <= 0 {
		return startHangGuard
	}
	return c.startGuard
}

// ownBucketReadTimeout is the bound of a bucket read the bus bounds itself on the client's
// connection (WithBucketReadTimeout): RequestTimeout for a client that set none or one of zero or
// less, a zero-value Client, and a nil one (clientOwning's for a connection no client owns).
func (c *Client) ownBucketReadTimeout() time.Duration {
	if c == nil || c.bucketReadTimeout <= 0 {
		return RequestTimeout
	}
	return c.bucketReadTimeout
}

// Connection is the client's connection now, read under its lock. A KV handle opened outside this
// package is opened on it (OpenKeyValue, roles.Buckets), and so is re-opened on the replacement
// after a connection event.
func (c *Client) Connection() *nats.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn
}

// ConnectionChanged returns a channel that is closed at the client's next connection event: a
// connection the client installs, the first or one it dialled to replace a closed one, and a
// disconnect, a reconnect in place or a close of a connection it dialled. A caller that waits for
// the connection to change takes the channel before it reads the connection's state, so an event
// between the read and the wait still wakes it.
func (c *Client) ConnectionChanged() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connChangedLocked()
}

// connChangedLocked returns the channel ConnectionChanged returns, making it when none is taken,
// for a caller that holds c.mu.
func (c *Client) connChangedLocked() chan struct{} {
	if c.connChanged == nil {
		c.connChanged = make(chan struct{})
	}
	return c.connChanged
}

// connectionChanged closes the channel ConnectionChanged returned, if one was taken, so that each
// caller waiting on it reads the connection again.
func (c *Client) connectionChanged() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connectionChangedLocked()
}

// connectionChangedLocked is connectionChanged for a caller that holds c.mu. The next channel is
// made when one is next taken, so an event nobody waits for allocates nothing.
func (c *Client) connectionChangedLocked() {
	if c.connChanged != nil {
		close(c.connChanged)
		c.connChanged = nil
	}
}

// HookedConnectionEvents is how many connection events this client's reconnect hooks have run to
// completion for: the count the last run that succeeded began at (rewatch). It is state about the
// client's own hooks, for a test that must wait for them and for nothing else. A hook a caller
// adds after the constructor returns can miss the first connection event, because a run of the
// hooks copies the list at its start (runReconnectHooks). ConnectOwningStream registers its
// reconcile hook inside the constructor, before a caller can add one, so this count covers that
// reconcile.
func (c *Client) HookedConnectionEvents() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hookedEvents
}

// RepairGrace is how long the reconnect hooks may be uncovered before a failed run of them is an
// operator's business. A failure under it is run again by the recovery within seconds
// (recoverUntilHealthy), so it is reported at WARN; at or past it the hooks have still not covered
// their connection event, the state behind them is stale, and the report is an ERROR.
// internal/kvwatch waits the same constant for a repair of a watcher that stopped before it
// reports it, so both halves of the same outage report at the same minute.
const RepairGrace = time.Minute

// HookStall reports how long the reconnect hooks have been due without a run that succeeded, zero
// while none is due, and the error of the last run that failed. That error is nil when no run has
// failed since the last run that succeeded (rewatch clears it on every success, even one a
// connection event overtook), so a caller can read a stall with no error behind it, which
// cmd/listener's /healthz reports as the stall alone. That handler is a reader, as
// reportHookFailure is, so this takes the client's state under mu and touches no connection, as
// Connected and SubOK do.
func (c *Client) HookStall() (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hooksDueSince.IsZero() {
		return 0, nil
	}
	// A clock a test moves itself can stand before the event it timed, and a wall clock can step
	// back, so the stall never reads as a negative duration.
	return max(c.now().Sub(c.hooksDueSince), 0), c.lastHookErr
}

// now reads the clock the client takes for its reconnect reporting and for the keeper's no-grant
// backoff (WithReconnectErrClock, keepBuckets), time.Now when it took none.
func (c *Client) now() time.Time {
	if c.reconnectErrClock == nil {
		return time.Now()
	}
	return c.reconnectErrClock()
}

// markHooksDueLocked counts a connection event the reconnect hooks have yet to cover, under mu,
// and starts the stall at it when the hooks were current. An event that lands while they are
// already due leaves the stall where it is: it is the first uncovered event that says how long the
// hooks' state has been stale.
func (c *Client) markHooksDueLocked() {
	c.connEvents++
	if c.hooksDueSince.IsZero() {
		c.hooksDueSince = c.now()
	}
}
