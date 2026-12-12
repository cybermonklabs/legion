package bus

import (
	"context"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ReconnectRecheck is reconnectRecheck, the longest a send waiting for a reconnect
// (ensureConnWithContext) goes without reading the connection's status again, for a test outside
// the package that reads the recheck armed on a client's clock (WithClock).
const ReconnectRecheck = reconnectRecheck

// PublishBound is publishBound, the bound of a publish that names no deadline of its own, and
// RecoveryFirstBackoff and RecoveryMaxBackoff are recoveryFirstBackoff and recoveryMaxBackoff, the
// initial back-off and cap of a recovery's retries (recoverUntilHealthy), for a test outside the
// package that moves a client's clock (WithClock) past each of them; ConnectRetryWait is
// connectRetryWait, the wait after each failed dial of a connect, for one that moves a dial clock
// (WithDialClock) past it.
const (
	PublishBound         = publishBound
	ConnectRetryWait     = connectRetryWait
	RecoveryFirstBackoff = recoveryFirstBackoff
	RecoveryMaxBackoff   = recoveryMaxBackoff
)

// PublishAcknowledgementTimeout is the window's wait for a stream acknowledgement. A test can
// use it to wait for the deadline to arm before moving the client's acknowledgement clock.
const PublishAcknowledgementTimeout = publishAcknowledgementTimeout

// RunEventWorkName is the runtime symbol name of (*Client).runEventWork, derived from the method
// expression so a rename updates every test outside the package that matches it in a goroutine
// dump's "created by" line.
var RunEventWorkName = runtime.FuncForPC(reflect.ValueOf((*Client).runEventWork).Pointer()).Name()

// CallbackLinesWriterName is the runtime symbol name of (*callbackLines).writeHeld, the goroutine a
// connection's writer of its callbacks' lines runs while it holds a line, derived as
// RunEventWorkName is.
var CallbackLinesWriterName = runtime.FuncForPC(reflect.ValueOf((*callbackLines).writeHeld).Pointer()).Name()

// StandJustBefore, RequireArmed, RequireNothingYet and EndsOnlyAt are standJustBefore,
// requireArmed, requireNothingYet and endsOnlyAt, the steps of a row that moves a client's clock
// (WithClock) or a dial clock (WithDialClock) past a wait only once the code has armed it, for a
// test outside the package.
func StandJustBefore(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	standJustBefore(t, fake, end, what)
}

func RequireArmed(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	requireArmed(t, fake, end, what)
}

func RequireNothingYet[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	requireNothingYet(t, ch, what)
}

func EndsOnlyAt[T any](t *testing.T, fake *clocktest.Fake, end time.Time, what string, ended <-chan T) T {
	t.Helper()
	return endsOnlyAt(t, fake, end, what, ended)
}

// WindowLifeEnded is lifeEnded of sender, a window (WindowUntil) a send or a Probe has pinned: the
// channel closed once the life it pinned ends (connLife), which the drain records on a goroutine of
// its own as it takes nats.go's report of the loss, for a test outside the package whose next step
// needs that end. It is nil for a window nothing has pinned yet.
func WindowLifeEnded(sender Sender) <-chan struct{} {
	return sender.(*window).lifeEnded()
}

// CallOnDialClock is callOnDialClock, for a test outside the package: it makes call, whose connect
// waits between its tries on dialClock (WithDialClock), on a goroutine of its own, moves dialClock
// to each wait call arms on it, once armed, until call returns, and returns what call returned. A
// row whose client takes a fake as its own clock (WithClock) gives the dial clock a second fake,
// since a move of WithClock's fake would fire a start's read limits and hang guard early.
func CallOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	return callOnDialClock(t, dialClock, what, call)
}

// ShortReconnectWait is shortReconnectWait, for a test outside the package.
const ShortReconnectWait = shortReconnectWait

