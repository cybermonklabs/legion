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

// ErrNotSent is wrapped by a publish error that left nothing on the wire: the window was spent
// before the publish was made, nats.go refused the publish before it wrote it, or, for a forward
// (StartRequestStoredTo), the connection did not come back or the reply inbox could not be
// subscribed before the publish. A request or a forward whose connection was lost between its wait
// for it and its publish, or whose publish nats.go refused at the connection's close, answers that
// loss (ErrRequestLostWithConnection, or nats.go's refusal while it reconnects) marked ErrNotSent as
// well (unsentAtLoss, publishConfirmedOn). A caller that sends a message again until it is stored
// reads it to tell a publish that cannot have reached the server, which no later attempt need
// repeat to the same recipient, from one that may have (cmd/listener's forwardMayBeStored). The
// error's text is the error it wraps, unchanged (notSent, windowEndedBeforePublish).
var ErrNotSent = errors.New("bus: the publish was not sent")

// notSent marks err as one that left nothing on the wire (ErrNotSent), keeping its text and every
// error it wraps.
func notSent(err error) error {
	return notSentError{err: err}
}

type notSentError struct{ err error }

func (e notSentError) Error() string { return e.err.Error() }

func (e notSentError) Unwrap() []error { return []error{e.err, ErrNotSent} }

// ErrWindowEndedBeforePublish is also the error of a publish whose window had already ended when
// publishConfirmed, or a stored forward's startup, came to make it, its deadline spent or its
// context cancelled, so that nothing was sent. Its text is no part of that error's, which stays
// the spent window's (errWindowElapsed) for whatever matches it. A caller reads it with errors.Is
// to tell a publish that never left this process from one whose window ended after it was made (a
// flush or an acknowledgement that did not come in time), which may have reached its subscribers;
// the listener marks the line of a role message it holds for that error so (roleForwarder.hold).
var ErrWindowEndedBeforePublish = errors.New("the window ended before the publish was made")

// windowEndedBeforePublish is the error of a publish whose window ended before it was made, from
// publishConfirmed and from a stored forward's startup (forwardStartup): err's text alone, and err,
// ErrWindowEndedBeforePublish and ErrNotSent to errors.Is, since nothing was sent.
type windowEndedBeforePublish struct{ err error }

func (e windowEndedBeforePublish) Error() string { return e.err.Error() }

func (e windowEndedBeforePublish) Unwrap() []error {
	return []error{e.err, ErrWindowEndedBeforePublish, ErrNotSent}
}

// windowElapsedBeforePublish is windowEndedBeforePublish for a publish to subject that the end of
// its window, err, kept from being made, under the spent window's text (errWindowElapsed), which
// every site that reports a spent window answers.
func windowElapsedBeforePublish(subject string, err error) error {
	return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(subject), err)}
}

