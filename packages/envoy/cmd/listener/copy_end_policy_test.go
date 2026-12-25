package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReplayOfAWithdrawnFramePastTheMaxEndsThatFrameAndForwardsTheCurrentCopy holds a late frame's
// replay apart from the current copy: the frame's takeover copy fits and its withdrawal mark is
// confirmed, and its replay to the holder does not fit the forward's limit, in the band or past it
// without the origin header. The frame ends with no dead letter, since the current copy, the same
// message, is forwarded whole past it. Behind a second confirmed withdrawal the first replay meets
// the second frame as a duplicate, and the current copy, not that replay, is forwarded under the
// longer key. The frames left on the holder's subject are the holder's own, which its relay
// delivers: they end no copy and send no letter.
func TestAReplayOfAWithdrawnFramePastTheMaxEndsThatFrameAndForwardsTheCurrentCopy(t *testing.T) {
	t.Parallel()
	const forwardLimit = copyEndCap / 2
	for _, in := range copyEndPastInputs {
		for _, marks := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d withdrawal marks", in.name, marks), func(t *testing.T) {
				t.Parallel()
				rig := newCopyEndRig(t)
				ctx := testwait.Context(t)
				cfg := rig.cfg
				cfg.forwardRole = startRoleForward(setupPublishTestClientOn(t, rig.url, bus.WithMaxPayloadCap(forwardLimit)), clock.Real())
				rig.cfg = wireTestRoleForwarder(t, cfg)
				const role = "copy-end-replay"
				claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
				_, epoch, err := readRoleClaimHolder(ctx, rig.cfg, role)
				if err != nil {
					t.Fatal(err)
				}
				lane, agent := bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(copyEndHolder)
				handed := func(item contracts.Envelope) roleForward {
					return roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
				}
				late := func(item contracts.Envelope) contracts.Envelope {
					frame := handed(item).forwarded()
					frame.IssuedAt -= (2 * time.Hour).Milliseconds()
					return frame
				}
				seq := rig.nextSeq(t)
				replayID := func(item contracts.Envelope, withdrawals int) string {
					msgID := handed(item).msgID(agent)
					for i := range withdrawals {
						msgID = withdrawnForwardMsgID(msgID, seq+uint64(i))
					}
					return msgID
				}
				replayBytes := func(withdrawals int, withOrigin bool) func(contracts.Envelope) int {
					return func(item contracts.Envelope) int {
						header := natsgo.Header{natsgo.MsgIdHdr: {replayID(item, withdrawals)}}
						if withOrigin {
							originHeader(header, agent)
						}
						return copyEndBytes(header, marshalListenerEnvelope(t, late(item)))
					}
				}
				base := listenerCopy(role, copyEndSender, "the input")
				input := in.sizeTo(t, forwardLimit, base, replayBytes(marks, true), replayBytes(marks, false))
				frames := make([]contracts.Envelope, marks)
				for i := range marks - 1 {
					frames[i] = late(copyEndSized(t, base, forwardLimit, replayBytes(i+1, true)))
				}
				frames[marks-1] = late(input)
				key := strings.TrimPrefix(frames[0].DedupeKey, contracts.RoleForwardDedupePrefix)
				for i, frame := range frames {
					if taken := takenCopyBytes(t, role, seq+uint64(i), frame, true, agent); taken > copyEndCap {
						t.Fatalf("UNKNOWN: frame %d's takeover copy takes %d bytes, past the listener's max of %d", i, taken, copyEndCap)
					}
					if got := rig.store(t, agent, frame, replayID(base, i), bus.Keep{}); got != seq+uint64(i) {
						t.Fatalf("late frame %d landed at %d, want %d", i, got, seq+uint64(i))
					}
				}
				for i, frame := range frames {
					rig.store(t, lane, withdrawnFrame(frame, key, seq+uint64(i)), takenFrameMsgID(key, role, seq+uint64(i)), bus.Keep{})
				}
				current := input
				current.Payload = ""
				rig.store(t, lane, current, bus.KeptMsgID(bus.MsgIDKey(current).String(), role), bus.Keep{})
				next := listenerCopy(role, copyEndSender, "the next copy")
				rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), bus.Keep{})
				release, held := rig.cfg.roleKeepDrains.hold(ctx, role)
				if !held {
					t.Fatalf("take role %s's drain guard", role)
				}
				t.Cleanup(release)
				head, err := readKeptLaneHead(ctx, rig.harness.client, keptLane{role: role})
				if err != nil {
					t.Fatal(err)
				}
				if result, err := walkKeptRole(ctx, rig.cfg, keptLane{role: role}, copyEndHolder, copyEndLive, head, time.Now, reportsInline); err != nil || result.end != roleKeepLaneDrained {
					t.Fatalf("the walk past the withdrawn frames = %+v, %v; want the lane drained", result, err)
				}
				sent := storedEnvelopes(t, rig.harness.client, agent)
				if events := eventsOf(sent); len(sent) != marks+2 || sent[marks].item.EventID != current.EventID || sent[marks].item.Payload != "" || sent[marks+1].item.EventID != next.EventID {
					t.Fatalf("the holder's subject holds %v, want the %d late frames, then the current copy whole and the next copy", events, marks)
				}
				rig.requireSuperseded(t, "the withdrawn frame's replay", copyEndSender, input, in.reason)
				kept := len(storedEnvelopes(t, rig.harness.client, lane))
				relays := &sessionRelays{cfg: rig.cfg, logger: rig.cfg.logger}
				for i := range frames {
					at := seq + uint64(i)
					raw, err := rig.harness.client.JS().GetMsg(bus.Stream, at)
					if err != nil {
						t.Fatalf("read the frame at %d: %v", at, err)
					}
					msg := bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data, StreamSeq: at, Delivered: 1, StoredAt: raw.Time, SessionAcker: &countingAcker{}}
					if result := relays.takeOverFrame(ctx, copyEndHolder, msg, nil); result.handled {
						t.Fatalf("the holder's relay took over its own frame at %d: %+v, want it left for the holder", at, result)
					}
				}
				if after := len(storedEnvelopes(t, rig.harness.client, lane)); after != kept {
					t.Fatalf("the kept lane went from %d to %d copies at the holder's relay, want none added", kept, after)
				}
				if letters := sentTo(t, rig.harness.client, copyEndSender); len(letters) != 0 {
					t.Fatalf("the sender's subject holds %+v after the holder's relay read its frames, want no letter", letters)
				}
				requireNoHolderNotice(t, rig.harness.client, "the withdrawn frame's replay", agent)
			})
		}
	}
}

