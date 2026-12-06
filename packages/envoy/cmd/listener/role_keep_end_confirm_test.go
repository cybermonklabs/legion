// What a kept copy's end that finishes the copy in one cursor write and takes no claim reports when
// the stream stored that write and its answer was lost, and when another listener's walk ended the
// copy: walkKeptRole's end of a copy it sends nothing for (keptCopyEnd), and
// endKeptCopyWithDeadLetter's end of a copy owed a dead letter the stream would refuse before its
// publish (deadLetterRefusal).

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

// oneWriteEnd is one of the two ends of a kept copy that finish it in one cursor write, {kept: the
// copy's sequence}, with no claim before it, and what that end reports once the write has landed:
// the copy a row keeps for it, told apart by its sender, the line the report writes at ERROR, and
// the series the report counts one on each of.
type oneWriteEnd struct {
	// sender is the copy's source_session: none for a copy whose end tells no one, which the walk
	// ends with no publish (keptCopyEnd), and one that is not one subject token for a copy owed a
	// dead letter the stream would refuse for good (deadLetterRefusal).
	sender string
	line   string
	series []string
}

var (
	// untoldEnd is walkKeptRole's end of a copy past its hour that names no source session
	// (bus.KeptCopyUnanswered): its ERROR drop line (keptRoleDroppedReport), one count on
	// envoy_role_kept_expired_total and one on envoy_role_kept_expired_unaccounted_total.
	untoldEnd = oneWriteEnd{line: hourDropLine, series: []string{hourExpired, hourExpiredUnaccounted}}
	// refusedEnd is endKeptCopyWithDeadLetter's end of a copy past its hour whose sender is not one
	// subject token: the ERROR line that its dead letter could not be sent, counted refused on
	// envoy_role_dead_letters_total, beside the copy's drop, counted on
	// envoy_role_kept_expired_total (reportKeptCopyEnd).
	refusedEnd = oneWriteEnd{sender: "ses.not-one-token", line: hourRefusedLine, series: []string{hourLettersRefused, hourExpired}}
)

// endConfirmListener is one listener of these rows: a delivery harness over a connection of the
// row's choosing, whose walks judge a copy's age on a clock a minute past the copy's hour (cfg.now),
// which count the copies that end telling no one as main.go does (unaccountedRig), and whose
// handovers wait their pauses on a fake clock nothing moves (cfg.clock), so a pause a handover arms
// is seen there and never waited out. Each listener is a harness of its own, with its own guards
// (roleKeepDrains), as two listener processes are.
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

// keep stores on role's kept lane, through client, the copy end ends, as the listener's keep
// stores one (listenerCopy, bus.KeptMsgID), and returns it with the stream sequence it was stored
// at.
func (end oneWriteEnd) keep(t *testing.T, client *bus.Client, role string) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerCopy(role, end.sender, "a message whose hour ended while no session held the role")
	ack, err := client.PublishStoredAck(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
	if err != nil {
		t.Fatalf("keep event %s on role %s's lane: %v", item.EventID, role, err)
	}
	return item, ack.Sequence
}

// withholdEnd holds back at proxy the one cursor write of these walks that names seq as kept: the
// end's own write, {"kept":seq,"claiming":0} as encoding/json writes bus.KeptRoleCursor, matched
// with the comma after the sequence so that a sequence beginning with seq's digits does not match.
// The hold is let go when the test ends, where the row has not let it go itself.
func withholdEnd(t *testing.T, proxy *testnats.Proxy, role string, seq uint64) *testnats.Withheld {
	t.Helper()
	write := proxy.Withhold(bus.KeptRoleCursorSubject(role), fmt.Sprintf(`"kept":%d,`, seq))
	t.Cleanup(write.Release)
	return write
}

// handoverSettled is what settleHandover read last: whether the handover had returned, with the
// error it returned, and the deadlines armed on its clock.
type handoverSettled struct {
	returned bool
	err      error
	armed    []time.Time
}

// settleHandover waits until the handover whose error comes on ended has returned, or has armed on
// clk the pause of a walk that failed (roleKeepDrainRetryPause) or of one that found the lane busy
// (bus.KeptRoleClaimWindow), whichever a corrected walk takes after it finds another listener's
// write; then it cancels the handover, waits until it has returned, and returns its error, which a
// row logs so that its output says how the walk's write ended. Nothing moves clk, so a handover
// found in its pause stays there until the cancel, and walks the lane no more.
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

// requireReportedOnce fails the test unless end's report of item, the copy stored at seq on role's
// kept lane, was made once over listeners together - its line once at ERROR naming the copy's
// event, and one count on each of its series, summed over the listeners' metrics - and unless
// role's cursor, read through client, stands at or past the copy.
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

// lostAck is the drive of the rows whose one listener, A, has its end's write stored and that
// write's answer lost. A's connection runs through a proxy over this test's account
// (testnats.StartProxy), which holds back A's terminal write once A has sent it (withholdEnd,
// Held). The proxy then holds every reply of the server to A (FreezeServerReplies) and lets the
// write go, so the stream stores it while A waits for its answer; once a direct read of the cursor
// shows the write stored, A's connection reconnects in place (ForceReconnect) and the replies move
// again (Restore). The bus sends the write again, the stream refuses the resend for the cursor's
// sequence, and A's write fails with an error wrapping bus.ErrUnacknowledged, as the bus's row of
// a cursor write stored before a reconnect cut its answer proves. The row waits until A's handover
// has returned or armed a pause (settleHandover), then requires the end reported once and the
// cursor past the copy.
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

