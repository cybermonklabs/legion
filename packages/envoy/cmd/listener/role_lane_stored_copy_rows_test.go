package main

// These rows check the role lane's paths for a stored copy of a role message: a read for a frame's
// withdrawal mark that ran out its bound, a withdrawal while the role's claim still names the
// holder, and the session relay's send of a withdrawn frame to a
// holder that claimed its role back; a keep after a forward once more whose outcome is unknown; a
// delivery_failed for a message an earlier forward of which may be stored; a duplicate whose
// withdrawal read failed and that was then resolved to another holder; and a withdrawal after an
// acknowledgement that ran past the stop. The row of a keep a rule refuses at the stop holds the
// stop's branch of the refusal's end (roleForwarder.endRefused).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A message withdrawn from a holder with no record reaches that holder once when it comes back,
// however far along its role's kept lane the withdrawal mark lies: the walk's forward of the kept
// copy meets the withdrawn frame as a duplicate and reads the lane for the frame's mark within one
// bound (keptScanBound). A read that reads its whole bound without finding the frame's message
// settles nothing, so the walk confirms no delivery and leaves the copy on the lane, and the next
// read goes on from where that one stopped, which reaches the mark. The row's listener reads two
// copies a bound, and three kept copies of other messages lie between the frame and its mark.
// Before, the read that ran out its bound counted the frame as standing, the walk confirmed the
// kept copy delivered, and A, whose relay had taken the withdrawn frame off its subject meeting the
// mark, received nothing.
func TestAWithdrawalMarkPastTheScanBoundStillReachesTheReturningHolderOnce(t *testing.T) {
	t.Parallel()
	const bound = 2
	rig := newCrashRig(t, crashKeptScanMax(bound))
	const a, role, message = "ses_scanbound_a", "scanbound", "a message whose mark lies past one scan bound"
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	proceed := make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() { <-proceed })

	item := rig.onLane(role, message)
	frame := rig.awaitStored(contracts.LegacyAgentSubject(a), item.EventID, "the first forward on "+a+"'s subject")
	ctx := testwait.Context(t)
	for i := range bound + 1 {
		other := newEnvelope("agent", contracts.RoleTopicPrefix+role, "another kept message "+strconv.Itoa(i))
		if err := rig.harness.client.PublishStoredAs(ctx, bus.KeptRoleSubject(role), other, bus.KeptMsgID(other.DedupeKey, role)); err != nil {
			t.Fatalf("store kept copy %d: %v", i, err)
		}
	}
	releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	deleteSessionRecord(t, rig, a)
	letProceed()
	rig.cfg().roleForwards.settled(t)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1:\n%s", marks, item.EventID, rig.harness.logs.String())
	}

	back := comeBack(t, rig, a, role, message, frame.seq, true)
	heardOnceThroughHandover(t, rig, back, a, role, a+", back with the role", message, item.EventID)
	if past := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); past != 1 {
		t.Fatalf("%s's subject holds %d forwards past the withdrawn frame, want 1:\n%s", a, past, rig.harness.logs.String())
	}
	if lines := linesIn(rig.harness.logs.String(), roleWithdrawalScanBoundLine, map[string]any{"event_id": item.EventID}); len(lines) == 0 {
		t.Fatalf("no read for the mark of %s ran out its bound, want at least one: the mark lies past it:\n%s", item.EventID, rig.harness.logs.String())
	}
}