func heldLetters(t *testing.T, rig *copyEndRig, sender string, always bool) (*atomic.Int32, <-chan struct{}) {
	t.Helper()
	proxy := testnats.StartProxy(t, rig.url)
	held := setupPublishTestClientOn(t, proxy.URL(), bus.WithPublishAcknowledgementClock(clock.Real()))
	withheld := proxy.Withhold(contracts.LegacyAgentSubject(sender), "")
	t.Cleanup(withheld.Release)
	attempts := &atomic.Int32{}
	cfg := rig.cfg
	cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
		attempts.Add(1)
		err := held.PublishStoredAs(ctx, subject, letter, msgID)
		if !always {
			withheld.Release()
		}
		return err
	}
	rig.cfg = wireTestRoleForwarder(t, cfg)
	return attempts, withheld.Held()
}

func (r *copyEndRig) bandForward(t *testing.T, role, summary string) (string, contracts.Envelope) {
	t.Helper()
	topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(copyEndHolder)
	_, epoch, err := readRoleClaimHolder(testwait.Context(t), r.cfg, role)
	if err != nil {
		t.Fatal(err)
	}
	return topic, copyEndSized(t, listenerCopy(role, copyEndSender, summary), copyEndCap+1, func(item contracts.Envelope) int {
		handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
		return copyEndBytes(originHeader(natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}}, topic), marshalListenerEnvelope(t, handed.forwarded()))
	})
}

