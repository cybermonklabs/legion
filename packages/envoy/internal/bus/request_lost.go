package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

var ErrRequestLostWithConnection = errors.New("bus: the request was lost with its NATS connection")

type connWatch struct {
	client     *Client
	conn       *nats.Conn
	life       <-chan struct{}
	reconnects uint64
	changed    <-chan struct{}
}

func (c *Client) watchConnection() connWatch {
	return c.watchConnectionOn(c.ConnectionChanged(), c.Connection())
}

func (c *Client) watchConnectionOn(changed <-chan struct{}, conn *nats.Conn) connWatch {
	if conn == nil {
		return connWatch{client: c, changed: changed}
	}
	watch := watchUnowned(conn)
	watch.client, watch.changed = c, changed
	return watch
}

func (c *Client) watchConnectionWithin(ctx context.Context) (connWatch, error) {
	if !c.lockHeld(ctx) {
		watch, read := readWithin(ctx, c.severableConn(), c.watchConnection)
		if !read {
			return connWatch{}, reconnectWaitEnded(ctx)
		}
		return watch, nil
	}
	changed, conn := c.ConnectionChanged(), c.Connection()
	watch, read := readHeldWithin(ctx, true, conn, func() connWatch { return c.watchConnectionOn(changed, conn) })
	if !read {
		return connWatch{}, c.unreadBeforeSend(ctx, conn)
	}
	return watch, nil
}

func reportsConnected(conn *nats.Conn) bool {
	life := followed(conn)
	return life != nil && life.reportsUp()
}

func (c *Client) unreadBeforeSend(ctx context.Context, conn *nats.Conn) error {
	if err := ctx.Err(); err != nil {
		if c.lockHeld(ctx) && reportsConnected(conn) {
			return windowEndedBeforePublish{err}
		}
		return reconnectWaitEnded(ctx)
	}
	return c.lostOrClosed(nil, true)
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
		if w.lostAtEvent(context.Background(), nil) {
			return true
		}
	}
}

func (w *connWatch) lostRequest() bool {
	return !lifeCurrent(w.life) || w.client.Connection() != w.conn || !w.conn.IsConnected() ||
		w.conn.Stats().Reconnects != w.reconnects
}

func (w *connWatch) lostAtEvent(ctx context.Context, done <-chan struct{}) bool {
	watch := *w
	read := make(chan bool, 1)
	reading := retainRequest(ctx, watch.conn)
	if reading.refused {
		return true
	}
	go func() {
		defer reading.returned()
		read <- watch.lostRequest()
	}()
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
	watching := retainRequest(ctx, w.conn)
	if watching.refused {
		return bounded, func() { cancel(nil) }
	}
	go func() {
		defer watching.returned()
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
			if w.lostAtEvent(watching.context(bounded), bounded.Done()) {
				w.client.lifeEndGateForTest()
				cancel(ErrRequestLostWithConnection)
				return
			}
		}
	}()
	return bounded, func() { cancel(nil) }
}

func (w connWatch) takesTurn(ctx context.Context, turn chan<- struct{}) bool {
	waits, stop := w.bound(ctx)
	defer stop()
	select {
	case turn <- struct{}{}:
		return true
	case <-waits.Done():
		return false
	}
}

// EndsWithConnection returns ctx, ended also once the connection that conn now has is lost or
// closed, with ErrRequestLostWithConnection as its cause. It is for a request on a connection that
// no Client owns: nats.go leaves such a request waiting for an answer that can no longer come.
func EndsWithConnection(ctx context.Context, conn *nats.Conn) (context.Context, context.CancelFunc) {
	return connWatch{conn: conn, life: lifeOf(conn).settled()}.bound(ctx)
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

func RequestUnsent(err error) bool {
	var lost *connectionLost
	return errors.As(err, &lost) && lost.unsent
}

func (c *Client) connForRequest(ctx context.Context) error {
	if c.lockHeld(ctx) && !c.stopped() {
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

func (c *Client) lockHeld(ctx context.Context) bool {
	return (c != nil && c.lossAtOnce) || LockHeld(ctx)
}

func readHeldWithin[T any](ctx context.Context, held bool, conn *nats.Conn, read func() T) (value T, answered bool) {
	if !held {
		return readWithin(ctx, conn, read)
	}
	answer := make(chan T, 1)
	reading := retainRequest(ctx, conn)
	if reading.refused {
		return value, false
	}
	go func() {
		defer reading.returned()
		answer <- read()
	}()
	budget := time.NewTimer(ConnLockWait)
	defer budget.Stop()
	for {
		select {
		case value = <-answer:
			return value, true
		case <-ctx.Done():
			return value, false
		case <-budget.C:
			select {
			case value = <-answer:
				return value, true
			default:
			}
			if !reportsConnected(conn) {
				return value, false
			}
			budget.Reset(ConnLockWait)
		}
	}
}

type lockHeldKey struct{}

func WithLockHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, lockHeldKey{}, true)
}

func LockHeld(ctx context.Context) bool {
	held, _ := ctx.Value(lockHeldKey{}).(bool)
	return held
}

func (c *Client) lostIfClosed(err error, conn *nats.Conn, unsent bool) error {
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
	status, answered := readStatusWithin(ctx, conn)
	if !answered {
		return life != nil && life.reportsUp()
	}
	if life != nil {
		life.observed(mark, status)
	}
	return status == nats.CONNECTED || status == nats.DRAINING_SUBS || status == nats.DRAINING_PUBS
}

func ConnectionUp(conn *nats.Conn) bool {
	return conn != nil && upWithinLockWait(conn)
}

func closeAnswer(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrDrainTimeout) || errors.Is(err, nats.ErrNoServers) ||
		errors.Is(err, nats.ErrDisconnected)
}

func (w connWatch) closedUnder(ctx context.Context, err error) bool {
	if w.conn == nil || !closeAnswer(err) {
		return false
	}
	if !lifeCurrent(w.life) {
		return true
	}
	conn, reconnects := w.conn, w.reconnects
	up := make(chan bool, 1)
	reading := retainRequest(ctx, conn)
	if reading.refused {
		return true
	}
	go func() {
		defer reading.returned()
		up <- conn.IsConnected() && conn.Stats().Reconnects == reconnects
	}()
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
	if w.closedUnder(ctx, err) {
		return w.client.lostOrClosed(err, false), true
	}
	return err, false
}

func (c *Client) lostOrClosed(cause error, unsent bool) error {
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
	if closed, read := readHeldWithin(ctx, c.lockHeld(ctx), conn, conn.IsClosed); read && closed {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, true))
	}
	return Reconnecting(nats.ErrConnectionReconnecting)
}

func (c *Client) endedBeforeSend(ctx context.Context, conn *nats.Conn, subject string) error {
	if ctx.Err() != nil {
		return c.unreadBeforeSend(ctx, conn)
	}
	return c.unsentAtLoss(ctx, conn, subject)
}

func (c *Client) refusedAtSend(subject string, err error) error {
	if closeAnswer(err) {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(err, true))
	}
	return err
}
