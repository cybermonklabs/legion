package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// ErrRequestLostWithConnection ends a request whose connection was lost before its answer came:
// nats.go reported the connection the request went out on dropped - reconnecting, disconnected or
// closed - or the client found it replaced by another it dialled, closed, or reconnected in place
// (connWatch). The caller can no longer tell whether that answer will come. The server does not
// drop the request with the connection it came on: it holds that connection's subscriptions, and
// with them the route of a reply and a waiting pull request, until it reads the connection's close,
// so an answer it sends meanwhile can go into a socket nobody reads. And nats.go fails none that is
// waiting for its answer when its connection drops: it fails the pending flushes (processOpErr) but
// leaves its request map and every sync subscription waiting, so such a request would otherwise
// wait out its whole deadline for an answer that may never come.
//
// It is no answer of the server's. The request may have reached the server and been acted on
// before its answer was lost, so a caller that judges whether a call changed anything counts it
// as unanswered, and a caller that retries sends it again on the connection once that connection
// is back, rather than after a backoff: the failure says nothing about the request itself.
// Client.requestConfirmed returns it, and so do its form for a connection no bus client owns
// (RequestConfirmedOnConn: the operator's records copy, internal/bus/kvrecords, and the key list
// of a KeyValue no client owns), Client.RequestCore (the send route's connection probe), a KV call
// BoundedOn waits for, a call BoundedOnConnection waits for (roles.Buckets' reads), a JetStream
// request RequestOnConnection or RequestOnConnectionWithoutWait makes, and every request the bus's
// own places wait for beside the watch of a client's connection: each method of a legacy JetStream
// context the bus builds (namedRequests, refusalReads) but the durable bind's Subscribe, on every
// context but the stream ensure's, whose requests keep their own bounds (unwatchedJetStream), the
// role lane's forward (Client.StartRequestStoredTo, PendingForward.Wait), each KeyValue call that
// waits on the server (Get, GetRevision, Put, PutString, Create, Update, Delete, Purge, Status,
// ReadStreamState, StoredKeys' pages and tooLarge's read of the stream), the open of a KeyValue's
// jetstream handle (wrapKeyValue) and a watcher's stop (KeyWatcher.Stop). Rooms.Request returns it
// too, at a replacement or a close of its running client's connection alone: a drop and a reconnect
// in place keep its wait.
//
// Each of them answers it as a connectionLost, which names the client whose reconnect a retry
// waits for (Reconnected), none for the form no client owns, whether the request was sent
// (RequestUnsent), the connection of the bucket handle whose call it ended (onHandle), and
// nats.go's own answer where it gave one. On the session consumers' client a
// request made while its connection is down answers it too, at once and unsent (withLossAtOnce,
// connForRequest). A close of a running client's connection is such a loss, and so is a
// ForceReconnect: nats.go fails each request in its request map, and wakes each sync
// subscription, with nats.ErrConnectionClosed after a close and nats.ErrDisconnected after a
// ForceReconnect, before it reports the event (nats.go@v1.55.0 nats.go:2664-2678, :4962-4966,
// :6265, context.go:69-73),
// and a helper waiting for the request's answer reads that answer as the loss once the connection
// was lost (closedUnder, lossOf), so such a wait never ends with nats.ErrConnectionClosed on a
// running client; nor does the flush of a request's confirmed publish, which nats.go fails with
// that error at a drop or a close, or, sent once nats.go has begun to reconnect, keeps for the
// connection that comes back, and which the request's watch ends at the loss
// (publishConfirmedOn), nor a call of a KeyValue's or a KeyWatcher's on a handle of a connection
// the running client has replaced, which is the loss, unsent when the replacement came before the
// call (watchedOn): reconnect hooks move the client's stores' handles to the new connection, and
// Reconnected waits for a hook run before the retry.
// If that run fails before moving a handle, the retry can answer the loss again.
// Two closes are not losses and stay nats.go's nats.ErrConnectionClosed, which callers read as
// lasting: a client's own stop (Close, Drain), which recovers nothing (lostOrClosed), and a close
// answer for a JetStream context's request on a connection the client has replaced, read while the
// client's connection is connected and has not reconnected since the request began, which no
// retry on the client's connection answers.
// A client made with WithoutReconnect instead answers ErrConnectionEnded, which never matches this
// loss: no connection of that client can come back.
var ErrRequestLostWithConnection = errors.New("bus: the request was lost with its NATS connection")

