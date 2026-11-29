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

// windowEndedBeforePublish is publishConfirmed's error for a window that ended before the publish:
// err's text alone, and both err and ErrWindowEndedBeforePublish to errors.Is.
type windowEndedBeforePublish struct{ err error }

func (e windowEndedBeforePublish) Error() string { return e.err.Error() }

func (e windowEndedBeforePublish) Unwrap() []error {
	return []error{e.err, ErrWindowEndedBeforePublish}
}

// clientWindow says whether a publish's window is one the bus armed on its client's clock
// (WithClock) apart from the wall clock: a clock other than clock.Real, a clocktest.Fake in a test.
// Such a window ends when that clock's timer fires, and is read only through that end: the
// context windowOn arms on that clock ends there, and the publish reads that context's error, never
// that clock's present. A fake fires its timers only as its test moves it, while a held fake's
// present follows the wall clock all the same (clocktest.Held), so a read of the present would end
// a window its clock has not ended. The deadline the context reports is not the window's end either
// (a fake's deadline context reports its parent's, clocktest), so the caller that armed the window
// passes this beside it. Its zero value is a window that is ctx's alone, and so is a window on
// clock.Real: the real clock's context reports its own deadline, which the wall clock's read of
// ctx's deadline reads.
type clientWindow struct{ apart bool }

// windowOn is ctx under a window that ends at end on clk, armed as PublishCoreContext and
// StartRequestStoredTo arm theirs, with the window that says whether clk is apart from the wall
// clock, and the function that releases it. On the real clock it is context.WithDeadline(ctx, end),
// which reports its own deadline. On any other clock it is a deadline context of clk at end, which
// ends when clk's timer fires there, over ctx shown a deadline nats.go reads
// (clock.WithShownDeadline), which it reports as its own: the context the publish reads is the
// window's own, which a clocktest.Fake ends within the move that reaches its end, where a context
// shown a deadline over it would end on a goroutine the context package starts, after the move.
func windowOn(clk clock.Clock, ctx context.Context, end time.Time) (context.Context, clientWindow, context.CancelFunc) {
	if clk == clock.Real() {
		windowed, cancel := clk.WithDeadline(ctx, end)
		return windowed, clientWindow{}, cancel
	}
	shown, cancelShown := clock.WithShownDeadline(ctx)
	windowed, cancel := clk.WithDeadline(shown, end)
	return windowed, clientWindow{apart: true}, func() {
		cancel()
		cancelShown()
	}
}

// publishConfirmed is publishConfirmedWithin with the zero window: ctx's deadline, a moment of the
// wall clock, is the whole of the publish's window. Its callers bound the publish by ctx, which
// their own callers armed on whatever clock they keep, or by storedMessageWait on the wall clock
// where ctx has no deadline: requestConfirmedOn and RequestCore (stored.go).
func (c *Client) publishConfirmed(ctx context.Context, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	return c.publishConfirmedWithin(ctx, clientWindow{}, conn, msg, publish)
}

// publishConfirmedWithin publishes msg on conn with publish, flushes it within what is left of its
// window (confirmFlushed), and confirms the server accepted it (confirmPublished). The window is
// ctx's: its deadline, a moment of the wall clock, is read on the wall clock, and a window the
// caller armed on its client's clock (windowOn), which window says is apart from the wall clock,
// ends when that clock's timer ends ctx, and is read through ctx's end alone. A nil error means
// the server accepted the publish; otherwise the error is a window already spent
// (errWindowElapsed, and before the publish ErrWindowEndedBeforePublish as well), a read of conn's
// state before the publish that ctx ended (reconnectWaitEnded, with ErrWindowEndedBeforePublish
// too, since nothing was sent), nats.go's refusal before sending (refused), a flush that failed or
// ran out of the window, ErrPublishDenied, or one wrapping ErrPublishUnconfirmed. publish is
// conn.PublishMsg, bound to the same conn: every caller reads its connection once and passes it and
// its PublishMsg, so publish publishes on the connection observe and confirmPublished judge. It is
// a parameter so a test can make the server's answer arrive before publish returns, which is the
// case the state read before it exists for.
//
// The publish and the flush each take nats.go's connection lock first. On the real clock with no
// window clock the flush is nats.go's FlushTimeout, which starts its timeout only once it holds
// the lock; for a window apart from the wall clock, and for a client with a window clock
// (WithWindowClock), the flush waits on ctx, whose end, like the window clock's timeout, runs from
// before the lock (flushWithin). The calls themselves can still wait for the attempt (readWithin).
//
// Both reads of conn's state wait for nats.go's connection lock, which nats.go holds through a
// reconnect's dial and handshake, so each is made within ctx (observeWithin). A read before the
// publish that has not answered when ctx ends is a send made while nats.go reconnects conn: nothing
// is published, and the error is ErrReconnecting with ctx's error, as a wait for the connection
// that ctx ended gives (ensureConnWithContext). A read after the flush that has not answered is
// answered as confirmPublished answers a reconnect.
//
// A ctx that has ended, cancelled or with its window spent, is refused before publish is called,
// never after: a core publish is on its way to the subject the moment publish returns, so
// answering failure behind it tells the caller a message failed that its subscribers receive, and
// a core subject has no duplicate window, so the caller's retry delivers it twice. The deadline ctx
// reports is also read off the wall clock (windowSpent), since it can pass before ctx's timer marks
// ctx done; a ctx with no deadline has the zero one, already spent, though every caller bounds its
// own and windowOn shows a deadline on every ctx it arms. A window on the client's clock is read
// through ctx's error alone, which that clock's timer sets as the clock reaches the window's end.
// ctx is read twice (windowSpent): before the read of conn's state, and again once that read has
// answered, since the read is given ConnLockWait whatever ctx does and ctx can end in it. The check
// after publish stays for a window that runs out during publish itself; that publish is not known
// to have left this process, the same ambiguity a flush that runs out of the window has, and is
// answered the same way. A cancel that lands after the second check goes unseen: the publish is
// made.
func (c *Client) publishConfirmedWithin(ctx context.Context, window clientWindow, conn *nats.Conn, msg *nats.Msg, publish func(*nats.Msg) error) error {
	deadline, _ := ctx.Deadline()
	if err := windowSpent(ctx, deadline); err != nil {
		return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	before, answered := observeWithin(ctx, conn)
	if !answered {
		return windowEndedBeforePublish{reconnectWaitEnded(ctx)}
	}
	if err := windowSpent(ctx, deadline); err != nil {
		return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(msg.Subject), err)}
	}
	if err := publish(msg); err != nil {
		return c.refused(err, len(msg.Data))
	}
	return c.confirmFlushed(ctx, conn, msg.Subject, before, deadline, window)
}

