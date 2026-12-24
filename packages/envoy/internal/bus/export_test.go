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

func CallOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	return callOnDialClock(t, dialClock, what, call)
}

func Answered(t *testing.T, options ...ConnectOption) []ConnectOption {
	return answered(t, options...)
}

func StartDeadline(t testing.TB) DialOption {
	return startDeadline(t)
}

func MovedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
	return movedAtTheGiveUp(t, fake)
}

func AcknowledgementsUntilTheGiveUp(t testing.TB) ConnectOption {
	return acknowledgementsUntilTheGiveUp(t)
}

func WithReconnectWaitTick(tick func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.reconnectWaitTick = tick })
}

// Only tests set the reporter's clock; deployed connections keep one-second real-clock reads.
func WithRefusalReportClock(c clock.Clock) DialOption {
	return func(o *connectOpts) { o.refusalReportClock = c }
}

// PairReplacementDials holds successful replacement dials until both callers can race to install.
// It changes a process-wide hook, so its caller must not run in parallel.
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

func (c *Client) ReconnectWorkDone() bool {
	c.reconnectQueueMu.Lock()
	defer c.reconnectQueueMu.Unlock()
	return !c.reconnectRunning && len(c.reconnectQueue) == 0
}

// RequestOutcomeForTest gives the external window tests the production reply classifier.
var RequestOutcomeForTest = requestOutcome

// ExpectedStreamMismatch gives the external window tests the server refusal matched by the bus.
var ExpectedStreamMismatch = expectedStreamMismatch

func WithBeforeRequestFlush(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestFlush = before })
}

func WithBeforeRequestWait(before func(loss <-chan struct{})) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestWait = before })
}

func BeforeReportEndsLife(conn *nats.Conn, before func()) {
	lifeOf(conn).reportTaken.Store(&before)
}

// ReportWatcherStops exposes answers that Stop's callers otherwise discard.
// It changes a process-wide hook, so its caller must not run in parallel.
func ReportWatcherStops(t *testing.T, report func(error)) {
	t.Helper()
	previous := watcherStopHook.Swap(&report)
	t.Cleanup(func() { watcherStopHook.Store(previous) })
}

func WithBeforeCoreSendFlush(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeCoreSendFlush = before })
}

func WithAfterCoreSendFlush(after func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.afterCoreSendFlush = after })
}

func WithSignalledRecordRead(read func(found error)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.signalledRecordRead = read })
}

func WithRequestExpiry(expiry func(deadline time.Time) (expired <-chan time.Time, flushSettled func())) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestExpiry = expiry })
}

func WithClosedHook(hook func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closedHook = hook })
}

func WithCloseSettleBound(bound time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closeSettleBound = bound })
}

func HookCoverage(c *Client) (events, covered uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connEvents, c.hookedEvents
}