// TestADeadLetterThatMeetsATimeoutIsTriedAgainAndARefusalIsFinal holds the one failure policy: a
// dead letter whose first publish meets the publish's own timeout is tried again and stored
// once, on the kept walk and on the role lane's forward, whose bound leaves room for that second
// try; on the role lane, whose message nothing redelivers, the bound ends a letter that never
// stores with the unaccounted ERROR line. Two copies too large for one role get two letters under
// two keys, and so do two keeps under one key with a completed keep between them, the second
// under its own attempt's key.
func TestADeadLetterThatMeetsATimeoutIsTriedAgainAndARefusalIsFinal(t *testing.T) {
	t.Parallel()
	t.Run("the role lane's forward", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-forward"
		claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
		attempts, _ := heldLetters(t, rig, copyEndSender, false)
		topic, input := rig.bandForward(t, role, "the input")
		rig.deliver(t, topic, input)
		if got := attempts.Load(); got != 2 {
			t.Fatalf("the dead letter was published %d times, want twice: once into the timeout and once again", got)
		}
		rig.requireDeadLetter(t, "a dead letter tried again", copyEndSender, input, "origin_too_large")
	})
	t.Run("the role lane's forward past its bound", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-bound"
		claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
		attempts, _ := heldLetters(t, rig, copyEndSender, true)
		topic, input := rig.bandForward(t, role, "the input")
		rig.deliver(t, topic, input)
		if got := attempts.Load(); got < 2 {
			t.Fatalf("the dead letter was published %d times, want it tried again within the end's bound", got)
		}
		requireUnaccounted(t, rig, "origin_too_large", "end_unsent", input)
	})
	t.Run("the kept walk", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-walk"
		kept := newCopyEndLane(t, rig, copyEndInputs[1], listenerCopy(role, copyEndSender, "the input"), bus.KeptRoleSubject(role), bus.Keep{})
		attempts, _ := heldLetters(t, rig, copyEndSender, false)
		kept.rig = rig
		if first, err := kept.walk(t, time.Now); err == nil || first.end != roleKeepDrainFailed {
			t.Fatalf("the first walk = %+v, %v; want it to leave the copy whose dead letter met a timeout unsettled", first, err)
		}
		later := func() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Second) }
		if result, err := kept.walk(t, later); err != nil || result.end != roleKeepLaneDrained {
			t.Fatalf("the walk after the claim's window = %+v, %v; want the copy ended and the lane drained", result, err)
		}
		if got := attempts.Load(); got != 2 {
			t.Fatalf("the dead letter was published %d times, want twice", got)
		}
		rig.requireDeadLetter(t, "a dead letter tried again", copyEndSender, kept.input, "origin_too_large")
		if sent := storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(copyEndHolder)); len(sent) != 1 || sent[0].item.EventID != kept.next.EventID {
			t.Fatalf("the holder's subject holds %v, want the next copy alone", eventsOf(sent))
		}
	})
	t.Run("two copies too large for one role", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-two"
		claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
		topic, first := rig.bandForward(t, role, "the first input")
		_, second := rig.bandForward(t, role, "the second input")
		rig.deliver(t, topic, first)
		rig.deliver(t, topic, second)
		letters := sentTo(t, rig.harness.client, copyEndSender)
		if len(letters) != 2 || letters[0].DedupeKey == letters[1].DedupeKey ||
			letters[0].SourceEventID != first.EventID || letters[1].SourceEventID != second.EventID {
			t.Fatalf("the sender's subject holds %+v, want one letter for each copy under keys of their own", letters)
		}
	})
	t.Run("two keeps too large under one key, a completed keep between them", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-rekeyed"
		topic := contracts.RoleTopicPrefix + role
		keptBytes := func(msgID string) func(contracts.Envelope) int {
			return func(item contracts.Envelope) int {
				return copyEndBytes(originHeader(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, topic), marshalListenerEnvelope(t, item))
			}
		}
		base := listenerCopy(role, copyEndSender, "the input")
		first := bus.KeptMsgID(bus.MsgIDKey(base).String(), role)
		refused := copyEndSized(t, base, copyEndCap+1, keptBytes(first))
		if !keepRoleLaneMessage(rig.cfg, role, refused, topic, roleKeptUnclaimed, "") {
			t.Fatal("the first copy past the max was not ended")
		}
		completed := base
		completed.EventID, completed.Payload = id.New(), ""
		if !keepRoleLaneMessage(rig.cfg, role, completed, topic, roleKeptUnclaimed, "") {
			t.Fatal("the fitting copy under the same key was not kept")
		}
		awaitKeptHandoversIdle(t, &rig.cfg, role)
		kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role))
		if len(kept) != 1 || kept[0].item.EventID != completed.EventID {
			t.Fatalf("the kept lane holds %v, want the fitting copy alone", eventsOf(kept))
		}
		rekeyed := base
		rekeyed.EventID = id.New()
		rekeyed = copyEndSized(t, rekeyed, copyEndCap+1, keptBytes(first+":after:"+strconv.FormatUint(kept[0].seq, 10)))
		later := rig.cfg
		later.now = func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
		if !keepRoleLaneMessage(later, role, rekeyed, topic, roleKeptUnclaimed, "") {
			t.Fatal("the second copy past the max was not ended")
		}
		letters := sentTo(t, rig.harness.client, copyEndSender)
		if len(letters) != 2 || letters[0].DedupeKey == letters[1].DedupeKey ||
			letters[0].SourceEventID != refused.EventID || letters[1].SourceEventID != rekeyed.EventID {
			t.Fatalf("the sender's subject holds %+v, want one letter for each copy, the second under its own attempt's key", letters)
		}
	})
}