// Answered is answered, for a test outside the package. It puts six options before the row's:
// WithStartHangGuard, WithRequestWait, WithBucketReadTimeout and WithCoreSendAnswerWait each use
// the time left to the test's give-up. WithPublishAcknowledgementClock and WithPullClock each
// get a fake of their own that nothing moves before that give-up (MovedAtTheGiveUp).
// These cover a client whose starts, JetStream requests, bucket reads, core subscription
// confirmations, stored acknowledgements and session consumer pulls the row needs answered:
// their default wall-clock bounds are margins a loaded runner can pass.
// Under -timeout 0 it adds none of these options. An option the row supplies wins over the
// corresponding option put first here.
func Answered(t *testing.T, options ...ConnectOption) []ConnectOption {
	return answered(t, options...)
}

// MovedAtTheGiveUp is movedAtTheGiveUp, for a test outside the package: fake, held as the row holds
// it until the test's give-up. At the give-up it first fails the test, naming the move and the
// deadlines armed on fake, and only then moves fake past every one of them, so a call that waits
// on a bound armed there, such as a start's hang guard, ends at the give-up with that bound's
// error rather than at the test binary's -timeout. The failure comes first so that nothing the
// move makes happen can turn into a pass: a row's own waits give up at the same moment and read
// their condition once more, and a bound that the move fires must not be read as the answer the
// row waited for. A row that has ended by the give-up is neither failed nor moved. Under
// -timeout 0 it arms nothing.
func MovedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
	return movedAtTheGiveUp(t, fake)
}

// WithReconnectWaitTick runs tick at each pass of the client's wait for a reconnect
// (ensureConnWithContext), before the pass blocks, and reads a connection event tick causes before
// the wait looks at its context, so a test outside the package can tell a publish is inside that
// wait, or act at the moment the wait ends. It is compiled into the package's tests only; no
// production connect can set it.
func WithReconnectWaitTick(tick func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.reconnectWaitTick = tick })
}

// ReconnectWorkDone reports whether the client has worked through every connection event its
// callbacks handed it (queueReconnect): nothing is queued and no goroutine of the client's is
// working one. It is compiled into the package's tests only.
func (c *Client) ReconnectWorkDone() bool {
	c.reconnectQueueMu.Lock()
	defer c.reconnectQueueMu.Unlock()
	return !c.reconnectRunning && len(c.reconnectQueue) == 0
}

// WithFlushTimeout replaces the flush in flushWithin's real-clock path, so a test outside the
// package can record the timeout the publish path chose and return the flush's result. Nil keeps
// nats.go's FlushTimeout. It is compiled into the package's tests only; no production connect can
// set it.
func WithFlushTimeout(flush func(*nats.Conn, time.Duration) error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.flushTimeout = flush })
}

// RequestOutcomeForTest gives the external window tests the production reply classifier.
var RequestOutcomeForTest = requestOutcome

// ExpectedStreamMismatch gives the external window tests the server refusal matched by the bus.
var ExpectedStreamMismatch = expectedStreamMismatch

// WithBeforeRequestFlush runs before on the goroutine that flushes a Request's publish, right
// before that flush begins, so a test outside the package can have the connection lost by the time
// the flush starts - the interleaving in which nats.go answers the flush with nothing, having
// cleared its pending flushes as the connection turned reconnecting. The wait for the request's
// answer runs beside that goroutine and is not held by the hook. It is compiled into the package's
// tests only; no production connect can set it.
func WithBeforeRequestFlush(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestFlush = before })
}

// WithBeforeRequestWait runs before on a Request's wait for its answer each time the wait is about
// to sleep, with the channel whose close is the loss the wait answers, so a test outside the
// package can tell whether the wait sleeps on a loss it has already seen. The wait does not sleep
// until before returns. It is compiled into the package's tests only; no production connect can
// set it.
func WithBeforeRequestWait(before func(loss <-chan struct{})) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestWait = before })
}