// A holder whose session record is lost while its claim of the role stands gets its message once
// when its record is back: the message's forward to A was stored and its acknowledgement lost, A's
// relay delivered the frame, and A's record was deleted with the role's claim still naming A. The
// next attempt finds A with no record and makes the forward once more, which the stream answers as
// the duplicate it is; the claim names A, so the frame is neither withdrawn nor counted delivered
// and the message stays held, pinned to A, with no mark and no keep. Once A registers again, the
// pinned forward is that duplicate once more and A's copy is the message's delivery. A receives the
// message once, and A's subject holds one copy. Before, the lane withdrew the frame while A held
// the claim and kept the message, and the kept copy's walk forwarded it past the mark to A, which
// received it a second time.
func TestAHolderWhoseRecordIsLostWhileItKeepsItsClaimReceivesTheMessageOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, role, message = "ses_claimkept_a", "claimkept", "a message whose holder keeps its claim through its record's loss"
	holder := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	var forwards atomic.Int32
	rig.unsentOf(func(item contracts.Envelope) error {
		if item.PayloadSummary == message && item.KeptAt == nil {
			forwards.Add(1)
		}
		return nil
	})
	proceed := make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() { <-proceed })

	item := rig.onLane(role, message)
	first := framesOf(crashAwaitEvents(t, holder, []string{item.EventID}, nil, "the role's holder "+a), message)
	deleteSessionRecord(t, rig, a)
	letProceed()
	waitFor(t, "the lane's forward once more to "+a+", which has no record", func() bool { return forwards.Load() >= 2 })
	rig.register(rig.mux, a, "epoch-2")
	rig.cfg().roleForwards.settled(t)
	rig.idle(rig.cfg(), role)

	if got := rig.holder(role); got != a {
		t.Fatalf("the claim of %s names %q, want %s: the row keeps it with A throughout", role, got, a)
	}
	got := append(first, framesOf(rig.throughHandover(holder, a, role), message)...)
	if len(got) != 1 {
		t.Fatalf("%s received the message %d times, want once:\n%s", a, len(got), rig.harness.logs.String())
	}
	requireOneCopyOn(t, rig, a, item.EventID, false, "the forward to "+a)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want none: A held the claim:\n%s", marks, item.EventID, rig.harness.logs.String())
	}
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 0 {
		t.Fatalf("the kept lane holds %d copies of %s, want none:\n%s", copies, item.EventID, rig.harness.logs.String())
	}
}

// A holder that claims its role back before its relay meets a frame the lane withdrew from it
// receives the message once: the frame's forward to A was stored with its acknowledgement lost, A
// handed the role back and its record was deleted, and the lane withdrew the frame and kept the
// message. A comes back, registers and claims the role before its relay reads the role's claim for
// that frame (the row holds the relay's claim read until A's claim has landed), so the relay reads
// a claim naming A. It reads the frame's withdrawal mark first, finds it, and acknowledges the
// frame with no send; the claim's walk forwards the kept copy past the mark, and A receives that
// once. Before, the relay sent a frame its claim named A for with no read of its mark, so A
// received the withdrawn frame and the walk's forward past it.
func TestAHolderThatClaimsBackBeforeItsRelayMeetsItsWithdrawnFrameReceivesTheMessageOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, role, message = "ses_relayback_a", "relayback", "a message whose withdrawn frame meets a relay that reads the claim back"
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	proceed := make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() { <-proceed })

	item := rig.onLane(role, message)
	frame := rig.awaitStored(contracts.LegacyAgentSubject(a), item.EventID, "the first forward on "+a+"'s subject")
	releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	deleteSessionRecord(t, rig, a)
	letProceed()
	rig.cfg().roleForwards.settled(t)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1:\n%s", marks, item.EventID, rig.harness.logs.String())
	}

	claimed := make(chan struct{})
	var claimedOnce sync.Once
	letRelayRead := func() { claimedOnce.Do(func() { close(claimed) }) }
	t.Cleanup(letRelayRead)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		relayClaimRead: func(r string) error {
			if r == role {
				<-claimed
			}
			return nil
		},
	})
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	rig.claim(rig.mux, a, role)
	letRelayRead()
	awaitAcked(t, rig.consumers, a, frame.seq)
	heardOnceThroughHandover(t, rig, back, a, role, a+", back with the role", message, item.EventID)
	if past := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); past != 1 {
		t.Fatalf("%s's subject holds %d forwards past the withdrawn frame, want 1:\n%s", a, past, rig.harness.logs.String())
	}
}

