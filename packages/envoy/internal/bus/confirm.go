package bus

import (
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

type notSent struct{ error }

func (e notSent) Unwrap() error { return e.error }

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
	deadline, _ := ctx.Deadline()
	if err := windowSpent(ctx, deadline); err != nil {
		return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	before, answered := readHeldWithin(ctx, held, conn, func() connState { return observe(conn) })
	if !answered {
		if held {
			if ctx.Err() == nil {
				return errHeldStateUnread
			}
			if reportsConnected(conn) {
				return windowEndedBeforePublish{ctx.Err()}
			}
		}
		return windowEndedBeforePublish{reconnectWaitEnded(ctx)}
	}
	if err := windowSpent(ctx, deadline); err != nil {
		return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	if err := publish(msg); err != nil {
		if c == nil {
			return (&Client{}).refused(err, msg)
		}
		return c.refused(err, msg)
	}
	return c.confirmFlushed(ctx, conn, msg.Subject, before, deadline)
}

func (c *Client) publishConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) error {
	if c != nil {
		if begins := c.beforeConfirmedPublish.Load(); begins != nil {
			(*begins)(requestCtx)
		}
	}
	published := false
	err := c.publishConfirmedWith(requestCtx, c.lockHeld(requestCtx), watch.conn, msg, func(msg *nats.Msg) error {
		err := watch.conn.PublishMsg(msg)
		published = published || err == nil
		return err
	})
	if err = c.namedPublish(ctx, requestCtx, watch, msg.Subject, err); err != nil && !published {
		return notSent{err}
	}
	return err
}

func (c *Client) namedPublish(ctx, requestCtx context.Context, watch connWatch, subject string, err error) error {
	if errors.Is(err, errHeldStateUnread) {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, true))
	}
	var flush flushFailed
	flushed := errors.As(err, &flush)
	lost := flushed && lostWithConnection(requestCtx)
	if lost {
		err = flushFailed{subject: subject, err: nats.ErrConnectionClosed}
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
		return c.unsentAtLoss(ctx, watch.conn, subject)
	}
	if !lost && !watch.closedUnder(err) {
		return err
	}
	return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(err, !flushed))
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

func (c *Client) confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return errWindowElapsed(subject)
	}
	if err := c.flushWithin(ctx, conn, remaining); err != nil {
		return flushFailed{subject: subject, err: err}
	}
	return confirmPublished(ctx, conn, subject, before)
}

func confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	return (&Client{}).confirmFlushed(ctx, conn, subject, before, deadline)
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
	if sameError(after.lastError, before.lastError) {
		return nil
	}
	if denied := publishDenial(after.lastError, subject); denied != nil {
		return denied
	}
	return fmt.Errorf("bus: %w: NATS reported an error during the publish to %q: %w",
		ErrPublishUnconfirmed, subject, natsconn.ConnectionError(after.lastError))
}

func publishDenial(err error, subject string) error {
	if errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(err.Error(), fmt.Sprintf("Publish to %q", subject)) {
		return deniedPublishError(subject, err)
	}
	return nil
}

func sameError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return reflect.ValueOf(a).Comparable() && a == b
}