// BeforeReportEndsLife runs before on the drain of conn's lives (connLife) each time it has taken a
// report of nats.go's, and before it ends the life at that report; the life ends only once before
// returns. It follows conn from now on when nothing follows it yet (lifeOf). A test outside the
// package holds the end of a lost connection's life with it, so the client hears of the loss
// first. It is compiled into the package's tests only.
func BeforeReportEndsLife(conn *nats.Conn, before func()) {
	lifeOf(conn).reportTaken.Store(&before)
}

// RequireLostWithTheConnection is requireLostWithTheConnection (request_lost_test.go) for a test
// outside the package: call's request on conn is dropped by relay, the link is then cut, and call
// must answer ErrRequestLostWithConnection at the reconnect.
func RequireLostWithTheConnection(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, what string, call func(context.Context) error) {
	t.Helper()
	requireLostWithTheConnection(t, relay, conn, what, call)
}

// WithBeforeCoreSendFlush runs before on the goroutine of a send of the core subscription
// (sendCore), after the bind and right before the flush that waits for the server's answer, so a
// test can replace the connection's session while the send is open. It is compiled into the
// package's tests only; no production connect can set it.
func WithBeforeCoreSendFlush(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeCoreSendFlush = before })
}

// WithAfterCoreSendFlush runs after on the goroutine of a send of the core subscription
// (sendCore), right after the flush returns and before the server's answer is read, so a test can
// drop the connection between the answer's arrival and its read. It is compiled into the package's
// tests only; no production connect can set it.
func WithAfterCoreSendFlush(after func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.afterCoreSendFlush = after })
}

// WithSignalledRecordRead runs read after each read of the client's record of refused publishes
// that a refusal's signal woke in a send waiting on it (refusedByRecord), with what that read
// found: the refusal it took, or nil when the refusal was another send's. refusedByRecord holds no
// lock of its own when it calls read, but a reconnect hook's watch (watchRefused) calls it with
// rewatchMu held (rewatch), so a read that waits for its test stops that run of the reconnect
// hooks. A test learns from it that a waiting send has read the record since a refusal was
// recorded and what it took there, and that a send's answer came from such a read and not from
// the read it makes once its own wait ran out. It is compiled into the package's tests only; no
// production connect can set it.
func WithSignalledRecordRead(read func(found error)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.signalledRecordRead = read })
}

// WithRequestFlushSettled starts settled, with the Request's subject, on a goroutine of its own
// once a Request has settled a flush that returned before its timeout fired and left the request
// unanswered (window.request), so a test that moves the Request's acknowledgement clock
// (WithPublishAcknowledgementClock) past the timeout only once settled has run for that subject
// has the Request settle the flush first, every time. It marks the flush alone: the timeout stays
// on the acknowledgement clock, and the mark neither fires, delays nor replaces it. It is compiled
// into the package's tests only; no production connect can set it.
func WithRequestFlushSettled(settled func(subject string)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestFlushSettled = settled })
}

// WithClosedHook runs hook at the start of the client's handling of each close of a connection it
// dialled (onClosed), before the recovery the close starts, so a test can hold that work and catch
// a caller that returned before it ran. It is compiled into the package's tests only; no
// production connect can set it.
func WithClosedHook(hook func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closedHook = hook })
}

// WithCloseSettleBound has the close of a failed start wait for its callbacks and its recovery for
// up to bound (closeSettled), in place of failedStartCloseBound, so a test that holds that close
// (WithClosedHook) decides when it ends, not the production bound. It is compiled into the
// package's tests only; no production connect can set it.
func WithCloseSettleBound(bound time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closeSettleBound = bound })
}

// WithWatchWentOn runs went on the goroutine of each connection watch of the client
// (connWatch.lost, connWatch.bound) each time a connection event it woke on left its request
// unlost, once it has taken the channel it waits on next and before it waits there, so a test can
// land the reconnect that follows a disconnect in that moment. It is compiled into the package's
// tests only; no production connect can set it.
func WithWatchWentOn(went func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.watchWentOn = went })
}

// HookCoverage reads the connection events and how many the successful hook runs covered.
func HookCoverage(c *Client) (events, covered uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connEvents, c.hookedEvents
}