// A message whose forward once more at the stop meets an unknown outcome again is not kept: the
// stream stored its forward to A, a holder with no relay, and lost the acknowledgement; B claimed
// the role, which wrote B's takeover record of A, and the listener stopped. At the stop the forward
// once more to A is the duplicate it is, and its acknowledgement is lost too, so whether A's frame
// stands is still unknown: the message ends under the stop rule as stop_unknown, with no keep. B's
// takeover copies A's frame to the kept lane, so B receives the message once, and the kept lane
// holds that copy alone. Before, the lane kept the message after the unknown forward once more, and
// B received the keep's copy beside the takeover's.
func TestAMessageWhoseForwardOnceMoreAtTheStopIsUnknownIsNotKept(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_unknownstop_a", "ses_unknownstop_b", "unknownstop", "a message whose forward once more at the stop is unknown"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	forwarder := rig.cfg().roleForwards
	var lost, claimedB atomic.Int32
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.PayloadSummary != message || item.KeptAt != nil {
			return ack, nil
		}
		switch lost.Add(1) {
		case 1:
			claimedB.Store(int32(rig.claimThrough(rig.mux, b, role, "").Code))
			forwarder.stopHolding()
		case 2:
		default:
			return ack, nil
		}
		return bus.StoredAck{}, fmt.Errorf("%w: the acknowledgement was lost", bus.ErrForwardNotStored)
	})

	item := rig.onLane(role, message)
	waitFor(t, "the held message to park at the stop", func() bool {
		return countLogged(rig.harness.logs.String(), roleParkedLine, item.EventID) == 1
	})
	forwarder.keepHeldNow()
	forwarder.settled(t)
	rig.idle(rig.cfg(), role)
	rig.sweep(rig.cfg(), role)

	if code := claimedB.Load(); code != http.StatusOK {
		t.Fatalf("%s's claim of %s answered %d, want 200", b, role, code)
	}
	if got := lost.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards of the message, want 2: the first and its forward once more at the stop", got)
	}
	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	requireOneCopyOn(t, rig, a, item.EventID, false, "the forward to "+a)
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 1 {
		t.Fatalf("the kept lane holds %d copies of %s, want the take-over's alone:\n%s", copies, item.EventID, rig.harness.logs.String())
	}
	ends := linesIn(rig.harness.logs.String(), roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus {
		t.Fatalf("the stop rule's lines for %s are %v, want one naming %s:\n%s", item.EventID, ends, roleStopUnknownStatus, rig.harness.logs.String())
	}
}

// A message an earlier forward of which may be stored sends no delivery_failed when a later
// forward is refused for good: the stream stored its forward to A and A's relay delivered it, the
// acknowledgement was lost, and the listener stopped. At the stop the forward once more is refused
// under a rule every attempt meets (bus.ErrPublishDenied), which proves that forward stored
// nothing and nothing of the first: the message ends under the stop rule as stop_unknown, with
// one ERROR line, no exception and no keep. A received the message once. Before, the refusal ended
// the message as a failed forward and published delivery_failed for a message its holder had read.
func TestALaterRefusalOfAMessageWhoseEarlierForwardMayBeStoredSendsNoDeliveryFailed(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, role, message = "ses_refusedafter_a", "refusedafter", "a held message whose forward once more is refused"
	holder := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	forwarder := rig.cfg().roleForwards
	probe := exceptionProbe(t, rig.harness.client)
	var forwards atomic.Int32
	rig.unsentOf(func(item contracts.Envelope) error {
		if item.PayloadSummary != message || item.KeptAt != nil || forwards.Add(1) == 1 {
			return nil
		}
		return fmt.Errorf("%w: the grant no longer allows %s", bus.ErrPublishDenied, contracts.LegacyAgentSubject(a))
	})
	loseFirstAcknowledgementOf(rig, message, forwarder.stopHolding)

	item := rig.onLane(role, message)
	waitFor(t, "the held message to park at the stop", func() bool {
		return countLogged(rig.harness.logs.String(), roleParkedLine, item.EventID) == 1
	})
	forwarder.keepHeldNow()
	forwarder.settled(t)

	heardOnceThroughHandover(t, rig, holder, a, role, "the role's holder "+a, message, item.EventID)
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: the first and its forward once more at the stop", got)
	}
	logs := rig.harness.logs.String()
	if failed := countLogged(logs, "listener role forward failed", item.EventID); failed != 0 {
		t.Fatalf("the message ended as a failed forward %d times, want none: its first forward may be stored:\n%s", failed, logs)
	}
	assertStopRuleEnd(t, rig.harness, item, role, roleStopUnknownStatus)
	noException(t, probe)
}

