package bus

import (
	"context"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ReconnectRecheck is reconnectRecheck, the longest a send waiting for a reconnect
// (ensureConnWithContext) goes without reading the connection's status again, for a test outside
// the package that holds a span past the moment such a send is woken at the latest.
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

// SilentCutPingInterval and SilentCutMaxPingsOut are silentCutPingInterval and
// silentCutMaxPingsOut, the pings WithSilentCutDetection gives each connection, for a test outside
// the package that reads them on a connection rather than timing how soon a silent cut is noticed.
const (
	SilentCutPingInterval = silentCutPingInterval
	SilentCutMaxPingsOut  = silentCutMaxPingsOut
)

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

// CallOnDialClock is callOnDialClock, for a test outside the package: it makes call, whose connect
// waits between its tries on dialClock (WithDialClock), on a goroutine of its own, moves dialClock
// to each wait call arms on it, once armed, until call returns, and returns what call returned. A
// row whose client takes a fake as its own clock (WithClock) gives the dial clock a second fake,
// since a move of WithClock's fake would fire a start's read limits and hang guard early.
func CallOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	return callOnDialClock(t, dialClock, what, call)
}

// Answered is answered, for a test outside the package: the row's options with a request wait
// (WithRequestWait) and a start's hang guard (WithStartHangGuard), each of the time left to the
// test's give-up, and a start deadline (WithStartDeadline) at the give-up, put first, for a client
// whose JetStream requests and start the row needs answered, since the bus's ten seconds, its 36 s
// guard and its start's ten tries are margins a loaded runner can pass, and none of them under
// -timeout 0. An option the row names after it, a WithRequestWait or a WithStartHangGuard of its
// own among them, wins.
func Answered(t *testing.T, options ...ConnectOption) []ConnectOption {
	return answered(t, options...)
}

// StartDeadline is startDeadline, for a test outside the package: WithStartDeadline at the test's
// give-up, for a start the row needs connected whose other options it leaves alone, a Dial's among
// them, and no deadline under -timeout 0.
func StartDeadline(t testing.TB) DialOption {
	return startDeadline(t)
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

// AcknowledgementsUntilTheGiveUp is acknowledgementsUntilTheGiveUp, for a test outside the
// package: the client's acknowledgement clock (WithPublishAcknowledgementClock) a fake that nothing
// moves before the test's give-up (MovedAtTheGiveUp), for a client whose stored publishes the row
// needs acknowledged.
func AcknowledgementsUntilTheGiveUp(t testing.TB) ConnectOption {
	return acknowledgementsUntilTheGiveUp(t)
}

// WithReconnectWaitTick runs tick at each pass of the client's wait for a reconnect
// (ensureConnWithContext), before the pass blocks, and reads a connection event tick causes before
// the wait looks at its context, so a test outside the package can tell a publish is inside that
// wait, or act at the moment the wait ends. It is compiled into the package's tests only; no
// production connect can set it.
func WithReconnectWaitTick(tick func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.reconnectWaitTick = tick })
}

// WithRefusalReportClock has the report of a refused credential before the client's or Dial's
// background connection first connects (reportRefusalsUntilConnected) read the connection once
// each second of c, not of the real clock, so a test that holds c moves the report from one
// reading to the next and knows how many it has made. It is compiled into the package's tests
// only; no production connect can set it.
func WithRefusalReportClock(c clock.Clock) DialOption {
	return func(o *connectOpts) { o.refusalReportClock = c }
}

// PairReplacementDials has every replacement dial that connects until t ends (connectWithContext,
// replacementDialHook) wait, before it returns its connection, until a second one has connected
// beside it, or until its ctx or the test's give-up ends: the publish and the recovery a close
// starts each dial one, so both connect before either installs, and the second to install
// discards its own. The hook is the process's, so a test that sets it runs alone. It is compiled
// into the package's tests only.
func PairReplacementDials(t *testing.T) {
	t.Helper()
	giveUp := testwait.Context(t)
	var mu sync.Mutex
	var waiting chan struct{}
	hook := func(ctx context.Context) {
		mu.Lock()
		if waiting != nil {
			close(waiting)
			waiting = nil
			mu.Unlock()
			return
		}
		paired := make(chan struct{})
		waiting = paired
		mu.Unlock()
		select {
		case <-paired:
		case <-ctx.Done():
		case <-giveUp.Done():
		}
	}
	previous := replacementDialHook.Swap(&hook)
	t.Cleanup(func() { replacementDialHook.Store(previous) })
}

// ReconnectWorkDone reports whether the client has worked through every connection event its
// callbacks handed it (queueReconnect): nothing is queued and no goroutine of the client's is
// working one. It is compiled into the package's tests only.
func (c *Client) ReconnectWorkDone() bool {
	c.reconnectQueueMu.Lock()
	defer c.reconnectQueueMu.Unlock()
	return !c.reconnectRunning && len(c.reconnectQueue) == 0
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
// report of nats.go's that it reads for the life (reconnecting, disconnected or closed), and before
// it ends the life at that report, or keeps it at a failed handshake's reconnecting
// (reportReading); the life ends only once before returns. It follows conn from now on when nothing
// follows it yet (lifeOf). A test outside the package holds the end of a lost connection's life
// with it, so the client hears of the loss first. It is compiled into the package's tests only.
func BeforeReportEndsLife(conn *nats.Conn, before func()) {
	lifeOf(conn).reportTaken.Store(&before)
}

// ReportWatcherStops has every KeyWatcher.Stop until t ends call report with its answer as it
// returns (watcherStopHook), so a test outside the package reads how the stop of a caller that
// drops its stop's error ended. report runs on the stopping goroutine, so it must not wait. The
// hook is the process's, so a test that sets it runs alone. It is compiled into the package's tests
// only.
func ReportWatcherStops(t *testing.T, report func(error)) {
	t.Helper()
	previous := watcherStopHook.Swap(&report)
	t.Cleanup(func() { watcherStopHook.Store(previous) })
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

// WithRequestExpiry has each Request's timeout fire when the channel expiry returns for it does,
// in place of a timer at the request's deadline; a nil channel keeps that timer. The func expiry
// returns beside it, when not nil, runs once the Request has settled a flush that returned before
// its timeout fired, on the Request's own goroutine: a test that fires the timeout from it has the
// Request settle the flush first, every time. A Request whose timeout fires while its flush has
// not returned waits for the flush. Its deadline bounds what follows the flush's take of nats.go's
// connection lock, from the moment nats.go lets the flush take it (confirmFlushed): a flush that
// waited X for the lock waits for the server's answer until X after the deadline. So a test that
// fires the timeout at once and gives the Request a long deadline has the flush's verdict in the
// answer however late the scheduler runs the flush. It is compiled into the package's tests only;
// no production connect can set it.
func WithRequestExpiry(expiry func(deadline time.Time) (expired <-chan time.Time, flushSettled func())) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestExpiry = expiry })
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

// HookCoverage reads the connection events and how many the successful hook runs covered.
func HookCoverage(c *Client) (events, covered uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connEvents, c.hookedEvents
}

// HoldsSeedWork is HoldsSeed's answer for text, and the work it did: the steps of its scans,
// their checksums and its decodings (holdsSeed), counted for this call alone.
func HoldsSeedWork(text string) (found bool, work uint64) {
	found = holdsSeed(text, &work)
	return found, work
}
