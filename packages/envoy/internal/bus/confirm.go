package bus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/natsconn"
)

// ErrPublishDenied is returned, wrapping nats.ErrPermissionViolation and the server's own text,
// for a publish the server refused under its connection's publish permissions: a core publish
// confirmPublished names, and a publish whose subject's violation the connection recorded
// (deniedPublish), which a JetStream publish and a window's Request both read.
var ErrPublishDenied = errors.New("NATS denied the publish")

// ErrPublishUnconfirmed is wrapped, with the reason, by a publish that is not known to have been
// accepted: a core publish confirmPublished cannot confirm - not known to be denied, and not known
// to be accepted either - and the timeout of a window's Request whose flush failed or could not
// confirm the publish (window.request). That second case is what it is exported for: a caller that
// counts a request which ran out of time reads it to tell a forward NATS took, which the stream
// did not acknowledge, from one that is not known to have reached the server at all.
var ErrPublishUnconfirmed = errors.New("publish not known to have been accepted")

// ErrWindowEndedBeforePublish is also the error of a publish whose window had already ended when
// publishConfirmed came to make it, its deadline spent or its context cancelled, so that nothing
// was sent. Its text is no part of that error's, which stays the spent window's (errWindowElapsed)
// for whatever matches it. A caller reads it with errors.Is to tell a publish that never left this
// process from one whose window ended after it was made (a flush or an acknowledgement that did not
// come in time), which may have reached its subscribers; the listener marks a role forward that
// failed so (finishRoleForward).
var ErrWindowEndedBeforePublish = errors.New("the window ended before the publish was made")

type windowEndedBeforePublish struct{ err error }

func (e windowEndedBeforePublish) Error() string { return e.err.Error() }

func (e windowEndedBeforePublish) Unwrap() []error {
	return []error{e.err, ErrWindowEndedBeforePublish}
}

func (c *Client) publishConfirmed(ctx context.Context, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	deadline, _ := ctx.Deadline()
	if err := windowSpent(ctx, deadline, c.windowNow()); err != nil {
		return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	before, answered := observeWithin(ctx, conn)
	if !answered {
		return windowEndedBeforePublish{reconnectWaitEnded(ctx)}
	}
	if err := windowSpent(ctx, deadline, c.windowNow()); err != nil {
		return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	if err := publish(msg); err != nil {
		if c == nil {
			return (&Client{}).refused(err, msg)
		}
		return c.refused(err, msg)
	}
	return c.confirmFlushedAt(ctx, conn, msg.Subject, before, deadline, c.windowNow())
}

func (c *Client) publishConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) error {
	if c != nil {
		if begins := c.beforeConfirmedPublish.Load(); begins != nil {
			(*begins)(requestCtx)
		}
	}
	err := c.publishConfirmed(requestCtx, watch.conn, msg, watch.conn.PublishMsg)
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

func windowSpent(ctx context.Context, deadline, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !now.Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// A nil client represents a connection without an owning client's window clock.
func (c *Client) windowNow() time.Time {
	if c == nil || c.windowClock == nil {
		return time.Now()
	}
	return c.windowClock.Now()
}

func (c *Client) confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	return c.confirmFlushedAt(ctx, conn, subject, before, deadline, time.Now())
}

// confirmFlushedAt is confirmFlushed with the remaining time read at now, a moment on the clock
// deadline is on: publishConfirmed reads both off the window clock.
func (c *Client) confirmFlushedAt(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline, now time.Time) error {
	remaining := deadline.Sub(now)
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