// A forward that meets, as a duplicate, a frame under its id whose withdrawal the lane could not
// read stays the forward to that holder: another listener's forward of the message to A, stored
// late on A's subject under the same message id, answers this listener's forward as its
// duplicate, and the read of whether that late frame was withdrawn fails, while B claims the role.
// The message is held pinned to A with its resolution, so the next attempt is the same forward to
// A, whose duplicate's withdrawal is then read: the frame stands, and B's takeover copies it to the
// kept lane, whose walk forwards it to B. B receives the message once, and B's subject holds that
// walk's copy alone. Before, the failed read held the message with no pin, the next attempt resolved
// B and forwarded to it, and B received that forward beside the takeover's copy.
func TestADuplicateWhoseWithdrawalReadFailsStaysWithItsHolderWhenTheRoleMoves(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_unsettled_a", "ses_unsettled_b", "unsettled", "a message whose duplicate's withdrawal read fails"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	held, release, forwards := laneForwardsOf(rig, message)
	var failed atomic.Bool
	var claimedB atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		lateCopyPublish: func(r string, _ uint64) error {
			if r != role || !failed.CompareAndSwap(false, true) {
				return nil
			}
			claimedB.Store(int32(rig.claimThrough(rig.mux, b, role, "").Code))
			return errors.New("the read of the late frame's withdrawal did not answer")
		},
	})

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	subject := contracts.LegacyAgentSubject(a)
	other := roleForward{item: item, sessionID: a}
	frame := other.forwarded()
	frame.IssuedAt = time.Now().Add(-2 * time.Hour).UnixMilli()
	if err := rig.harness.client.PublishStoredAs(testwait.Context(t), subject, frame, other.msgID(subject)); err != nil {
		t.Fatalf("store another listener's late forward on %s: %v", subject, err)
	}
	release()
	rig.cfg().roleForwards.settled(t)
	rig.idle(rig.cfg(), role)
	rig.sweep(rig.cfg(), role)

	if !failed.Load() {
		t.Fatalf("the lane never read the late frame's withdrawal:\n%s", rig.harness.logs.String())
	}
	if code := claimedB.Load(); code != http.StatusOK {
		t.Fatalf("%s's claim of %s answered %d, want 200", b, role, code)
	}
	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	requireOneCopyOn(t, rig, b, item.EventID, true, "the walk's copy for "+b)
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards of the message, want 2: both to %s:\n%s", got, a, rig.harness.logs.String())
	}
}