type connWatch struct {
	client     *Client
	conn       *nats.Conn
	life       <-chan struct{}
	reconnects uint64
	changed    <-chan struct{}
}

func (c *Client) watchConnection() connWatch {
	watch := connWatch{client: c, changed: c.ConnectionChanged()}
	if watch.conn = c.Connection(); watch.conn != nil {
		watch.life = lifeOf(watch.conn).current()
		watch.reconnects = watch.conn.Stats().Reconnects
	}
	return watch
}

func (c *Client) watchConnectionWithin(ctx context.Context) (connWatch, bool) {
	return readWithin(ctx, c.watchConnection)
}

func (w *connWatch) lost() bool {
	for {
		if !lifeCurrent(w.life) {
			return true
		}
		select {
		case <-w.changed:
		default:
			return false
		}
		w.changed = w.client.ConnectionChanged()
		if w.lostAtEvent(nil) {
			return true
		}
	}
}

func (w *connWatch) lostRequest() bool {
	return !lifeCurrent(w.life) || w.client.Connection() != w.conn || !w.conn.IsConnected() ||
		w.conn.Stats().Reconnects != w.reconnects
}

func (w *connWatch) lostAtEvent(done <-chan struct{}) bool {
	watch := *w
	read := make(chan bool, 1)
	go func() { read <- watch.lostRequest() }()
	select {
	case lost := <-read:
		return lost
	case <-w.life:
		return true
	case <-done:
		return false
	}
}

func (w connWatch) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	go func() {
		for {
			select {
			case <-bounded.Done():
				return
			case <-w.life:
				w.client.lifeEndGateForTest()
				cancel(ErrRequestLostWithConnection)
				return
			case <-w.changed:
			}
			w.changed = w.client.ConnectionChanged()
			if w.lostAtEvent(bounded.Done()) {
				w.client.lifeEndGateForTest()
				cancel(ErrRequestLostWithConnection)
				return
			}
		}
	}()
	return bounded, func() { cancel(nil) }
}

func (c *Client) lifeEndGateForTest() {
	if c != nil && c.lifeEndGate != nil {
		c.lifeEndGate()
	}
}

func lostWithConnection(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrRequestLostWithConnection)
}

type connectionLost struct {
	client       *Client
	unsent       bool
	cause        error
	handle       *nats.Conn
	hookRunEnded <-chan struct{}
}

func (e *connectionLost) Error() string {
	if e.cause != nil {
		return ErrRequestLostWithConnection.Error() + ": " + e.cause.Error()
	}
	return ErrRequestLostWithConnection.Error()
}

func (e *connectionLost) Is(target error) bool { return target == ErrRequestLostWithConnection }

// Reconnected reports whether err is a request the loss of its client's connection cut off
// (connectionLost) and that client is connected again within ctx, so the caller sends the request
// again: it waits for the connection as a publish does (ensureConnWithContext), and dials a
// replacement for a connection nats.go has closed, until one is connected, ctx ends or the client
// stops. It reports true only once the client's connection is connected, so a caller that retries
// on it sends nothing before the reconnect, and false for each other end of that wait. Any other
// err, and a ctx that has ended, report false at once: the caller answers err as it always did.
// The caller releases what it holds before it calls this, since the wait lasts as long as the
// outage.
//
// A loss of a call on a bucket handle (onHandle) is retried through the handle the caller's store
// holds, which stays on the connection it was opened on until one of the client's reconnect hooks
// moves it (a store's Rewatch), and the hooks run only once the client is connected again: a call
// on a handle of a connection the client has replaced answers the loss again at once (watchedOn).
// So for such a loss it waits for the hooks too (awaitHandleMoved) before it reports true.
func Reconnected(ctx context.Context, err error) bool {
	var lost *connectionLost
	if !errors.As(err, &lost) || lost.client == nil || ctx.Err() != nil {
		return false
	}
	if lost.client.ensureConnWithContext(ctx) != nil {
		return false
	}
	return lost.handle == nil || lost.client.awaitHandleMoved(ctx, lost)
}

