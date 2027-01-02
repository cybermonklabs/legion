package bus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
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
	return c.confirmFlushed(ctx, c.ownFlushClock(), conn, msg.Subject, before, deadline)
}

func (c *Client) publishConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) error {
	_, err := c.publishConfirmedNoting(ctx, requestCtx, watch, msg)
	return err
}

func (c *Client) publishConfirmedNoting(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) (wentOut bool, err error) {
	c.beforeConfirmedPublishForTest(requestCtx)
	publish := func(msg *nats.Msg) error {
		return publishUnder(requestCtx, watch.conn, msg)
	}
	if watch.beforePublish != nil || watch.onPublish != nil {
		publish = func(msg *nats.Msg) error {
			return publishWatchedMessage(requestCtx, watch, msg)
		}
	}
	sent, watched := ctx.Value(requestSentKey{}).(*atomic.Bool)
	err = c.publishConfirmedWith(requestCtx, c.lockHeld(requestCtx), watch.conn, msg, func(msg *nats.Msg) error {
		err := publish(msg)
		wentOut = err == nil || mayHaveGoneOut(err)
		if watched && wentOut {
			sent.Store(true)
		}
		return err
	})
	if errors.Is(err, errHeldStateUnread) {
		return wentOut, fmt.Errorf("bus: request to %q: %w", msg.Subject, c.lostOrClosed(nil, true))
	}
	var flush flushFailed
	flushed := errors.As(err, &flush)
	lost := flushed && lostWithConnection(requestCtx)
	if lost {
		err = flushFailed{subject: msg.Subject, err: nats.ErrConnectionClosed}
	}
	unsent := errors.Is(err, ErrWindowEndedBeforePublish) && lostWithConnection(requestCtx)
	if err == nil || errors.Is(err, ErrPublishUnconfirmed) {
		return wentOut, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		if unsent || (flushed && errors.Is(err, nats.ErrConnectionClosed)) {
			return wentOut, fmt.Errorf("%w: %w", ctxErr, err)
		}
		return wentOut, err
	}
	if unsent {
		return wentOut, c.unsentAtLoss(ctx, watch.conn, msg.Subject)
	}
	if !lost && !watch.closedUnder(err) {
		return wentOut, err
	}
	return wentOut, fmt.Errorf("bus: request to %q: %w", msg.Subject, c.lostOrClosed(err, !flushed))
}

func publishWatchedMessage(ctx context.Context, watch connWatch, msg *nats.Msg) error {
	if watch.beforePublish != nil {
		if err := watch.beforePublish(); err != nil {
			return unsentBy(err)
		}
	}
	deadline, _ := ctx.Deadline()
	if err := windowSpent(ctx, deadline); err != nil {
		return unsentBy(windowEndedBeforePublish{err})
	}
	err := watch.conn.PublishMsg(msg)
	if watch.onPublish != nil {
		watch.onPublish(err)
	}
	return err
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

func (c *Client) confirmFlushed(ctx context.Context, timeouts clock.Timeouts, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return maybeSent{errWindowElapsed(subject)}
	}
	if err := flushWithin(ctx, timeouts, conn, remaining); err != nil {
		return flushFailed{subject: subject, err: err}
	}
	err := confirmPublished(ctx, conn, subject, before)
	if denied, ok := errors.AsType[*publishDenied](err); ok {
		c.noteDenialReadBeforeItsReport(denied)
	}
	return err
}

type flushFailed struct {
	subject string
	err     error
}

func (e flushFailed) Error() string {
	return fmt.Sprintf("bus: flush publish to %q: %v", e.subject, e.err)
}

func (e flushFailed) Unwrap() error { return e.err }

func flushWithin(ctx context.Context, timeouts clock.Timeouts, conn *nats.Conn, timeout time.Duration) error {
	flushing, cancel := clock.WithShownTimeout(timeouts, ctx, timeout)
	defer cancel()
	err := flushUnder(flushing, conn)
	if errors.Is(err, context.DeadlineExceeded) && (ctx.Err() == nil || errors.Is(context.Cause(ctx), nats.ErrTimeout)) {
		return nats.ErrTimeout
	}
	return err
}

func flushUnder(ctx context.Context, conn *nats.Conn) error {
	// nats.go's flush waits for its connection lock once more after ctx has ended, and a reconnect
	// holds that lock through its dial and its handshake.
	err, answered := readWithin(ctx, func() error { return conn.FlushWithContext(ctx) })
	if !answered {
		return ctx.Err()
	}
	return err
}

func publishUnder(ctx context.Context, conn *nats.Conn, msg *nats.Msg) error {
	err, answered := readWithin(ctx, func() error { return conn.PublishMsg(msg) })
	if !answered {
		// The publish that is left behind can still go out once nats.go's connection lock is free.
		return flushFailed{subject: msg.Subject, err: ctx.Err()}
	}
	return err
}

type windowElapsed struct{ subject string }

func (e windowElapsed) Error() string {
	return fmt.Sprintf("bus: window elapsed before the publish to %q was flushed", e.subject)
}

func errWindowElapsed(subject string) error { return windowElapsed{subject} }

type connState struct {
	at         time.Time
	lastError  error
	connected  bool
	reconnects uint64
}

func observe(conn *nats.Conn) connState {
	at := time.Now()
	lastError := conn.LastError()
	connected := conn.IsConnected()
	return connState{at: at, lastError: lastError, connected: connected, reconnects: conn.Stats().Reconnects}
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
	return undecidedPublish{subject: subject, before: before, after: after,
		error: fmt.Errorf("bus: %w: NATS reported an error during the publish to %q: %w",
			ErrPublishUnconfirmed, subject, natsconn.ConnectionError(after.lastError))}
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