// A forward the stream acknowledged whose withdrawal is under way when the listener stops ends
// before the drain's wait does, with no exception: the forward to the holder was stored while the
// role moved to a second session and the listener's clock passed the fence, so the lane withdraws
// its copy as a late one, and the mark's publish never answers. The stop cuts that publish, and the
// message, its copy's end unknown, holds pinned and parks for the stop's end, where its forward
// once more is judged under the stop's deadline. Before, the withdrawal took the stop's context
// off and ran each of its two publishes out to roleForwardTimeout of its own, and the message
// ended after the drain's wait had ended.
func TestAnAcknowledgedForwardWhoseWithdrawalStallsAtTheStopEndsBeforeTheDrainsWait(t *testing.T) {
	// Not parallel: the test compares the message's end with roleStopWait's 2 s wall-clock deadline.
	harness := newListenerDeliveryHarness(t)
	const role, holder, second = "stalled-withdrawal-at-the-stop", "ses_stalled_withdrawal", "ses_stalled_withdrawal_second"
	claimFor(t, harness, role, holder)
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	var forwards atomic.Int32
	marking := make(chan struct{})
	var markingOnce sync.Once
	cfg := harness.config
	cfg.now = func() time.Time { return time.Unix(0, now.Load()) }
	keep := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keepHeaders bus.Keep) (bus.StoredAck, error) {
		if strings.HasPrefix(item.DedupeKey, withdrawnFrameKeyPrefix) {
			markingOnce.Do(func() { close(marking) })
			return keepThatNeverAnswers(ctx, subject, item, msgID, keepHeaders)
		}
		return keep(ctx, subject, item, msgID, keepHeaders)
	}
	real := startRoleForward(harness.client, clock.Real())
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keepHeaders bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		wait, err := real(ctx, subject, item, msgID, timeout, keepHeaders, bound)
		if err != nil || forwards.Add(1) > 1 {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			moveRole(t, harness, role, second)
			now.Add(int64(roles.ForwardFenceAge + time.Minute))
			return ack, err
		}, nil
	}
	cfg = wireTestRoleForwarder(t, cfg)
	forwarder := cfg.roleForwards
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "stalled-withdrawal-at-the-stop")

	coreNATSDeliveryHandler(cfg)(msg)
	testwait.Receive(t, "the withdrawal mark's publish for the copy stored past its fence", marking)
	forwarder.stopHolding()
	waitEnds := forwarder.keepHeldNow()
	forwarder.settled(t)
	logs := harness.logs.String()
	ended := terminalLineTime(t, logs, item.EventID)
	if got := countLogged(logs, hourForwardLine, item.EventID) + endsOf(logs, item.EventID); got != 1 {
		t.Fatalf("the message ended %d times, want once: forwarded, kept, or the line that it was not:\n%s", got, logs)
	}
	if ended.After(waitEnds) {
		t.Fatalf("the message ended %s after the drain's wait ended, want before it:\n%s", ended.Sub(waitEnds), logs)
	}
	noException(t, probe)
}

// pinnedAfterTheDrop runs one role message whose payload is payload through a pin rig's lane: its
// first forward to the rig's first holder is stored and its acknowledgement lost, after runs, and
// the message is held pinned to that holder. It returns the message once the lane holds nothing.
func pinnedAfterTheDrop(t *testing.T, r pinRig, cfg listenerDeliveryHandlerConfig, eventID, payload string, forwards *atomic.Int32, after func()) contracts.Envelope {
	t.Helper()
	cfg.forwardRole = forwardLosingTheFirstAcknowledgement(r.harness.client, forwards, after)
	cfg = wireTestRoleForwarder(t, cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, eventID)
	item.Payload = payload
	coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	cfg.roleForwards.settled(t)
	return item
}

// A message an earlier forward of which may be stored sends no delivery_failed when the holder its
// resolution finds after that refuses its delivery mode: its forward to the first holder, which
// takes the mode, was stored with its acknowledgement lost, the first holder's record was deleted
// and the role moved to a second holder that does not take the mode. The forward once more before
// the pin drops is the duplicate it is, its copy is withdrawn, and the resolution finds the second
// holder, which beforeForward refuses: the message ends failed with its line and no exception,
// since a copy of it was stored. Before, that refusal published delivery_failed as it does for a
// message no copy of which was ever stored.
func TestAModeRefusalOfAMessageWhoseEarlierForwardMayBeStoredSendsNoDeliveryFailed(t *testing.T) {
	t.Parallel()
	const second = "ses_mode_after_second"
	r := newPinRig(t, "mode-after-store", "ses_mode_after_first")
	if err := r.harness.sessions.Put(r.first, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}}); err != nil {
		t.Fatalf("register %s with the btw mode: %v", r.first, err)
	}
	probe := exceptionProbe(t, r.harness.client)
	var forwards atomic.Int32
	item := pinnedAfterTheDrop(t, r, r.harness.config, "mode-after-store",
		`{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"btw"}}`, &forwards, func() {
			r.deleteSession(t, r.first)
			moveRole(t, r.harness, r.role, second)
		})

	logs := r.harness.logs.String()
	if refused := countLogged(logs, "listener role holder does not advertise delivery mode", item.EventID); refused != 1 {
		t.Fatalf("%d lines say the second holder does not take the mode, want 1:\n%s", refused, logs)
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: the first and the same one once more before the pin drops", got)
	}
	noException(t, probe)
}