// publishConfirmed publishes msg on conn with publish, flushes it with what is left of ctx's
// deadline as the flush's timeout, and confirms the server accepted it (confirmPublished). A nil
// error means the server accepted the publish; otherwise the error is a window already spent or a
// ctx already cancelled (errWindowElapsed, and before the publish ErrWindowEndedBeforePublish as
// well), a read of conn's state before the publish that ctx ended (reconnectWaitEnded, with
// ErrWindowEndedBeforePublish too, since nothing was sent), nats.go's refusal before sending
// (refused), a flush that failed (flushFailed) or ran out of the window, ErrPublishDenied, or one
// wrapping ErrPublishUnconfirmed. The first three left nothing on the wire and are marked
// ErrNotSent. publish is conn.PublishMsg, bound to the same conn: every caller reads its
// connection once and passes it and its PublishMsg, so publish publishes on the connection
// observe and confirmPublished judge. It is a parameter so a test can make the server's answer
// arrive before publish returns, which is the case the state read before it exists for.
//
// The publish and the flush each take nats.go's connection lock first. The flush's timeout runs on
// the client's window clock (WithWindowClock) where one is set, and on the clock of the client's own
// timers (WithClock) otherwise, and the flush also ends where ctx ends (flushWithin), so a request
// whose ctx runs on a client's fake clock ends where the fake reaches its bound. The calls
// themselves can still wait for the attempt (readWithin); a stored forward's startup runs the
// complete operation, its state reads among them, under its own ownership bound (forwardStartup).
// A nil c is a connection no client owns (RequestConfirmedOnConn): its flush runs on the wall
// clock, and a refusal of its publish is named as a zero-value client names it.
//
// Generic core sends bound both state reads with observeWithin: NATS holds its lock
// through a reconnect's dial and handshake. A read before the
// publish that has not answered when ctx ends is a send made while nats.go reconnects conn: nothing
// is published, and the error is ErrReconnecting with ctx's error, as a wait for the connection
// that ctx ended gives (ensureConnWithContext). A read after the flush that has not answered is
// answered as confirmPublished answers a reconnect.
//
// A ctx that has ended - cancelled, or its deadline spent - is refused before publish is called,
// never after: a core publish is on its way to the subject the moment publish returns, so
// answering failure behind it tells the caller a message failed that its subscribers receive - and
// a core subject has no duplicate window, so the caller's retry delivers it twice. The deadline is
// also read off the clock, since it can pass before ctx's timer marks ctx done; a ctx with no
// deadline has the zero one, already spent, though every caller bounds its own. ctx is read twice
// (windowSpent): before the read of conn's state, and again once that read has answered, since
// the read is given ConnLockWait whatever ctx does and ctx can end in it. The check after publish
// stays for a window that runs out during publish itself; that publish is not known to have left
// this process, the same ambiguity a flush that runs out of the window has, and is answered the
// same way. A cancel that lands after the second check goes unseen: the publish is made.
func (c *Client) publishConfirmed(ctx context.Context, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	return c.publishConfirmedCut(ctx, conn, msg, publish, false)
}

// publishForwardConfirmed runs inside forwardStartup's bounded worker. Its reads
// use observe directly rather than adding readWithin workers. The outer owner bounds entry to
// every native operation.
func (c *Client) publishForwardConfirmed(ctx context.Context, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	return c.publishConfirmedCut(ctx, conn, msg, publish, true)
}

// publishConfirmedCut uses the forward worker's outer bound where cut is true. Generic core sends
// keep their individually bounded state reads.
func (c *Client) publishConfirmedCut(ctx context.Context, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error, cut bool) error {
	deadline, _ := ctx.Deadline()
	if err := windowSpent(ctx, deadline); err != nil {
		return windowElapsedBeforePublish(msg.Subject, err)
	}
	var before connState
	if cut {
		before = observe(conn)
	} else {
		var answered bool
		before, answered = observeWithin(ctx, conn)
		if !answered {
			return windowEndedBeforePublish{reconnectWaitEnded(ctx)}
		}
	}
	if err := windowSpent(ctx, deadline); err != nil {
		return windowElapsedBeforePublish(msg.Subject, err)
	}
	if err := publish(msg); err != nil {
		if c == nil {
			return notSent((&Client{}).refused(err, msg))
		}
		return notSent(c.refused(err, msg))
	}
	return c.confirmFlushedCut(ctx, conn, msg.Subject, before, deadline, cut)
}