// TestALaneThatStopsWritesTheLineOfACopyWhoseLetterIsHeld holds the stop of the role lane against
// the one end's retry, under production's bounds: the dead letter of a copy too large to forward,
// or to keep where nobody holds the role, waits for an answer that never comes while the lane
// drains. The copy's ERROR line and its count are written before the drain returns, and fail to be
// where the retry outlives the stop.
func TestALaneThatStopsWritesTheLineOfACopyWhoseLetterIsHeld(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"forward", "keep"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newCopyEndRig(t)
			role := "copy-end-stop-" + path
			topic := contracts.RoleTopicPrefix + role
			var input contracts.Envelope
			if path == "forward" {
				claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
				_, input = rig.bandForward(t, role, "the input")
			} else {
				base := listenerCopy(role, copyEndSender, "the input")
				header := originHeader(natsgo.Header{natsgo.MsgIdHdr: {bus.KeptMsgID(bus.MsgIDKey(base).String(), role)}}, topic)
				input = copyEndSized(t, base, copyEndCap+1, func(item contracts.Envelope) int {
					return copyEndBytes(header, marshalListenerEnvelope(t, item))
				})
			}
			attempts, held := heldLetters(t, rig, copyEndSender, true)
			lane, _, err := bus.ConnectRoleLane([]string{rig.url}, "test-machine", coreNATSDeliveryHandler(rig.cfg))
			if err != nil {
				t.Fatalf("open the role lane: %v", err)
			}
			t.Cleanup(lane.Close)
			if err := rig.writer.Conn.Publish(topic, marshalListenerEnvelope(t, input)); err != nil {
				t.Fatalf("publish the input on %s: %v", topic, err)
			}
			testwait.Receive(t, "the first dead letter's answer to be held at the proxy", held)
			roleLane{client: lane, forwards: rig.cfg.roleForwards}.drain(rig.cfg.logger, stopLaneDrain)
			requireUnaccounted(t, rig, "origin_too_large", "end_unsent", input)
			if got := attempts.Load(); got != 1 {
				t.Fatalf("the dead letter was published %d times, want the stop to end the retry in its first attempt", got)
			}
		})
	}
}