// A message an earlier forward of which may be stored sends no delivery_failed when the keep its
// resolution makes is refused under a rule: its forward to the first holder was stored with its
// acknowledgement lost, the first holder's record was deleted and the role claimed by a session
// with no record, whose claim stands lapsed. The forward once more before the pin drops is the
// duplicate it is, its copy is withdrawn, and the resolution keeps the message for the lapsed
// claim, a keep the grant refuses (bus.ErrPublishDenied): the message ends failed with its line
// and no exception, since a copy of it was stored. Before, that refusal published delivery_failed.
func TestARefusedKeepOfAMessageWhoseEarlierForwardMayBeStoredSendsNoDeliveryFailed(t *testing.T) {
	t.Parallel()
	const lapsed = "ses_keep_refused_lapsed"
	r := newPinRig(t, "keep-refused-after-store", "ses_keep_refused_first")
	probe := exceptionProbe(t, r.harness.client)
	var forwards, refused atomic.Int32
	cfg := r.harness.config
	keep := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keepHeaders bus.Keep) (bus.StoredAck, error) {
		if strings.HasPrefix(item.DedupeKey, withdrawnFrameKeyPrefix) {
			return keep(ctx, subject, item, msgID, keepHeaders)
		}
		refused.Add(1)
		return bus.StoredAck{}, fmt.Errorf("%w: the grant no longer allows %s", bus.ErrPublishDenied, subject)
	}
	item := pinnedAfterTheDrop(t, r, cfg, "keep-refused-after-store", `{"type":"worker-queued"}`, &forwards, func() {
		r.deleteSession(t, r.first)
		if _, err := r.harness.registry.SetRole(lapsed, "test-machine", r.role, false); err != nil {
			t.Errorf("claim %s for %s, which has no record: %v", r.role, lapsed, err)
		}
	})

	logs := r.harness.logs.String()
	if failed := countLogged(logs, "listener role holder is not live", item.EventID); failed != 1 {
		t.Fatalf("%d lines say the claim's holder is not live, want 1:\n%s", failed, logs)
	}
	if got := refused.Load(); got != 1 {
		t.Fatalf("the grant refused %d keeps of the message, want 1", got)
	}
	noException(t, probe)
}