// twoListeners is the drive of the rows where listener B ends the copy while listener A's own
// write of the same end has not stored. A's connection runs through a proxy over this test's
// account and waits for each stored publish's answer on a fake acknowledgement clock the row moves
// (bus.WithPublishAcknowledgementClock); B's connects to the server directly. A's walk starts, and
// the proxy holds back its terminal write once A has sent it (withholdEnd, Held): the server has
// not received it, so it can never store. B then walks the lane to its end: B's write of the same
// cursor, {kept: the copy, claiming: 0}, lands, and B reports the copy. The row then moves A's
// acknowledgement clock to the deadline A's write armed, so the write fails unanswered, with an
// error wrapping bus.ErrUnacknowledged, and a listener that reads the cursor back finds B's write.
// Once A's handover has returned or armed a pause (settleHandover), the held write is let go, and
// the stream refuses it, since the cursor moved. The row requires the end reported once over both
// listeners and the cursor past the copy.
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
// cursor write, {kept: its sequence}, and reports it only after that write: the ERROR drop line,
// one count on envoy_role_kept_expired_total and one on envoy_role_kept_expired_unaccounted_total
// (walkKeptRole's keptCopyEnd). The copy is a minute past its hour by the walk's clock, so an hour
// short of roleKeepStaleAge, and the role has no claim. The stream stores listener A's write and
// the answer to it is lost (lostAck): the proxy holds the write until A has sent it, holds the
// server's replies to A while it lets the write go, and A reconnects in place once the cursor
// holds the write, so the bus's resend is refused and A's write fails wrapping
// bus.ErrUnacknowledged. The uncorrected listener takes that write for one that failed: its walk
// fails before the report, and the next walk starts past the copy, so the copy ends with no line
// and no count, and this row fails on it with a count of 0. A listener that reads its own write
// back reports the copy once.
func TestAKeptCopyEndReportsAStoredCursorAfterItsAckIsLost(t *testing.T) {
	t.Parallel()
	untoldEnd.lostAck(t, "end-confirm-untold-ack-lost")
}

// A walk with no holder ends a copy whose hour ended and whose sender is not one subject token
// ("ses.not-one-token") in one plain cursor write, {kept: its sequence}, since the stream would
// refuse the copy's dead letter for good before it is published (endKeptCopyWithDeadLetter,
// deadLetterRefusal), and reports it only after that write: the ERROR line that the dead letter
// could not be sent, one count refused on envoy_role_dead_letters_total, and the copy's drop,
// counted on envoy_role_kept_expired_total. The copy is a minute past its hour by the walk's
// clock, so an hour short of roleKeepStaleAge, and the role has no claim. The stream stores
// listener A's write and the answer to it is lost (lostAck): the proxy holds the write until A has
// sent it, holds the server's replies to A while it lets the write go, and A reconnects in place
// once the cursor holds the write, so the bus's resend is refused and A's write fails wrapping
// bus.ErrUnacknowledged. The uncorrected listener takes that write for one that failed: its walk
// fails before the report, and the next walk starts past the copy, so the refusal is never logged
// or counted, and this row fails on it with a count of 0. A listener that reads its own write back
// reports the refusal once.
func TestADeadLetterRefusalReportsAStoredCursorAfterItsAckIsLost(t *testing.T) {
	t.Parallel()
	refusedEnd.lostAck(t, "end-confirm-refused-ack-lost")
}

// Two listeners walk one lane with no holder, and its one copy, a minute past its hour by both
// walks' clocks and naming no source session, is ended in one cursor write that takes no claim
// (walkKeptRole's keptCopyEnd). Listener A's write is held at the proxy once A has sent it, so it
// never stores; listener B then walks the lane to its end, its own write of the same cursor lands,
// and B reports the copy; only then does A's write fail unanswered, wrapping bus.ErrUnacknowledged
// (twoListeners). B's write reads exactly as A's would have, {kept: the copy, claiming: 0}, so the
// cursor alone does not say whose end it is. The uncorrected listener reports nothing for a write
// that failed, and this row passes on it. A listener that confirms this write as a walk confirms
// the last write of a copy it claimed (roleKeepLaneCursor.confirm), taking {kept: the copy,
// claiming: 0} read back as proof of its own write - a proof that holds only while its own claim of
// the copy is outstanding, and this end takes none - reports B's end as its own, and this row fails
// on it with a count of 2.
func TestAKeptCopyEndDoesNotReportAnotherListenersCursor(t *testing.T) {
	t.Parallel()
	untoldEnd.twoListeners(t, "end-confirm-untold-two-listeners")
}

// Two listeners walk one lane with no holder, and its one copy, a minute past its hour by both
// walks' clocks and sent by "ses.not-one-token", is owed a dead letter the stream would refuse for
// good, so it is ended in one plain cursor write that takes no claim (endKeptCopyWithDeadLetter,
// deadLetterRefusal). Listener A's write is held at the proxy once A has sent it, so it never
// stores; listener B then walks the lane to its end, its own write of the same cursor lands, and B
// reports the refusal; only then does A's write fail unanswered, wrapping bus.ErrUnacknowledged
// (twoListeners). B's write reads exactly as A's would have, {kept: the copy, claiming: 0}, so the
// cursor alone does not say whose end it is. The uncorrected listener reports nothing for a write
// that failed, and this row passes on it. A listener that confirms this write as a walk confirms
// the last write of a copy it claimed (roleKeepLaneCursor.confirm), taking {kept: the copy,
// claiming: 0} read back as proof of its own write - a proof that holds only while its own claim of
// the copy is outstanding, and this end takes none - reports B's refusal as its own, and this row
// fails on it with a count of 2.
func TestADeadLetterRefusalDoesNotReportAnotherListenersCursor(t *testing.T) {
	t.Parallel()
	refusedEnd.twoListeners(t, "end-confirm-refused-two-listeners")
}
