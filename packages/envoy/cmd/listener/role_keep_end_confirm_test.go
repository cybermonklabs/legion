package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type oneWriteEnd struct {
	sender string
	line   string
	series []string
}

var (
	untoldEnd  = oneWriteEnd{line: hourDropLine, series: []string{hourExpired, hourExpiredUnaccounted}}
	refusedEnd = oneWriteEnd{sender: "ses.not-one-token", line: hourRefusedLine, series: []string{hourLettersRefused, hourExpired}}
)

type endConfirmListener struct {
	harness listenerDeliveryHarness
	cfg     listenerDeliveryHandlerConfig
	clock   *clocktest.Fake
}

func newEndConfirmListener(t *testing.T, client *bus.Client) *endConfirmListener {
	t.Helper()
	harness := newListenerDeliveryHarnessOn(t, client)
	l := &endConfirmListener{harness: harness, cfg: harness.config, clock: clocktest.New(time.Now())}
	l.cfg.roleKeptExpiredUnaccounted = harness.metrics.NewCounter(hourExpiredUnaccounted, "test")
	l.cfg.now = func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
	l.cfg.clock = l.clock
	l.cfg = wireTestRoleForwarder(t, l.cfg)
	return l
}

func (end oneWriteEnd) keep(t *testing.T, client *bus.Client, role string) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerCopy(role, end.sender, "a message whose hour ended while no session held the role")
	ack, err := client.PublishStoredAck(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
	if err != nil {
		t.Fatalf("keep event %s on role %s's lane: %v", item.EventID, role, err)
	}
	return item, ack.Sequence
}

func withholdEnd(t *testing.T, proxy *testnats.Proxy, role string, seq uint64) *testnats.Withheld {
	t.Helper()
	write := proxy.Withhold(bus.KeptRoleCursorSubject(role), fmt.Sprintf(`"kept":%d,`, seq))
	t.Cleanup(write.Release)
	return write
}

type handoverSettled struct {
	returned bool
	err      error
	armed    []time.Time
}

func settleHandover(t *testing.T, clk *clocktest.Fake, cancel context.CancelFunc, ended <-chan error) error {
	t.Helper()
	pauses := []time.Time{clk.Now().Add(roleKeepDrainRetryPause), clk.Now().Add(bus.KeptRoleClaimWindow)}
	settled := testwait.Until(t, fmt.Sprintf("the handover to return or to arm its pause of %s or %s", roleKeepDrainRetryPause, bus.KeptRoleClaimWindow),
		func() (handoverSettled, bool) {
			select {
			case err := <-ended:
				return handoverSettled{returned: true, err: err}, true
			default:
			}
			armed := clk.Armed()
			return handoverSettled{armed: armed}, slices.ContainsFunc(pauses, func(at time.Time) bool { return slices.Contains(armed, at) })
		})
	cancel()
	if !settled.returned {
		return testwait.Receive(t, "the handover cancelled in its pause to return", ended)
	}
	return settled.err
}

func (end oneWriteEnd) requireReportedOnce(t *testing.T, client *bus.Client, role string, item contracts.Envelope, seq uint64, listeners ...*endConfirmListener) {
	t.Helper()
	lines := 0
	counted := make([]int64, len(end.series))
	for _, l := range listeners {
		lines += len(linesIn(l.harness.logs.String(), end.line, map[string]any{"role": role, "event_id": item.EventID, "level": "ERROR"}))
		body := metricsBody(t, l.harness)
		for i, series := range end.series {
			counted[i] += max(0, counterValue(t, body, series))
		}
	}
	stored, err := client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	once := lines == 1 && !slices.ContainsFunc(counted, func(n int64) bool { return n != 1 })
	if !once || stored.Cursor.Kept < seq {
		t.Fatalf("the end of the copy at %d (event %s) wrote %d ERROR lines %q and counted %v on %v over %d listeners, and role %s's cursor stands at kept %d; want one line, one count on each series and the cursor at or past %d",
			seq, item.EventID, lines, end.line, counted, end.series, len(listeners), role, stored.Cursor.Kept, seq)
	}
}

func (end oneWriteEnd) lostAck(t *testing.T, role string) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	clientA := setupPublishTestClientOn(t, proxy.URL())
	a := newEndConfirmListener(t, clientA)
	direct := setupPublishTestClient(t)
	item, seq := end.keep(t, direct, role)
	write := withholdEnd(t, proxy, role, seq)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	t.Logf("role %s's copy at %d is a minute past its hour by A's clock and the role has no claim, so A's walk ends it in one cursor write, which waits at the proxy", role, seq)
	ended := startDrain(ctx, a.cfg, role, a.cfg.now)
	testwait.Receive(t, "listener A's walk to send its terminal cursor write", write.Held())
	proxy.FreezeServerReplies()
	write.Release()
	testwait.Until(t, fmt.Sprintf("the stream to store A's write of role %s's cursor past %d, with its answer held at the proxy", role, seq),
		func() (bus.KeptRoleCursor, bool) {
			stored, err := direct.ReadKeptRoleCursor(testwait.Context(t), role)
			return stored.Cursor, err == nil && stored.Cursor.Kept >= seq
		})
	if err := clientA.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect listener A's connection in place while its cursor write waits for its answer: %v", err)
	}
	proxy.Restore()
	t.Logf("listener A's handover returned %v", settleHandover(t, a.clock, cancel, ended))
	end.requireReportedOnce(t, direct, role, item, seq, a)
}