// A message an earlier forward of which may be stored, whose keep a rule refuses at the stop, ends
// under the stop rule as stop_unknown, with one ERROR line, the stop rule's, and no
// delivery_failed: its forward to the first holder was stored with its acknowledgement lost, the
// first holder's record was deleted and the role claimed by a session with no record, whose claim
// stands lapsed. The forward once more before the pin drops is the duplicate it is, its copy is
// withdrawn, and the resolution keeps the message for the lapsed claim; the listener stops as that
// keep is made, and the grant refuses it (bus.ErrPublishDenied). The refusal proves nothing of the
// copy the first forward stored, so the message is not reported lost (roleForwarder.endRefused),
// and at the stop it ends as a message the stop cannot keep does, with the refusal on its line and
// the keep's failure line at DEBUG. A lane that published the exception there would tell the
// sender that a message its holder may read is lost.
func TestARefusedKeepAtTheStopOfAMessageWhoseEarlierForwardMayBeStoredEndsUnderTheStopRule(t *testing.T) {
	t.Parallel()
	const lapsed = "ses_keep_refused_at_stop_lapsed"
	r := newPinRig(t, "keep-refused-at-the-stop", "ses_keep_refused_at_stop_first")
	probe := exceptionProbe(t, r.harness.client)
	var forwarder *roleForwarder
	var forwards, refused atomic.Int32
	var stoppedAt atomic.Int64
	cfg := r.harness.config
	keep := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keepHeaders bus.Keep) (bus.StoredAck, error) {
		if strings.HasPrefix(item.DedupeKey, withdrawnFrameKeyPrefix) {
			return keep(ctx, subject, item, msgID, keepHeaders)
		}
		refused.Add(1)
		stoppedAt.Store(int64(len(r.harness.logs.String())))
		forwarder.stopHolding()
		return bus.StoredAck{}, fmt.Errorf("%w: the grant no longer allows %s", bus.ErrPublishDenied, subject)
	}
	cfg.forwardRole = forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		r.deleteSession(t, r.first)
		if _, err := r.harness.registry.SetRole(lapsed, "test-machine", r.role, false); err != nil {
			t.Errorf("claim %s for %s, which has no record: %v", r.role, lapsed, err)
		}
	})
	cfg = wireTestRoleForwarder(t, cfg)
	forwarder = cfg.roleForwards
	item, msg := laneMessage(t, r.role, "keep-refused-at-the-stop")

	coreNATSDeliveryHandler(cfg)(msg)
	forwarder.settled(t)

	logs := r.harness.logs.String()
	if got := refused.Load(); got != 1 {
		t.Fatalf("the grant refused %d keeps of the message, want 1:\n%s", got, logs)
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: the first and the same one once more before the pin drops:\n%s", got, logs)
	}
	ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(ends) != 1 || ends[0]["level"] != "ERROR" || ends[0]["delivery_status"] != roleStopUnknownStatus || !strings.Contains(fmt.Sprint(ends[0]["error"]), bus.ErrPublishDenied.Error()) {
		t.Fatalf("the stop rule's lines for %s are %v, want one at ERROR naming %s and the grant's refusal:\n%s", item.EventID, ends, roleStopUnknownStatus, logs)
	}
	var atTheStop []string
	for line := range strings.SplitSeq(logs[stoppedAt.Load():], "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "ERROR" && record["event_id"] == item.EventID {
			atTheStop = append(atTheStop, fmt.Sprint(record["msg"]))
		}
	}
	if len(atTheStop) != 1 {
		t.Fatalf("the message logged %d ERROR lines after the stop, %q, want one, the stop rule's:\n%s", len(atTheStop), atTheStop, logs)
	}
	body := metricsBody(t, r.harness)
	if unknown, unstored := counterValue(t, body, deliveredSeries(roleStopUnknownStatus)), counterValue(t, body, deliveredSeries(roleStopUnstoredStatus)); unknown != 1 || unstored != -1 {
		t.Fatalf("the delivery outcome counter counts %s %d and %s %d (-1: never counted), want 1 and none:\n%s", roleStopUnknownStatus, unknown, roleStopUnstoredStatus, unstored, body)
	}
	if failed := countLogged(logs, "listener role holder is not live", item.EventID) + countLogged(logs, "listener role forward failed", item.EventID); failed != 0 {
		t.Fatalf("the message ended as a failure %d times beside the stop rule, want none: a copy of it may be stored:\n%s", failed, logs)
	}
	noException(t, probe)
}