// TestAWithdrawnFrameWhoseTakeoverCopyIsTooLargeSendsNoLetter holds a frame that fits as a forward
// and not as a takeover copy: the publish route withdrew it and forwards its message to the new
// holder, so the replaced holder's relay and the takeover pass end it with no dead letter.
func TestAWithdrawnFrameWhoseTakeoverCopyIsTooLargeSendsNoLetter(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"the relay", "the takeover pass"} {
		for _, in := range copyEndPastInputs {
			t.Run(reader+"/"+in.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				taken := newCopyEndTaken(t, in, listenerCopy("copy-end-withdrawn", copyEndSender, "the input"), true, false)
				rig, seq := taken.rig, taken.after-1
				forwarded := roleForward{item: taken.input, sessionID: copyEndPrevious, holderEpoch: 1}.forwarded()
				if withdrawn, err := withdrawLateForward(ctx, taken.cfg, taken.role, copyEndPrevious, forwarded, seq, bus.Keep{}); err != nil || !withdrawn {
					t.Fatalf("withdraw the frame at %d: %t, %v", seq, withdrawn, err)
				}
				if reader == "the relay" {
					raw, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
					if err != nil {
						t.Fatalf("read the frame at %d: %v", seq, err)
					}
					acker := &countingAcker{}
					msg := bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data, StreamSeq: seq, Delivered: 1, StoredAt: raw.Time, SessionAcker: acker}
					relays := &sessionRelays{cfg: rig.cfg, logger: rig.cfg.logger}
					if result := relays.takeOverFrame(ctx, copyEndPrevious, msg, nil); !result.handled || !result.ended || acker.acks.Load() != 1 {
						t.Fatalf("the relay's take-over of the withdrawn frame = %+v with %d acks, want it handled and acknowledged once", result, acker.acks.Load())
					}
				} else {
					taken.pass(t)
				}
				if letters := sentTo(t, rig.harness.client, copyEndSender); len(letters) != 0 {
					t.Fatalf("the sender's subject holds %+v, want no letter for a message the publish route forwards", letters)
				}
				if got := rig.count(t, `test_role_kept_copy_superseded{reason="`+in.reason+`"}`); got != 1 {
					t.Fatalf("%d superseded copies counted under %s, want the withdrawn frame's", got, in.reason)
				}
			})
		}
	}
}

// TestASupersededCopyIsReportedOnceItsMessageIsForwarded holds the superseded line's claim, that the
// holder gets the message: a walk whose forward of the current copy fails reports nothing, and the
// next walk, which forwards it, reports the late frame once.
func TestASupersededCopyIsReportedOnceItsMessageIsForwarded(t *testing.T) {
	t.Parallel()
	failing := errors.New("the current copy's forward fails")
	var fail atomic.Bool
	fail.Store(true)
	in := copyEndPastInputs[0]
	late := newCopyEndLateLane(t, in, listenerCopy("copy-end-superseded", copyEndSender, "the input"), false, func(cfg *listenerDeliveryHandlerConfig) {
		forward := cfg.forwardRole
		cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
			if fail.Load() && strings.Contains(msgID, withdrawnFrameMark) {
				return nil, failing
			}
			return forward(ctx, subject, item, msgID, timeout, keep)
		}
	})
	series := `test_role_kept_copy_superseded{reason="` + in.reason + `"}`
	if _, err := late.walk(t, time.Now); !errors.Is(err, failing) {
		t.Fatalf("the walk = %v, want the current copy's forward to fail", err)
	}
	if got := late.rig.count(t, series); got != 0 {
		t.Fatalf("%d superseded copies counted before the message was forwarded, want none", got)
	}
	fail.Store(false)
	later := func() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Second) }
	if result, err := late.walk(t, later); err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("the next walk = %+v, %v; want the lane drained", result, err)
	}
	if got := late.rig.count(t, series); got != 1 {
		t.Fatalf("%d superseded copies counted once the message was forwarded, want 1", got)
	}
}