// publishConfirmedOn is publishConfirmed for a request's publish on the connection watch follows,
// the send of requestConfirmedOn and RequestCore, made under
// requestCtx, ctx as the watch of that connection bounds it (connWatch.bound): the reads before the
// publish, the publish, its flush, and a request's wait for its reply after it all end at the
// connection's loss. A flush that the loss failed or ended is answered as that loss. nats.go fails
// every flush pending when it reports the connection reconnecting (processOpErr clears the pending
// flushes) and when it closes it, with nats.ErrConnectionClosed. A flush sent once nats.go has
// begun to reconnect is not pending at that report: nats.go keeps its PING for the connection that
// comes back, so under ctx alone it would wait for the reconnect, holding whatever its caller holds
// (WithLockHeld), until ctx ended; under requestCtx it ends at the loss. A flush requestCtx ended is
// answered as nats.go answers one the drop cleared, nats.ErrConnectionClosed, since a flush pending
// at the drop meets both and either can end it first: the caller gets one answer whichever does.
// Either flush followed a publish nats.go wrote, so the server may hold the request, and the loss
// is sent (connectionLost.unsent false).
//
// On a running client the answer is the request's connectionLost, with publishConfirmed's error as
// its cause, under the request's name: `bus: request to "<subject>": bus: the request was lost with
// its NATS connection: bus: flush publish to "<subject>": nats: connection closed`; the loss does
// not match nats.ErrConnectionClosed, which its callers read as lasting. On a stopped client it is
// nats.ErrConnectionClosed, under the same name and without the loss's words (lostOrClosed).
// nats.go's answer is read as the watch reads a waiting request's (closedUnder), so a flush that
// failed while the connection was still connected and had not reconnected stays
// publishConfirmed's. A loss requestCtx read before the publish (ErrWindowEndedBeforePublish, which
// no error after the publish carries) sends nothing, even where the connection is back by then: the
// request answers as one whose connection was lost before its send (unsentAtLoss), which its
// caller makes again on the connection that came back, rather than as one sent on that connection.
// A publish nats.go refused for the close of the connection, which it refuses before writing
// anything, is the same loss, unsent (refused): the connection closed between the request's wait
// for it and its publish. Both are marked ErrNotSent too. A publish nats.go refused while it
// reconnects the connection, before the
// watch has read the loss, stays publishConfirmed's, `bus: NATS is reconnecting`, which its caller
// answers by waiting for the connection and sending again (sentNothingWhileDown). Once ctx has
// ended, a flush that failed with nats.ErrConnectionClosed, and a publish the loss kept from being
// sent, answer ctx's error, with publishConfirmed's error kept in the chain: a request answers
// ctx's error when ctx ends first, and a flush on nats.go's own FlushTimeout takes no ctx, so
// nothing else carries that end. Every other answer is publishConfirmed's.
func (c *Client) publishConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg) error {
	return c.publishOnWatch(ctx, requestCtx, watch, msg, c.publishConfirmed, watch.conn.PublishMsg)
}

// publishForwardConfirmedOn is publishConfirmedOn for a stored forward's publish
// (startStoredForward), made inside forwardStartup's worker with publish, the worker's claimed
// PublishMsg (forwardStartup.publish), and confirmed as publishForwardConfirmed confirms it.
func (c *Client) publishForwardConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg, publish func(*nats.Msg) error) error {
	return c.publishOnWatch(ctx, requestCtx, watch, msg, c.publishForwardConfirmed, publish)
}

// publishOnWatch is the body of publishConfirmedOn and publishForwardConfirmedOn: confirm makes the
// publish with publish under requestCtx, and its error is answered as publishConfirmedOn says.
func (c *Client) publishOnWatch(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg, confirm func(context.Context, *nats.Conn, *nats.Msg, func(*nats.Msg) error) error, publish func(*nats.Msg) error) error {
	if c != nil {
		if begins := c.beforeConfirmedPublish.Load(); begins != nil {
			(*begins)(requestCtx)
		}
	}
	err := confirm(requestCtx, watch.conn, msg, publish)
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
	loss := fmt.Errorf("bus: request to %q: %w", msg.Subject, c.lostOrClosed(err, !flushed))
	if !flushed {
		// The publish nats.go refused for the close wrote nothing; the loss keeps that mark,
		// which the connectionLost it is made of carries for its text alone.
		return notSent(loss)
	}
	return loss
}

// windowSpent is ctx's error, or context.DeadlineExceeded once deadline has passed by the clock
// while ctx's timer has not yet marked ctx done, and nil while the window is open.
func windowSpent(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// confirmFlushed computes the remaining time from a wall deadline. The deadline may come from a
// context (including one shown by WithShownDeadline) or from the request itself. The flush uses
// the window clock for that remaining duration if the client has one (flushWithin).
func (c *Client) confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	return c.confirmFlushedCut(ctx, conn, subject, before, deadline, false)
}

