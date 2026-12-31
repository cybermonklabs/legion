package bus

import (
	"os"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
)

var ErrPublishDenied = errors.New("NATS denied the publish")

var ErrPublishUnconfirmed = errors.New("publish not known to have been accepted")

var ErrWindowEndedBeforePublish = errors.New("the window ended before the publish was made")

type windowEndedBeforePublish struct{ err error }

func (e windowEndedBeforePublish) Error() string { return e.err.Error() }

func (e windowEndedBeforePublish) Unwrap() []error {
	return []error{e.err, ErrWindowEndedBeforePublish}
}

func (c *Client) publishConfirmed(ctx context.Context, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	return c.publishConfirmedWith(ctx, false, conn, msg, publish)
}

var errHeldStateUnread = errors.New("bus: the read of the connection's state before the publish did not answer within ConnLockWait")

func (c *Client) publishConfirmedWith(ctx context.Context, held bool, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	_, err := c.publishTracked(ctx, held, conn, msg, publish)
	return err
}

func (c *Client) publishTracked(ctx context.Context, held bool, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) (*pendingSend, error) {
	deadline, _ := ctx.Deadline()
	if err := windowSpent(ctx, deadline); err != nil {
		return nil, windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	owner := c
	if owner == nil {
		owner = clientOwning(conn)
	}
	unowned := openUnowned(owner, conn, msg.Subject)
	defer unowned.close()
	opened := make(chan *pendingSend, 1)
	before, answered := readHeldWithin(ctx, held, conn, func() connState {
		opened <- owner.openSend(conn, true, []string{msg.Subject}, nil)
		return observe(conn)
	})
	if !answered {
		go func() { (<-opened).end(true) }()
		if held {
			if ctx.Err() == nil {
				return nil, errHeldStateUnread
			}
			if reportsConnected(conn) {
				return nil, windowEndedBeforePublish{ctx.Err()}
			}
		}
		return nil, windowEndedBeforePublish{reconnectWaitEnded(ctx)}
	}
	sent := <-opened
	if err := windowSpent(ctx, deadline); err != nil {
		sent.end(true)
		return nil, windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	if err := publish(msg); err != nil {
		sent.end(!writeFailed(err))
		if c == nil {
			return nil, (&Client{}).refused(err, msg)
		}
		return nil, c.refused(err, msg)
	}
	err := unowned.judged(c.confirmFlushed(ctx, conn, msg.Subject, before, deadline, sent))
	sent.end(err == nil)
	return sent, err
}

func (c *Client) publishConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) error {
	_, err := c.publishConfirmedOnSent(ctx, requestCtx, watch, msg)
	return err
}

func (c *Client) publishConfirmedOnSent(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) (*pendingSend, error) {
	c.beforeConfirmedPublishForTest(requestCtx)
	sent, err := c.publishTracked(requestCtx, c.lockHeld(requestCtx), watch.conn, msg, watch.conn.PublishMsg)
	return sent, c.requestPublishError(ctx, requestCtx, watch, msg, err)
}

func (c *Client) requestPublishError(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg, err error) error {
	if errors.Is(err, errHeldStateUnread) {
		return fmt.Errorf("bus: request to %q: %w", msg.Subject, c.lostOrClosed(nil, true))
	}
	var flush flushFailed
	flushed := errors.As(err, &flush)
	lost := flushed && lostWithConnection(requestCtx)
	if lost {
		err = flushFailed{subject: msg.Subject, err: nats.ErrConnectionClosed}
	}
	unsent := errors.Is(err, ErrWindowEndedBeforePublish) && lostWithConnection(requestCtx)
	if err == nil || errors.Is(err, ErrPublishUnconfirmed) {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		if unsent || (flushed && errors.Is(err, nats.ErrConnectionClosed)) {
			return fmt.Errorf("%w: %w", ctxErr, err)
		}
		return err
	}
	if unsent {
		return c.unsentAtLoss(ctx, watch.conn, msg.Subject)
	}
	if !lost && !watch.closedUnder(err) {
		return err
	}
	return fmt.Errorf("bus: request to %q: %w", msg.Subject, c.lostOrClosed(err, !flushed))
}

func windowSpent(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *Client) confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time, sent *pendingSend) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return errWindowElapsed(subject)
	}
	if err := c.flushWithin(ctx, conn, remaining); err != nil {
		return flushFailed{subject: subject, err: err}
	}
	if sent == nil {
		return confirmPublished(ctx, conn, subject, before)
	}
	fmt.Fprintln(os.Stderr, "BUS-CONFIRM")
	after, answered := observeWithin(ctx, conn)
	after.connected = after.connected && answered
	if !after.connected || after.reconnects != before.reconnects {
		return confirmedAcross(subject, before, after)
	}
	if SameError(after.lastError, before.lastError) {
		sent.end(true)
		return nil
	}
	drained := sent.drainedWithin(ctx, deadline)
	if outcome := sent.result(); outcome != nil {
		return outcome
	}
	if drained {
		sent.end(true)
		return reportedDuring(subject, after.lastError)
	}
	if publishDenial(after.lastError, subject) == nil {
		return reportedDuring(subject, after.lastError)
	}
	return fmt.Errorf("bus: %w: NATS refused a publish to %q, and the client had not handled that refusal within the window, so it cannot tell whether this publish drew it",
		ErrPublishUnconfirmed, subject)
}

func confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	return (&Client{}).confirmFlushed(ctx, conn, subject, before, deadline, nil)
}

type flushFailed struct {
	subject string
	err     error
}

func (e flushFailed) Error() string {
	return fmt.Sprintf("bus: flush publish to %q: %v", e.subject, e.err)
}

func (e flushFailed) Unwrap() error { return e.err }

func (c *Client) flushWithin(ctx context.Context, conn *nats.Conn, timeout time.Duration) error {
	var flushClock clock.Clock
	if c != nil {
		flushClock = c.windowClock
	}
	if flushClock == nil {
		if ctx.Done() == nil {
			return conn.FlushTimeout(timeout)
		}
		flushClock = c.ownClock()
	}
	flushing, cancel := clock.WithShownTimeout(flushClock, ctx, timeout)
	defer cancel()
	err := conn.FlushWithContext(flushing)
	if errors.Is(err, context.DeadlineExceeded) && (ctx.Err() == nil || errors.Is(context.Cause(ctx), nats.ErrTimeout)) {
		return nats.ErrTimeout
	}
	return err
}

func errWindowElapsed(subject string) error {
	return fmt.Errorf("bus: window elapsed before the publish to %q was flushed", subject)
}

type connState struct {
	lastError  error
	connected  bool
	reconnects uint64
}

func observe(conn *nats.Conn) connState {
	lastError := conn.LastError()
	connected := conn.IsConnected()
	return connState{lastError: lastError, connected: connected, reconnects: conn.Stats().Reconnects}
}

func observeWithin(ctx context.Context, conn *nats.Conn) (connState, bool) {
	return readWithin(ctx, func() connState { return observe(conn) })
}

func confirmPublished(ctx context.Context, conn *nats.Conn, subject string, before connState) error {
	after, answered := observeWithin(ctx, conn)
	after.connected = after.connected && answered
	return confirmedAcross(subject, before, after)
}

func confirmedAcross(subject string, before, after connState) error {
	if !after.connected || after.reconnects != before.reconnects {
		return fmt.Errorf("bus: %w: NATS disconnected during the publish to %q", ErrPublishUnconfirmed, subject)
	}
	if SameError(after.lastError, before.lastError) {
		return nil
	}
	if denied := publishDenial(after.lastError, subject); denied != nil {
		return denied
	}
	return reportedDuring(subject, after.lastError)
}

func reportedDuring(subject string, lastError error) error {
	return fmt.Errorf("bus: %w: NATS reported an error during the publish to %q: %w",
		ErrPublishUnconfirmed, subject, natsconn.ConnectionError(lastError))
}

func publishDenial(err error, subject string) error {
	if errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(err.Error(), fmt.Sprintf("Publish to %q", subject)) {
		return deniedPublishError(subject, err)
	}
	return nil
}

// SameError reports whether a and b are the same error value. nats.go records each permissions
// violation as a new error, so a denial never equals the error it replaced. A value that cannot be
// compared, such as a struct with a slice in it, counts as different rather than panicking. A
// caller that reads a connection's last error before and after a request asks it whether the
// request drew a new one (cmd/listener's bucketRefusal among them).
func SameError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return reflect.ValueOf(a).Comparable() && a == b
}