// A message pinned to a holder whose session has no record while the role's claim still names it
// is held, slot and all, until that record is back, and the lane's slots count it as they count
// every held message: on a lane of one slot a message of another role, whose holder is live, waits
// for that slot, and the lane logs its one ERROR that its slots are full; once the holder
// registers again the pinned forward ends the first message forwarded, the second takes the slot,
// and the lane logs that it has room again. Neither message is kept, and no withdrawal mark is
// stored. The lane writes that room line before the message whose release wrote it counts as ended
// (roleForwarder.release), so the row reads it once the forwarder has settled; the row's log writer
// holds the line whenever it comes after that count (lineAfterItsEnd), so the other order fails the
// row every run.
func TestAMessagePinnedToAHolderWithNoRecordHoldsItsSlotUntilTheRecordIsBack(t *testing.T) {
	t.Parallel()
	r := newPinRig(t, "pinned-no-record-slot", "ses_pinned_no_record_slot")
	const other, otherRole = "ses_pinned_no_record_slot_other", "pinned-no-record-slot-other"
	claimFor(t, r.harness, otherRole, other)
	var forwards atomic.Int32
	var forwarder *roleForwarder
	read := make(chan struct{})
	logsRead := sync.OnceFunc(func() { close(read) })
	t.Cleanup(logsRead)
	cfg := r.harness.config
	cfg.logger = logging.NewWithWriter("test", lineAfterItsEnd{logs: r.harness.logs, line: []byte(roleLaneRoomLine), read: read, ended: func() bool {
		now, cancel := context.WithCancel(context.Background())
		cancel()
		return forwarder.pending.wait(now)
	}})
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		if forwards.Add(1) == 1 {
			r.deleteSession(t, r.first)
			return errors.New("nats: connection closed")
		}
		return nil
	})
	forwarder = newRoleForwarderLimited(cfg, 1)
	cleanupRoleForwarder(t, forwarder)
	cfg.roleForwards = forwarder
	handler := coreNATSDeliveryHandler(cfg)
	first, firstMsg := laneMessage(t, r.role, "pinned-no-record-slot-first")
	second, secondMsg := laneMessage(t, otherRole, "pinned-no-record-slot-second")

	handler(firstMsg)
	waitFor(t, "the first message held and its forward once more made", func() bool {
		return countLogged(r.harness.logs.String(), roleHeldLine, first.EventID) == 1 && forwards.Load() >= 2
	})
	took := make(chan struct{})
	go func() {
		defer close(took)
		handler(secondMsg)
	}()
	waitFor(t, "the lane to say its slots are full", func() bool {
		return len(linesIn(r.harness.logs.String(), roleLaneFullLine, nil)) == 1
	})
	if ended := countLogged(r.harness.logs.String(), hourForwardLine, first.EventID) + endsOf(r.harness.logs.String(), first.EventID); ended != 0 {
		t.Fatalf("the first message ended %d times while its holder had no record, want none:\n%s", ended, r.harness.logs.String())
	}
	if err := r.harness.sessions.Put(r.first, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s again: %v", r.first, err)
	}
	testwait.Receive(t, "the second message to take the slot", took)
	forwarder.settled(t)

	logs := r.harness.logs.String()
	logsRead()
	for _, item := range []contracts.Envelope{first, second} {
		if got := countLogged(logs, hourForwardLine, item.EventID); got != 1 {
			t.Fatalf("message %s was forwarded %d times, want once:\n%s", item.EventID, got, logs)
		}
		if got := endsOf(logs, item.EventID); got != 0 {
			t.Fatalf("message %s ended kept, or as not kept, %d times, want none:\n%s", item.EventID, got, logs)
		}
	}
	if room := linesIn(logs, roleLaneRoomLine, nil); len(room) != 1 {
		t.Fatalf("room lines %v, want one:\n%s", room, logs)
	}
	if marks := withdrawalMarks(t, r.streamOf(t), r.role, first.EventID); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want none: the claim named its holder:\n%s", marks, first.EventID, logs)
	}
}

// lineAfterItsEnd is a log writer that holds a write of line while ended reports that no message
// of the forwarder runs any more, until read is closed: a line a message's release writes after
// that message already counts as ended is then still unwritten when the row reads its log after
// settled, on every run rather than only when the scheduler orders it so.
type lineAfterItsEnd struct {
	logs  io.Writer
	line  []byte
	read  <-chan struct{}
	ended func() bool
}

func (w lineAfterItsEnd) Write(p []byte) (int, error) {
	if bytes.Contains(p, w.line) && w.ended() {
		<-w.read
	}
	return w.logs.Write(p)
}