func (c *Client) awaitHandleMoved(ctx context.Context, lost *connectionLost) bool {
	c.mu.Lock()
	moved := c.Conn == lost.handle || c.connEvents == c.hookedEvents
	c.mu.Unlock()
	if moved {
		return true
	}
	if inHookRun(ctx) {
		return false
	}
	select {
	case <-lost.hookRunEnded:
		return true
	case <-ctx.Done():
		return false
	case <-c.stopCh:
		return false
	}
}

func onHandle(err error, conn *nats.Conn) error {
	var lost *connectionLost
	if !errors.As(err, &lost) || lost.client == nil || lost.handle != nil {
		return err
	}
	lost.client.mu.Lock()
	lost.handle, lost.hookRunEnded = conn, lost.client.hookRunEndedLocked()
	lost.client.mu.Unlock()
	return err
}

func (c *Client) hookRunEndedLocked() chan struct{} {
	if c.hookRunEnded == nil {
		c.hookRunEnded = make(chan struct{})
	}
	return c.hookRunEnded
}

func (c *Client) endHookRun() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hookRunEnded != nil {
		close(c.hookRunEnded)
		c.hookRunEnded = nil
	}
}

type hookRunKey struct{}

func inHookRun(ctx context.Context) bool {
	run, _ := ctx.Value(hookRunKey{}).(bool)
	return run
}

// RequestUnsent reports whether err is a request lost with its connection that sent nothing, its
// connection down at the call or its life ended before the send (connectionLost.unsent), so the
// server cannot hold what it asked. A caller that waited for the connection with its lock let go
// makes such a request again at once rather than as a retried failure. A request whose send began
// is never one, though the loss may have come before its bytes left.
func RequestUnsent(err error) bool {
	var lost *connectionLost
	return errors.As(err, &lost) && lost.unsent
}

func (c *Client) connForRequest(ctx context.Context) error {
	if c.withoutReconnect {
		return c.ensureConnWithContext(ctx)
	}
	if (c.lossAtOnce || LockHeld(ctx)) && !c.stopped() {
		c.mu.Lock()
		conn, awaiting := c.Conn, c.awaitingConnection
		c.mu.Unlock()
		if conn != nil && !awaiting {
			if !upWithinLockWait(conn) {
				return &connectionLost{client: c, unsent: true}
			}
			return nil
		}
	}
	return c.ensureConnWithContext(ctx)
}

type lockHeldKey struct{}

// WithLockHeld returns ctx marked as the context of calls its caller makes while it holds a lock of
// its own across them: a session's lock (cmd/listener's sessionLocks), a role's keep guard
// (roleKeepGuards). A call made under it while its connection is down sends nothing and answers the
// loss at once, unsent, rather than wait for the connection with that lock held: a request's wait
// for its connection (connForRequest), a stored forward's (startStoredForward), BoundedOn's and
// BoundedOnConnection's, and the resend a stored publish makes once its connection is back
// (sendStored), which it leaves to its caller. The caller lets its lock go, waits for the
// connection (Reconnected) and takes the lock again before it makes the call again.
// Every request on the session consumers' client answers so, marked or not,
// since every caller of that client holds such a lock (withLossAtOnce). The mark is a value of ctx,
// so a context made from ctx carries it, context.WithoutCancel's among them.
func WithLockHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, lockHeldKey{}, true)
}

// LockHeld reports whether ctx is marked by WithLockHeld. A caller outside the bus that sends again
// in place after a loss reads it to answer the loss itself instead under a lock, as the bus's own
// calls do.
func LockHeld(ctx context.Context) bool {
	held, _ := ctx.Value(lockHeldKey{}).(bool)
	return held
}