// windowSpent is ctx's error, or context.DeadlineExceeded once the wall clock reaches deadline,
// ctx's, while ctx's timer has not yet marked ctx done, and nil while the window is open. A window
// armed on the client's clock (windowOn) is read through ctx's error alone, which that clock's
// timer sets: nothing of that clock's present is read, so such a window ends where its clock fires
// its timer and nowhere else.
func windowSpent(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// confirmFlushed flushes conn within what is left until deadline, and confirms that the server
// accepted the core publish to subject made on it after before was observed (confirmPublished),
// reading conn's state within ctx. deadline is a moment of the wall clock, always, and is read on
// it: ctx's deadline for publishConfirmedWithin, one that WithShownDeadline shows included, and
// the request's own for a window's Request, which passes the zero window. A window apart from the
// wall clock (clientWindow) is read through ctx alone: once ctx has ended, its clock's timer has
// ended the window. Nothing left until deadline, or such a window ended, is errWindowElapsed, and
// nothing is flushed. On the real clock with no window clock, the flush is nats.go's FlushTimeout,
// given what is left as its timeout, which it starts only once it holds the connection lock, and
// then sends its PING and waits for the server's PONG, on the wall clock, so the timeout bounds
// what follows the lock, from the moment nats.go lets the flush take it, as for every call that
// readWithin lists: a flush that waited X for the lock waits for the server's answer until X after
// deadline. A window apart from the wall clock and a window clock each end the flush from before
// the lock (flushWithin).
func (c *Client) confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time, window clientWindow) error {
	remaining := time.Until(deadline)
	if remaining <= 0 || window.apart && ctx.Err() != nil {
		return errWindowElapsed(subject)
	}
	if err := c.flushWithin(ctx, conn, remaining, window); err != nil {
		return fmt.Errorf("bus: flush publish to %q: %w", subject, err)
	}
	return confirmPublished(ctx, conn, subject, before)
}

// confirmFlushed confirms a core publish without a configured window clock, its window ctx's
// alone and its deadline a moment of the wall clock.
func confirmFlushed(ctx context.Context, conn *nats.Conn, subject string, before connState, deadline time.Time) error {
	return (&Client{}).confirmFlushed(ctx, conn, subject, before, deadline, clientWindow{})
}

// flushWithin flushes conn and waits for the server's PONG. On the real clock with no window clock,
// production's case, that is nats.go's FlushTimeout(timeout), which starts timeout only once it
// holds nats.go's connection lock and reads no ctx. For a window apart from the wall clock
// (clientWindow), and for a client with a window clock (WithWindowClock), it is nats.go's
// FlushWithContext of ctx, shown a deadline nats.go reads (clock.WithShownDeadline), under timeout
// on the window clock for a client with one: the flush ends at ctx's end, which for such a window
// is its clock's timer at the window's end, or at the window clock's timeout, whichever comes
// first, each running from before the flush waits for the lock.
func (c *Client) flushWithin(ctx context.Context, conn *nats.Conn, timeout time.Duration, window clientWindow) error {
	if c.windowClock == nil && !window.apart {
		return conn.FlushTimeout(timeout)
	}
	flushing := ctx
	if c.windowClock != nil {
		var cancel context.CancelFunc
		flushing, cancel = c.windowClock.WithTimeout(flushing, timeout)
		defer cancel()
	}
	flushing, cancelShown := clock.WithShownDeadline(flushing)
	defer cancelShown()
	return conn.FlushWithContext(flushing)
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
// In production the request's wall deadline sets the flush's time budget, and the request's
// timeout fires at that same deadline. A test's acknowledgement clock
// (WithPublishAcknowledgementClock) can fire the timeout before it, and the timeout then waits for
// the flush, whose budget is still what was left of the wall deadline, run on the window clock
// when the client has one (flushWithin).
//
// One change goes unseen: the last error set to a shared nats.go value (ErrSlowConsumer,
// ErrMaxSubscriptionsExceeded), then this publish's violation, then that same value again, all
// between the two observations. nats.go exposes no error counter to tell that from no change. Both
// connections that publish on core subjects carry subscriptions: Dispatch's carries its JetStream
// reply inboxes and the webhook sweeper's KV watch, and the listener's carries its notification
// stream consumer and the reply inboxes of its role forwards. The role-lane subscription whose
// handler forwards runs on a connection of its own under limits far above any backlog its handler
// can build (ConnectRoleLane), so it reports a slow consumer only under a flood no measured load
// comes near; every other subscription keeps nats.go's defaults (500,000 messages, 64 MiB per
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
