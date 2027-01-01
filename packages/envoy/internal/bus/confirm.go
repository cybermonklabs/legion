package bus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
	armOpenPublish(ctx)
	if err := publish(msg); err != nil {
		if _, behind := errors.AsType[flushFailed](err); !behind {
			// nats.go took nothing, so no refusal after this is the publish's. A publish left behind
			// on nats.go's lock (publishUnder) can still go out.
			openPublishIn(ctx).settle()
		}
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
	sent, watched := ctx.Value(requestSentKey{}).(*atomic.Bool)
	err = c.publishConfirmedWith(requestCtx, c.lockHeld(requestCtx), watch.conn, msg, func(msg *nats.Msg) error {
		err := publishUnder(requestCtx, watch.conn, msg)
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
	return confirmPublished(ctx, conn, subject, before)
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

// confirmPublished reads conn's state after the flush of a publish to subject, tells the send open in
// ctx what it showed (flushRead), and judges the publish by it (confirmedAcross).
func confirmPublished(ctx context.Context, conn *nats.Conn, subject string, before connState) error {
	after, answered := observeWithin(ctx, conn)
	after.connected = after.connected && answered
	flushRead(ctx, conn, subject, before, after, nil)
	err := confirmedAcross(subject, before, after)
	if err == nil && reusedError(before.lastError) {
		// nats.go sets this error as the same value each time, so it can stand over a refusal that came
		// between the two reads: the flush proves nothing, and a refusal of the subject that the send
		// heard makes it uncertain.
		if p := openPublishIn(ctx); p != nil && p.conn == conn {
			if heard := p.uncertain(); heard != nil {
				return heard
			}
		}
	}
	return err
}

// confirmedAcross judges a publish to subject by conn's state before it and after the answer to a
// flush behind it. No new error between the two means that the server took the publish. A new refusal
// of subject is uncertain (ErrPublishUncertain): the connection carries other sends, and the refusal
// can be an earlier one's of the same subject. Any other new error is unconfirmed, since it can hide a
// refusal.
func confirmedAcross(subject string, before, after connState) error {
	if !after.connected || after.reconnects != before.reconnects {
		return fmt.Errorf("bus: %w: NATS disconnected during the publish to %q", ErrPublishUnconfirmed, subject)
	}
	if SameError(after.lastError, before.lastError) {
		return nil
	}
	if refused, ok := publishRefusalOf(after.lastError); ok && refused == subject {
		return &publishUncertain{subject: subject, violation: after.lastError}
	}
	return fmt.Errorf("bus: %w: NATS reported an error during the publish to %q: %w",
		ErrPublishUnconfirmed, subject, natsconn.ConnectionError(after.lastError))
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