func (end oneWriteEnd) twoListeners(t *testing.T, role string) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	ackClock := clocktest.New(time.Now())
	a := newEndConfirmListener(t, setupPublishTestClientOn(t, proxy.URL(), bus.WithPublishAcknowledgementClock(ackClock)))
	b := newEndConfirmListener(t, setupPublishTestClient(t))
	item, seq := end.keep(t, b.harness.client, role)
	write := withholdEnd(t, proxy, role, seq)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	t.Logf("role %s's copy at %d is a minute past its hour by both listeners' clocks and the role has no claim; A's walk sends its one cursor write, which waits at the proxy", role, seq)
	ended := startDrain(ctx, a.cfg, role, a.cfg.now)
	testwait.Receive(t, "listener A's walk to send its terminal cursor write", write.Held())
	var drained error
	bctx := testwait.Context(t)
	testwait.Returns(t, "listener B's handover of role "+role+"'s lane", func() {
		drained = drainKeptRole(bctx, b.cfg, role, b.cfg.now)
	})
	if drained != nil {
		t.Fatalf("listener B's handover of role %s's lane = %v, want it ended with the copy at %d", role, drained, seq)
	}
	t.Logf("listener B ended the copy at %d; A's write, never received by the server, now goes unanswered", seq)
	armed := ackClock.AwaitArmed(t, "listener A's terminal cursor write to wait for its acknowledgement", 1)
	ackClock.Set(armed[0])
	t.Logf("listener A's handover returned %v", settleHandover(t, a.clock, cancel, ended))
	write.Release()
	end.requireReportedOnce(t, b.harness.client, role, item, seq, a, b)
}

// A walk with no holder ends a copy whose hour ended and that names no source session in one
// cursor write that names its sequence as kept, and reports it only after that write: the ERROR
// drop line, one count on envoy_role_kept_expired_total and one on
// envoy_role_kept_expired_unaccounted_total (walkKeptRole's keptCopyEnd). The copy is a minute
// past its hour by the walk's clock, so 59 minutes short of stale (roleKeepStaleAfter), and the
// role has no claim. The stream stores listener A's write and the answer to it is lost (lostAck):
// the proxy holds the write until A has sent it, holds the server's replies to A while it lets the
// write go, and A reconnects in place once the cursor holds the write, so the bus's resend is
// refused and A's write fails wrapping bus.ErrUnacknowledged. A reads its write back by its end_id
// and reports the copy once.
func TestAKeptCopyEndReportsAStoredCursorAfterItsAckIsLost(t *testing.T) {
	t.Parallel()
	untoldEnd.lostAck(t, "end-confirm-untold-ack-lost")
}

// A walk with no holder ends a copy whose hour ended and whose sender is not one subject token
// ("ses.not-one-token") in one cursor write that names its sequence as kept, since the stream
// would refuse the copy's dead letter for good before it is published (endKeptCopyWithDeadLetter,
// deadLetterRefusal), and reports it only after that write: the ERROR line that the dead letter
// could not be sent, one count refused on envoy_role_dead_letters_total, and the copy's drop,
// counted on envoy_role_kept_expired_total. The copy is a minute past its hour by the walk's
// clock, so 59 minutes short of stale (roleKeepStaleAfter), and the role has no claim. The stream
// stores listener A's write and the answer to it is lost (lostAck): the proxy holds the write until
// A has sent it, holds the server's replies to A while it lets the write go, and A reconnects in
// place once the cursor holds the write, so the bus's resend is refused and A's write fails
// wrapping bus.ErrUnacknowledged. A reads its write back by its end_id and reports the refusal
// once.
func TestADeadLetterRefusalReportsAStoredCursorAfterItsAckIsLost(t *testing.T) {
	t.Parallel()
	refusedEnd.lostAck(t, "end-confirm-refused-ack-lost")
}

// Two listeners walk one lane with no holder, and its one copy, a minute past its hour by both
// walks' clocks and naming no source session, is ended in one cursor write that takes no claim
// (walkKeptRole's keptCopyEnd). Listener A's write is held at the proxy once A has sent it, so it
// never stores; listener B then walks the lane to its end, its own write lands, and B reports the
// copy; only then does A's write fail unanswered, wrapping bus.ErrUnacknowledged (twoListeners).
// The two writes name the same copy as kept under distinct end_id values, so A's read back finds
// B's write and A reports nothing: the copy is reported once.
func TestAKeptCopyEndDoesNotReportAnotherListenersCursor(t *testing.T) {
	t.Parallel()
	untoldEnd.twoListeners(t, "end-confirm-untold-two-listeners")
}

// Two listeners walk one lane with no holder, and its one copy, a minute past its hour by both
// walks' clocks and sent by "ses.not-one-token", is owed a dead letter the stream would refuse for
// good, so it is ended in one cursor write that takes no claim (endKeptCopyWithDeadLetter,
// deadLetterRefusal). Listener A's write is held at the proxy once A has sent it, so it never
// stores; listener B then walks the lane to its end, its own write lands, and B reports the
// refusal; only then does A's write fail unanswered, wrapping bus.ErrUnacknowledged
// (twoListeners). The two writes name the same copy as kept under distinct end_id values, so A's
// read back finds B's write and A reports nothing: the refusal is reported once.
func TestADeadLetterRefusalDoesNotReportAnotherListenersCursor(t *testing.T) {
	t.Parallel()
	refusedEnd.twoListeners(t, "end-confirm-refused-two-listeners")
}