func (c *Client) lostIfClosed(err error, conn *nats.Conn, unsent bool) error {
	if c != nil && c.withoutReconnect && closeAnswer(err) {
		return c.lostOrClosed(err, unsent)
	}
	if c == nil || conn == nil || !closeAnswer(err) || c.stopped() {
		return err
	}
	return &connectionLost{client: c, unsent: unsent, cause: err}
}

func upWithinLockWait(conn *nats.Conn) bool {
	life := followed(conn)
	var mark uint64
	if life != nil {
		mark = life.statusMark()
	}
	ctx, cancel := context.WithTimeout(context.Background(), ConnLockWait)
	defer cancel()
	status, answered := readWithin(ctx, conn.Status)
	if !answered {
		return life != nil && life.reportsUp()
	}
	if life != nil {
		life.observed(mark, status)
	}
	return status == nats.CONNECTED || status == nats.DRAINING_SUBS || status == nats.DRAINING_PUBS
}

// ConnectionUp reports whether conn can take a send now, as a request made under a lock of its
// caller's reads it (upWithinLockWait): its status read within ConnLockWait, and, where nats.go's
// lock keeps that read waiting longer, the status nats.go last reported of conn, on a conn a client
// follows. It waits at most about ConnLockWait. A nil conn is not up.
func ConnectionUp(conn *nats.Conn) bool {
	return conn != nil && upWithinLockWait(conn)
}

func closeAnswer(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrDrainTimeout) || errors.Is(err, nats.ErrNoServers) ||
		errors.Is(err, nats.ErrDisconnected)
}

func (w connWatch) closedUnder(err error) bool {
	if w.conn == nil || !closeAnswer(err) {
		return false
	}
	if !lifeCurrent(w.life) {
		return true
	}
	conn, reconnects := w.conn, w.reconnects
	up := make(chan bool, 1)
	go func() { up <- conn.IsConnected() && conn.Stats().Reconnects == reconnects }()
	budget := time.NewTimer(ConnLockWait)
	defer budget.Stop()
	select {
	case connected := <-up:
		return !connected
	case <-w.life:
		return true
	case <-budget.C:
		return true
	}
}

func (w connWatch) lossOf(ctx, bounded context.Context, err error) (error, bool) {
	var lost *connectionLost
	if err == nil || ctx.Err() != nil || errors.As(err, &lost) {
		return err, false
	}
	if lostWithConnection(bounded) {
		return w.client.lostOrClosed(nil, false), true
	}
	if w.closedUnder(err) {
		return w.client.lostOrClosed(err, false), true
	}
	return err, false
}

func (c *Client) lostOrClosed(cause error, unsent bool) error {
	if c != nil && c.withoutReconnect {
		if unsent {
			return ErrConnectionEnded
		}
		return fmt.Errorf("%w: %w", ErrConnectionEnded, nats.ErrConnectionClosed)
	}
	if c == nil || !c.stopped() {
		return &connectionLost{client: c, unsent: unsent, cause: cause}
	}
	if errors.Is(cause, nats.ErrConnectionClosed) {
		return cause
	}
	return fmt.Errorf("%w: %w", errStopped, nats.ErrConnectionClosed)
}

func closedIfStopped(err error) error {
	if errors.Is(err, errStopped) && !errors.Is(err, nats.ErrConnectionClosed) {
		return fmt.Errorf("%w: %w", err, nats.ErrConnectionClosed)
	}
	return err
}

func sentNothingWhileDown(ctx context.Context, err error) bool {
	return ctx.Err() == nil && (errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting))
}

func (c *Client) unsentAtLoss(ctx context.Context, conn *nats.Conn, subject string) error {
	if c.withoutReconnect {
		return fmt.Errorf("bus: request to %q: %w", subject, ErrConnectionEnded)
	}
	if closed, read := readWithin(ctx, conn.IsClosed); read && closed {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, true))
	}
	return Reconnecting(nats.ErrConnectionReconnecting)
}

func (c *Client) refusedAtSend(subject string, err error) error {
	if closeAnswer(err) {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(err, true))
	}
	return err
}