// confirmFlushedCut is confirmFlushed whose reads after the flush a forward's worker makes
// directly where cut is true (publishForwardConfirmed).
func (c *Client) confirmFlushedCut(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time, cut bool) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return errWindowElapsed(subject)
	}
	if cut {
		c.forwardStepForTest("flush", nil, nil)
	}
	if err := c.flushWithin(ctx, conn, remaining); err != nil {
		return flushFailed{subject: subject, err: err}
	}
	if cut {
		return confirmedAcross(subject, before, observe(conn))
	}
	return confirmPublished(ctx, conn, subject, before)
}

// confirmFlushed confirms a core publish without a configured window clock.
func confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	return (&Client{}).confirmFlushed(ctx, conn, subject, before, deadline)
}

// flushFailed is confirmFlushed's error for a flush nats.go failed: the publish before it was
// written to the connection, so the server may hold it (publishConfirmedOn). It unwraps to
// nats.go's error.
type flushFailed struct {
	subject string
	err     error
}

func (e flushFailed) Error() string {
	return fmt.Sprintf("bus: flush publish to %q: %v", e.subject, e.err)
}

func (e flushFailed) Unwrap() error { return e.err }

// flushWithin flushes conn and waits for the server's answer to its PING at most timeout, on the
// client's window clock (WithWindowClock) where one is set and on the clock of its own timers
// (WithClock) otherwise, and no later than ctx's end: a confirmed publish follows its caller's
// context and its owner's clock, so a request bounded on a client's fake clock ends where the
// fake reaches that bound, and not at a wall-clock timeout the fake does not move. A flush whose
// ctx can never end and whose client sets no window clock - a window's probe and its request's
// flush (window.Probe, window.request) - waits with nats.go's FlushTimeout, whose timeout starts
// once the flush holds nats.go's connection lock. A nil c is a connection no client owns
// (RequestConfirmedOnConn), whose flush runs on the wall clock. The flush's own timeout and a
// duration-based forward's window answer nats.ErrTimeout; a caller's context keeps its own error.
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

// errWindowElapsed is the error of a core publish to subject whose window ran out before it could
// be flushed. Its text is the one this error had before the spent-window check moved ahead of the
// publish, so anything that matches it - a deployed log filter, an operator's search - still does,
// and every site that reports a spent window returns it: publishConfirmed before the publish, and
// confirmFlushed after it.
func errWindowElapsed(subject string) error {
	return fmt.Errorf("bus: window elapsed before the publish to %q was flushed", subject)
}

// connState is what confirmPublished compares across a core publish and its flush.
type connState struct {
	lastError  error
	connected  bool
	reconnects uint64
}

// observe reads the last error, then whether the connection is connected, then its reconnect
// count, in that order, so that a reconnect's clearing of the last error is always seen with one of
// the other two (confirmPublished).
func observe(conn *nats.Conn) connState {
	lastError := conn.LastError()
	connected := conn.IsConnected()
	return connState{lastError: lastError, connected: connected, reconnects: conn.Stats().Reconnects}
}

// observeWithin is observe, made within ctx (readWithin), since each of its reads waits for
// nats.go's connection lock. answered is false when the reads have not answered when ctx ends.
func observeWithin(ctx context.Context, conn *nats.Conn) (connState, bool) {
	return readWithin(ctx, func() connState { return observe(conn) })
}

// confirmPublished reports whether a core publish to subject, made after before was observed and
// followed by a flush that succeeded, may count as accepted by the server.
//
// Core NATS acknowledges nothing: the server answers a publish its connection may not make with
// `-ERR 'Permissions Violation for Publish to "<subject>"'` and drops it, and nats.go reports that
// only to the async error callback. It does record it first, synchronously: the one read loop
// parses the -ERR (processErr) and sets the connection's last error (processTransientError, under
// the connection's lock) before it parses anything after it. The server queues that -ERR on the
// connection's outbound buffer while it processes the PUB, before it processes the flush's PING and
// queues the PONG behind it, so a flush that returns has already seen the -ERR recorded.
//
// nats.go keeps only the last error, one per connection, so a violation cannot be attributed to
// one publish when other goroutines publish on the same connection: another error recorded after
// ours would overwrite it. So any change of the last error across the publish and its flush fails
// the publish, named as ErrPublishDenied when the error is the violation of this very subject, and
// as unconfirmed otherwise; the cost is that a concurrent failure elsewhere on the connection fails
// this publish too, and its caller retries it.
//
// A reconnect clears the last error (doReconnect), so a connection that drops right behind the
// flush's PONG would read as unchanged. The clear happens only after the drop has marked the
// connection reconnecting (processOpErr), and a reconnect counts itself before it marks the
// connection connected again, both under the connection's lock; so reading the error, then the
// status, then the count, a cleared error comes with a status that is not connected or a count
// that moved, and either fails the publish as unconfirmed. Not connected is IsConnected, which
// counts a draining connection as connected, so a publish during Drain still confirms, and a
// closed one as not.
//
// The reads after the flush are made within ctx (observeWithin). Reads that have not answered when
// ctx ends were made while nats.go holds its connection lock through a reconnect's handshake, and
// fail the publish as unconfirmed, as a read that finds the connection not connected does. A
// window's request runs its flush beside the wait for the answer. It passes context.Background()
// unless the client has a window clock, in which case the context carries the request's wall
// deadline. If the request times out before the flush returns, it waits for the flush's result,
// unless a reply already settled the request or the window's connection is lost (window.request).
// In production the request's wall deadline sets the flush's time budget.
// A test's requestExpiry or acknowledgement clock can end the answer wait before that deadline.
//
// One change goes unseen: the last error set to a shared nats.go value (ErrSlowConsumer,
// ErrMaxSubscriptionsExceeded), then this publish's violation, then that same value again, all
// between the two observations. nats.go exposes no error counter to tell that from no change. Both
// connections that publish on core subjects carry subscriptions: Dispatch's carries its JetStream
// reply inboxes and the webhook sweeper's KV watch, and the listener's carries its notification
// stream consumer and the reply inboxes of its role forwards. The role-lane subscription uses a
// dedicated connection with its own bounded receive channel and FIFO (ConnectRoleLane), so its
// channel-full incidents do not overwrite either publisher connection's last error. The other
// subscriptions keep nats.go's defaults (500,000 messages, 64 MiB per
// subscription), at which one that falls far enough behind to report a slow consumer, twice around
// one publish, is rare. So it is accepted.
func confirmPublished(ctx context.Context, conn *nats.Conn, subject string, before connState) error {
	after, answered := observeWithin(ctx, conn)
	after.connected = after.connected && answered
	return confirmedAcross(subject, before, after)
}

// confirmedAcross is confirmPublished's judgment of a core publish to subject from the connection's
// state observed before the publish and after its flush. The connection's last error, when it
// changed and is no denial of this publish, prints by its class (natsconn.ConnectionClass), as every
// NATS line of the bus does, and stays beneath for errors.Is: a server's -ERR that nats.go names no
// refusal for sets the last error to the server's text just before nats.go closes the connection,
// so an observation between the two holds that text, and nats.go's own fixed words and a server's
// named refusal print as they are.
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

// publishDenial names err as ErrPublishDenied when it is the server's refusal of a publish to
// subject under the connection's own publish permissions, and nil when it is anything else. A core
// publish reads it off the last error the connection recorded across the publish and its flush
// (confirmPublished), which is where the core path's ambiguity lives: nats.go keeps one last error
// per connection, so a violation of another subject recorded in between leaves this publish
// unconfirmed rather than denied, and its caller publishes it again. A JetStream publish, which
// the stream acknowledges with nothing when the server refuses it, and a window's Request, whose
// flush meets that same ambiguity, read the violation recorded under their own subject instead
// (deniedPublish), so a window whose sends were denied several subjects at once names each of them.
func publishDenial(err error, subject string) error {
	if errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(err.Error(), fmt.Sprintf("Publish to %q", subject)) {
		return deniedPublishError(subject, err)
	}
	return nil
}

// sameError reports whether a and b are the same error value. nats.go records each permissions
// violation as a new error (processErr), so a denial never equals the error it replaced; a shared
// nats.go value recorded again (confirmPublished names the one that matters) does. A value that
// cannot be compared - a struct holding a slice in an interface field, say - counts as different
// rather than panicking.
func sameError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return reflect.ValueOf(a).Comparable() && a == b
}
