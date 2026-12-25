package main

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dedupe"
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
						return storedBytes(header, marshalListenerEnvelope(t, late(item)))
					}
				}
				base := listenerCopy(role, copyEndSender, "the input")
				input := in.sizeTo(t, forwardLimit, base, replayBytes(marks, true), replayBytes(marks, false))
				frames := make([]contracts.Envelope, marks)
				for i := range marks - 1 {
					frames[i] = late(sized(t, base, forwardLimit, replayBytes(i+1, true)))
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
	return topic, sized(t, listenerCopy(role, copyEndSender, summary), copyEndCap+1, func(item contracts.Envelope) int {
		handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
		return storedBytes(originHeader(natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}}, topic), marshalListenerEnvelope(t, handed.forwarded()))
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
				return storedBytes(originHeader(natsgo.Header{natsgo.MsgIdHdr: {msgID}}, topic), marshalListenerEnvelope(t, item))
			}
		}
		base := listenerCopy(role, copyEndSender, "the input")
		first := bus.KeptMsgID(bus.MsgIDKey(base).String(), role)
		refused := sized(t, base, copyEndCap+1, keptBytes(first))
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
		rekeyed = sized(t, rekeyed, copyEndCap+1, keptBytes(first+":after:"+strconv.FormatUint(kept[0].seq, 10)))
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
// drains, also where the lane's own connection is lost, whose drain returns at once. The copy's ERROR
// line and its count are written before the stop goes on, and fail to be where the retry outlives it.
func TestALaneThatStopsWritesTheLineOfACopyWhoseLetterIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path string
		lost bool
	}{{path: "forward"}, {path: "keep"}, {path: "forward", lost: true}, {path: "keep", lost: true}} {
		path := row.path
		t.Run(fmt.Sprintf("%s, the lane's connection lost %t", path, row.lost), func(t *testing.T) {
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
				input = sized(t, base, copyEndCap+1, func(item contracts.Envelope) int {
					return storedBytes(header, marshalListenerEnvelope(t, item))
				})
			}
			attempts, held := heldLetters(t, rig, copyEndSender, true)
			proxy := testnats.StartProxy(t, rig.url)
			lane, _, err := bus.ConnectRoleLane([]string{proxy.URL()}, "test-machine", coreNATSDeliveryHandler(rig.cfg))
			if err != nil {
				t.Fatalf("open the role lane: %v", err)
			}
			t.Cleanup(lane.Close)
			if err := rig.writer.Conn.Publish(topic, marshalListenerEnvelope(t, input)); err != nil {
				t.Fatalf("publish the input on %s: %v", topic, err)
			}
			testwait.Receive(t, "the first dead letter's answer to be held at the proxy", held)
			if row.lost {
				proxy.Cut()
				testwait.Eventually(t, "the role lane's connection to be reconnecting", lane.Conn.IsReconnecting)
			}
			roleLane{client: lane, forwards: rig.cfg.roleForwards}.drain(rig.cfg.logger, stopLaneDrain)
			requireUnaccounted(t, rig, "origin_too_large", "end_unsent", input)
			if got := attempts.Load(); got != 1 {
				t.Fatalf("the dead letter was published %d times, want the stop to end the retry in its first attempt", got)
			}
		})
	}
}

// TestWhatATakenIDHoldsDecidesTheLetterOfAFrameTooLargeToCopy holds a frame that fits as a forward and
// not as a takeover copy, met by the replaced holder's relay or by the takeover pass, once something
// holds its taken id: the publish route's withdrawal mark, whose route forwards the message to the
// new holder, also behind more kept copies than one read of the lane takes, or the full copy that an
// earlier listener kept. Neither sends the sender a dead letter.
func TestWhatATakenIDHoldsDecidesTheLetterOfAFrameTooLargeToCopy(t *testing.T) {
	t.Parallel()
	in := copyEndPastInputs[0]
	for _, reader := range []string{"the relay", "the takeover pass"} {
		for _, row := range []struct {
			name   string
			behind int
			copied bool
		}{{name: "a withdrawal mark"}, {name: "a withdrawal mark behind 201 kept copies", behind: 201}, {name: "a full copy of an earlier listener", copied: true}} {
			t.Run(reader+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				taken := newCopyEndTaken(t, in, listenerCopy("copy-end-withdrawn", copyEndSender, "the input"), true, false)
				rig, seq := taken.rig, taken.after-1
				taken.cfg.keptScanMax = roleKeepScanMax
				forwarded := roleForward{item: taken.input, sessionID: copyEndPrevious, holderEpoch: 1}.forwarded()
				for i := range row.behind {
					ahead := listenerCopy(taken.role, copyEndSender, fmt.Sprintf("a kept copy ahead, %d", i))
					rig.store(t, bus.KeptRoleSubject(taken.role), ahead, bus.KeptMsgID(bus.MsgIDKey(ahead).String(), taken.role), bus.Keep{})
				}
				if row.copied {
					storeEarlierTakenCopy(t, rig, taken.role, seq, forwarded)
				} else if withdrawn, err := withdrawLateForward(testwait.Context(t), taken.cfg, taken.role, copyEndPrevious, forwarded, seq, bus.Keep{}); err != nil || !withdrawn {
					t.Fatalf("withdraw the frame at %d: %t, %v", seq, withdrawn, err)
				}
				taken.read(t, reader)
				if letters := sentTo(t, rig.harness.client, copyEndSender); len(letters) != 0 {
					t.Fatalf("the sender's subject holds %+v, want no letter for a message that %s carries", letters, row.name)
				}
			})
		}
	}
}

func storeEarlierTakenCopy(t *testing.T, rig *copyEndRig, role string, seq uint64, frame contracts.Envelope) contracts.Envelope {
	t.Helper()
	key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
	copied := frame
	copied.DedupeKey, copied.HolderEpoch, copied.Payload = takenFrameDedupeKey(key, seq), nil, ""
	rig.store(t, bus.KeptRoleSubject(role), copied, takenFrameMsgID(key, role, seq), bus.Keep{})
	return copied
}

func TestAFittingTakeoverCopyDoesNotAcknowledgeAnUnletteredEnd(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"the relay", "the takeover pass"} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			taken, _ := newFittingTakenDuplicate(t, takenHeldByEnd)
			requireTakenDuplicateHeld(t, taken, reader, nil)
		})
	}
}

func TestAFittingTakeoverCopyPreservesAFullCopyOrWithdrawal(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"the relay", "the takeover pass"} {
		for _, row := range []struct {
			name    string
			holding takenHolding
		}{{name: "a full copy", holding: takenHeldByCopy}, {name: "a withdrawal mark", holding: takenHeldByWithdrawal}} {
			t.Run(reader+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				taken, original := newFittingTakenDuplicate(t, row.holding)
				taken.read(t, reader)
				kept := storedEnvelopes(t, taken.rig.harness.client, bus.KeptRoleSubject(taken.role))
				if copiesOf(kept, taken.input.EventID) != 1 {
					t.Fatalf("the kept lane holds %v, want the duplicate's original record once", eventsOf(kept))
				}
				for _, stored := range kept {
					if stored.item.EventID == taken.input.EventID &&
						(stored.item.DedupeKey != original.DedupeKey || stored.item.Payload != original.Payload || stored.item.PayloadSummary != original.PayloadSummary) {
						t.Fatal("the duplicate's original copy or withdrawal mark was changed")
					}
				}
				if letters := sentTo(t, taken.rig.harness.client, copyEndSender); len(letters) != 0 {
					t.Fatalf("the sender's subject holds %+v, want no dead letter for a confirmed copy or withdrawal", letters)
				}
			})
		}
	}
}

func TestAFittingTakeoverCopyHoldsWhenItsDuplicateCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"the relay", "the takeover pass"} {
		for _, row := range []struct {
			name    string
			holding takenHolding
		}{{name: "a full copy", holding: takenHeldByCopy}, {name: "a withdrawal mark", holding: takenHeldByWithdrawal}, {name: "an ended mark", holding: takenHeldByEnd}} {
			t.Run(reader+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				taken, _ := newFittingTakenDuplicate(t, row.holding)
				unread := errors.New("the stream did not answer the duplicate's read")
				setTakeoverFaults(t, taken.cfg, takeoverFaultSet{lateMarkRead: func(string, uint64) error {
					return unread
				}})
				requireTakenDuplicateHeld(t, taken, reader, unread)
			})
		}
	}
}

func newFittingTakenDuplicate(t *testing.T, holding takenHolding) (copyEndTaken, contracts.Envelope) {
	t.Helper()
	taken := newCopyEndTaken(t, copyEndInputs[0], listenerCopy("copy-end-fitting", copyEndSender, "the input"), false, false)
	seq := taken.after - 1
	raw, err := taken.rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the frame at %d: %v", seq, err)
	}
	forwarded := roleForward{item: taken.input, sessionID: copyEndPrevious, holderEpoch: 1}.forwarded()
	copy := takenCopyEnding(taken.role, forwarded, seq, raw.Time, bus.KeepOf(raw.Subject, raw.Header))
	original := copy.item
	if holding != takenHeldByCopy {
		original = takenFrameMark(original, holding)
	}
	stored := taken.rig.store(t, bus.KeptRoleSubject(taken.role), original, copy.id.msgID, copy.id.keep)
	ack, err := storeTakenCopy(testwait.Context(t), taken.cfg, taken.role, copy.item, copy.id.msgID, copy.id.keep)
	if err != nil || !ack.Duplicate || ack.Sequence != stored {
		t.Fatalf("the fitting full copy = %+v, %v; want a successful duplicate of the record at %d", ack, err, stored)
	}
	return taken, original
}

func requireTakenDuplicateHeld(t *testing.T, taken copyEndTaken, reader string, wantErr error) {
	t.Helper()
	ctx := testwait.Context(t)
	seq := taken.after - 1
	if reader == "the relay" {
		if result, acks := taken.takeOver(t); !result.handled || result.ended || result.nakUntil.IsZero() || acks != 0 {
			t.Fatalf("the relay = %+v with %d acks, want the frame given back without acknowledgement", result, acks)
		}
	} else {
		records, err := taken.rig.harness.client.TakeoverRecords(ctx, taken.role)
		if err != nil || len(records) != 1 {
			t.Fatalf("read the record of %s: %v, %v", taken.role, records, err)
		}
		result, err := runTakeoverPass(ctx, taken.cfg, records[0])
		if err == nil || (wantErr != nil && !errors.Is(err, wantErr)) || result.done || result.record.Record.Next != seq || result.record.Record.Finished {
			t.Fatalf("the pass = %+v, done %t, %v; want failure at frame %d without advancing or finishing", result.record.Record, result.done, err, seq)
		}
		records, err = taken.rig.harness.client.TakeoverRecords(ctx, taken.role)
		if err != nil || len(records) != 1 || records[0].Record.Next != seq || records[0].Record.Finished {
			t.Fatalf("the stored takeover record = %v, %v; want the unfinished cursor held at %d", records, err, seq)
		}
	}
	if kept := storedEnvelopes(t, taken.rig.harness.client, bus.KeptRoleSubject(taken.role)); len(kept) != 1 || kept[0].item.EventID != taken.input.EventID {
		t.Fatalf("the kept lane holds %v, want the original duplicate alone and no copy of the next frame", eventsOf(kept))
	}
	if letters := sentTo(t, taken.rig.harness.client, copyEndSender); len(letters) != 0 {
		t.Fatalf("the sender's subject holds %+v, want no letter without a known end reason", letters)
	}
}

// TestAFrameEndedBeforeItsWithdrawalIsNotForwarded holds the store under a frame's taken id as the
// one decision of a frame that fits as a forward and not as a takeover copy: the replaced holder's
// relay, or the takeover pass, ends the frame after the publish route has read the claim and before
// it stores its withdrawal mark. The sender has the frame's one dead letter, so the withdrawal answers
// that the frame was not withdrawn, and a retry and the kept walk forward nothing past it. The ended
// mark keeps the key and the message id by which a listener of an earlier release skips a withdrawal.
func TestAFrameEndedBeforeItsWithdrawalIsNotForwarded(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"the relay", "the takeover pass"} {
		for _, in := range copyEndPastInputs {
			t.Run(reader+"/"+in.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				taken := newCopyEndTaken(t, in, listenerCopy("copy-end-ended", copyEndSender, "the input"), true, false)
				rig, seq := taken.rig, taken.after-1
				setTakeoverFaults(t, taken.cfg, takeoverFaultSet{beforeWithdraw: func(string, uint64) {
					taken.read(t, reader)
				}})
				forwarded := roleForward{item: taken.input, sessionID: copyEndPrevious, holderEpoch: 1}.forwarded()
				withdrawn, err := withdrawLateForward(ctx, taken.cfg, taken.role, copyEndPrevious, forwarded, seq, bus.Keep{})
				if err != nil || withdrawn {
					t.Fatalf("the withdrawal of a frame its reader ended = %t, %v; want it not withdrawn, since its sender has a dead letter", withdrawn, err)
				}
				rig.requireDeadLetter(t, "the ended frame", copyEndSender, taken.input, in.reason)

				key := strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix)
				msgID := takenFrameMsgID(key, taken.role, seq)
				var marks []storedEnvelope
				for _, stored := range storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(taken.role)) {
					if stored.item.EventID == taken.input.EventID {
						marks = append(marks, stored)
					}
				}
				if len(marks) != 1 || marks[0].item.DedupeKey != "withdrawn."+takenFrameDedupeKey(key, seq) {
					t.Fatalf("the kept lane holds %+v for the frame, want one mark under the key an earlier release skips, withdrawn.%s", marks, takenFrameDedupeKey(key, seq))
				}
				if raw, err := rig.harness.client.JS().GetMsg(bus.Stream, marks[0].seq); err != nil || raw.Header.Get(natsgo.MsgIdHdr) != msgID {
					t.Fatalf("the mark is stored under %v (%v), want the taken copy's id %s", raw, err, msgID)
				}

				late := forwarded
				late.IssuedAt -= (2 * time.Hour).Milliseconds()
				var superseded supersededCopies
				standing, err := lateFrameWithdrawn(ctx, taken.cfg, takenCopyEnding(taken.role, late, seq, time.Now(), bus.Keep{Origin: contracts.LegacyAgentSubject(copyEndPrevious)}), time.Now(), taken.role, &superseded)
				if err != nil || standing != frameStands || len(superseded) != 0 {
					t.Fatalf("a retry past the ended frame = %d, %v with %d superseded copies; want the frame to stand and nothing forwarded past it", standing, err, len(superseded))
				}
				if letters := sentTo(t, rig.harness.client, copyEndSender); len(letters) != 1 {
					t.Fatalf("the sender's subject holds %d dead letters after the withdrawal and the retry, want one", len(letters))
				}
			})
		}
	}
}

// TestAReaderThatStopsAtItsLetterLeavesTheNextOneToSendIt holds the ended mark apart from the letter
// it promises: a relay or a takeover pass that stops before its dead letter is stored, or before the
// letter's acknowledgement arrives, has stored the mark, and the next pass meets the mark as a
// duplicate and sends the letter under the same message id, so the sender has one.
func TestAReaderThatStopsAtItsLetterLeavesTheNextOneToSendIt(t *testing.T) {
	t.Parallel()
	in := copyEndPastInputs[0]
	for _, reader := range []string{"the relay", "the takeover pass"} {
		for _, row := range []struct {
			name   string
			stored int
		}{{name: "before the letter is stored"}, {name: "before its acknowledgement arrives", stored: 1}} {
			t.Run(reader+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				taken := newCopyEndTaken(t, in, listenerCopy("copy-end-unlettered", copyEndSender, "the input"), true, false)
				failing := errors.New("the dead letter's publish got no answer")
				interrupted := taken
				publish := taken.cfg.publishDeadLetter
				interrupted.cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
					if row.stored == 0 {
						return failing
					}
					return cmp.Or(publish(ctx, subject, letter, msgID), failing)
				}
				if reader == "the relay" {
					if result, acks := interrupted.takeOver(t); result.ended || acks != 0 {
						t.Fatalf("the interrupted relay = %+v with %d acks, want the frame given back", result, acks)
					}
				} else {
					records, err := taken.rig.harness.client.TakeoverRecords(ctx, taken.role)
					if err != nil || len(records) != 1 {
						t.Fatalf("read the record of %s: %v, %v", taken.role, records, err)
					}
					if _, err := runTakeoverPass(ctx, interrupted.cfg, records[0]); !errors.Is(err, failing) {
						t.Fatalf("the interrupted pass = %v, want its dead letter's failure", err)
					}
				}
				if letters := sentTo(t, taken.rig.harness.client, copyEndSender); len(letters) != row.stored {
					t.Fatalf("the sender's subject holds %+v before the next pass, want %d", letters, row.stored)
				}
				taken.pass(t)
				taken.rig.requireDeadLetter(t, "the next pass", copyEndSender, taken.input, in.reason)
			})
		}
	}
}

// TestALetterForATakenCopySaysThatItsFirstHolderMayHaveIt holds the words of the letter for a frame
// that the takeover pass ends: the first holder takes the role back before its relay reads the frame,
// and that relay leaves the frame to be delivered, so the letter does not say that no holder has the
// message.
func TestALetterForATakenCopySaysThatItsFirstHolderMayHaveIt(t *testing.T) {
	t.Parallel()
	for _, in := range copyEndPastInputs {
		t.Run(in.name, func(t *testing.T) {
			t.Parallel()
			taken := newCopyEndTaken(t, in, listenerCopy("copy-end-back", copyEndSender, "the input"), true, false)
			taken.pass(t)
			if _, _, err := taken.rig.harness.registry.SetRole(copyEndPrevious, taken.cfg.machineID, taken.role, false); err != nil {
				t.Fatalf("the first holder takes %s back: %v", taken.role, err)
			}
			if result, acks := taken.takeOver(t); result.handled || acks != 0 {
				t.Fatalf("the first holder's relay = %+v with %d acks, want the frame left to be delivered", result, acks)
			}
			taken.rig.requireTakenEnd(t, "the pass", copyEndSender, taken.input, in)
		})
	}
}

// TestAMarkIsReadUnderEachKeyAsItsHeaderHoldsIt holds the ended and the withdrawal mark of a message
// whose dedupe key nats.go writes otherwise into the Nats-Msg-Id header, without its leading ASCII
// white space and with a space for each CR and LF, or as it is: each is read back as the mark it is.
// The kept walk sends it neither to a new holder nor to the holder whose subject the frame is on, and
// the copy behind it arrives.
func TestAMarkIsReadUnderEachKeyAsItsHeaderHoldsIt(t *testing.T) {
	t.Parallel()
	for _, key := range []struct{ name, text string }{
		{"leading white space", " \t\r\na key"},
		{"line breaks", "a\nkey\r\nof three lines\n"},
		{"white space and a line break around the publish route's prefix", " " + bus.PublishDedupePrefix + "a\nkey"},
		{"white space that the header keeps", "\u00a0a key "},
	} {
		for _, mark := range []struct {
			name    string
			holding takenHolding
		}{{"an ended mark", takenHeldByEnd}, {"a withdrawal mark", takenHeldByWithdrawal}} {
			t.Run(key.name+"/"+mark.name+"/a new holder", func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				input := listenerCopy("copy-end-trimmed", copyEndSender, "the input")
				input.DedupeKey = key.text
				taken := newCopyEndTaken(t, copyEndPastInputs[0], input, true, false)
				if mark.holding == takenHeldByWithdrawal {
					forwarded := roleForward{item: taken.input, sessionID: copyEndPrevious, holderEpoch: 1}.forwarded()
					if withdrawn, err := withdrawLateForward(ctx, taken.cfg, taken.role, copyEndPrevious, forwarded, taken.after-1, bus.Keep{}); err != nil || !withdrawn {
						t.Fatalf("withdraw the frame: %t, %v", withdrawn, err)
					}
				}
				taken.pass(t)
				claimRoleWith(t, taken.rig.harness, copyEndHolder, taken.role, copyEndLive)
				if err := drainKeptRole(ctx, taken.cfg, taken.role, time.Now); err != nil {
					t.Fatalf("walk %s's kept lane: %v", taken.role, err)
				}
				sent := storedEnvelopes(t, taken.rig.harness.client, contracts.LegacyAgentSubject(copyEndHolder))
				if marks, next := copiesOf(sent, taken.input.EventID), copiesOf(sent, taken.nextEvent); marks != 0 || next != 1 {
					t.Fatalf("the walk sent the holder %d copies under the mark's event and %d of the copy behind it, want 0 and 1", marks, next)
				}
				stored := storedEnvelopes(t, taken.rig.harness.client, bus.KeptRoleSubject(taken.role))[0]
				if holding, err := takenHoldingAt(ctx, taken.cfg, taken.role, stored.seq); err != nil || holding != mark.holding {
					t.Fatalf("the kept lane's %+v is read as %d, %v; want %s", stored.item, holding, err, mark.name)
				}
			})
			t.Run(key.name+"/"+mark.name+"/the frame's own holder", func(t *testing.T) {
				t.Parallel()
				input := listenerCopy("copy-end-trimmed-own", copyEndSender, "the input")
				input.DedupeKey = key.text
				late := newCopyEndLateLane(t, copyEndPastInputs[0], input, false, nil)
				agent := contracts.LegacyAgentSubject(copyEndHolder)
				storeTakenMark(t, late, storedEnvelopes(t, late.rig.harness.client, agent)[0], mark.holding)
				behind := listenerCopy(late.lane.role, copyEndSender, "the copy behind the mark")
				late.rig.store(t, bus.KeptRoleSubject(late.lane.role), behind, bus.KeptMsgID(bus.MsgIDKey(behind).String(), late.lane.role), bus.Keep{})
				if result, err := late.walk(t, time.Now); err != nil || result.end != roleKeepLaneDrained {
					t.Fatalf("the walk = %+v, %v; want the lane drained past the mark", result, err)
				}
				sent, marks := storedEnvelopes(t, late.rig.harness.client, agent), 0
				for _, stored := range sent {
					if stored.item.EventID == late.input.EventID && stored.item.PayloadSummary == "" {
						marks++
					}
				}
				if arrived := copiesOf(sent, behind.EventID); marks != 0 || arrived != 1 {
					t.Fatalf("the walk sent the holder %d marks and %d of the copy behind them, want 0 and 1", marks, arrived)
				}
			})
		}
	}
}

// TestAKeyThatItsHeaderKeepsMintsWhatAnEarlierListenerMints holds the minted key of a message's
// seventh frame to the one that a listener of an earlier release writes, for each key that the
// Nats-Msg-Id header holds as it is: in a rolling release either listener reads the other's marks.
func TestAKeyThatItsHeaderKeepsMintsWhatAnEarlierListenerMints(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, key, minted string }{
		{"an ordinary key", "an-ordinary-key", "agent.takeover.8aad4842b3d1aea9c6c03c2619146be4"},
		{"the publish route's key", "publish.a-key", "publish.51b066438ebad976b7e8711c6625aae4"},
		{"a trailing space", "a key ", "agent.takeover.24463d51bec07c324427eea231a0ae61"},
		{"a leading no-break space", "\u00a0a key", "agent.takeover.ec934832b4b86c2b6fe0944d5264cce0"},
	} {
		if got := takenFrameDedupeKey(row.key, 7); got != row.minted {
			t.Errorf("%s mints %s, want %s", row.name, got, row.minted)
		}
	}
}

// TestAWithdrawalWhoseMarkCannotBeReadIsAnError holds a withdrawal mark that meets something under
// the taken id: where the read of what holds the id fails, the frame is not answered as withdrawn,
// since an ended mark there says that the sender has a dead letter.
func TestAWithdrawalWhoseMarkCannotBeReadIsAnError(t *testing.T) {
	t.Parallel()
	taken := newCopyEndTaken(t, copyEndPastInputs[0], listenerCopy("copy-end-unread", copyEndSender, "the input"), true, false)
	taken.pass(t)
	unread := errors.New("the stream did not answer the read")
	var reads atomic.Int32
	setTakeoverFaults(t, taken.cfg, takeoverFaultSet{lateMarkRead: func(string, uint64) error {
		reads.Add(1)
		return unread
	}})
	forwarded := roleForward{item: taken.input, sessionID: copyEndPrevious, holderEpoch: 1}.forwarded()
	withdrawn, err := withdrawLateForward(testwait.Context(t), taken.cfg, taken.role, copyEndPrevious, forwarded, taken.after-1, bus.Keep{})
	if withdrawn || !errors.Is(err, unread) || reads.Load() == 0 {
		t.Fatalf("the withdrawal = %t, %v after %d reads; want the read's error and no withdrawal", withdrawn, err, reads.Load())
	}
}

// TestAWalkKeepsItsCopyWhereTheLateFramesMarkDoesNotFit holds the size refusal of a late frame's mark
// apart from the walk's own copy: that copy fits, so the walk ends nothing and leaves it to the next.
func TestAWalkKeepsItsCopyWhereTheLateFramesMarkDoesNotFit(t *testing.T) {
	t.Parallel()
	late := newCopyEndLateLane(t, copyEndPastInputs[0], listenerCopy("copy-end-unmarked", copyEndSender, "the input"), false, func(cfg *listenerDeliveryHandlerConfig) {
		cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
			return bus.StoredAck{}, &bus.MessageTooLargeError{Size: copyEndCap + 1, MaxPayload: copyEndCap}
		}
	})
	if result, err := late.walk(t, time.Now); err == nil || result.end != roleKeepDrainFailed {
		t.Fatalf("the walk = %+v, %v; want it failed at the frame it could not mark", result, err)
	}
	if letters := sentTo(t, late.rig.harness.client, copyEndSender); len(letters) != 0 {
		t.Fatalf("the sender's subject holds %+v, want no letter for a copy that fits", letters)
	}
}

// TestWhatATakenIDHoldsDecidesWhatTheWalkForwardsPastAFrame holds the kept walk's meeting with a late
// frame too large to copy: it forwards its own copy past the frame where nothing or a withdrawal mark
// holds the taken id, and counts the frame superseded; it forwards nothing past it where the full copy
// of an earlier listener carries the message, or where an ended mark says that the sender got a letter.
// The walk forwards no mark to the holder, since it skips the key that both marks have.
func TestWhatATakenIDHoldsDecidesWhatTheWalkForwardsPastAFrame(t *testing.T) {
	t.Parallel()
	in := copyEndPastInputs[0]
	for _, row := range []struct {
		name          string
		past, carried int
		hold          func(t *testing.T, late copyEndLateLane, frame storedEnvelope)
	}{
		{name: "nothing", past: 1},
		{name: "a withdrawal mark", past: 1, hold: func(t *testing.T, late copyEndLateLane, frame storedEnvelope) {
			storeTakenMark(t, late, frame, takenHeldByWithdrawal)
		}},
		{name: "a full copy of an earlier listener", carried: 1, hold: func(t *testing.T, late copyEndLateLane, frame storedEnvelope) {
			storeEarlierTakenCopy(t, late.rig, late.lane.role, frame.seq, frame.item)
		}},
		{name: "an ended mark", hold: func(t *testing.T, late copyEndLateLane, frame storedEnvelope) {
			storeTakenMark(t, late, frame, takenHeldByEnd)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			late := newCopyEndLateLane(t, in, listenerCopy("copy-end-met", copyEndSender, "the input"), false, nil)
			agent := contracts.LegacyAgentSubject(copyEndHolder)
			if row.hold != nil {
				row.hold(t, late, storedEnvelopes(t, late.rig.harness.client, agent)[0])
			}
			if result, err := late.walk(t, time.Now); err != nil || result.end != roleKeepLaneDrained {
				t.Fatalf("the walk = %+v, %v; want the lane drained", result, err)
			}
			past, next := 0, 0
			sent := storedEnvelopes(t, late.rig.harness.client, agent)
			for _, stored := range sent {
				raw, err := late.rig.harness.client.JS().GetMsg(bus.Stream, stored.seq)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(raw.Header.Get(natsgo.MsgIdHdr), withdrawnFrameMark) {
					past++
				}
				if stored.item.EventID == late.next.EventID {
					next++
				}
			}
			if past != row.past || next != 1 {
				t.Fatalf("the holder's subject holds %d forwards past the frame and %d of the next copy, want %d and 1", past, next, row.past)
			}
			if want := 2 + row.past + row.carried; len(sent) != want {
				t.Fatalf("the holder's subject holds %d messages, %v, want %d: no mark is forwarded to the holder", len(sent), eventsOf(sent), want)
			}
			if got := late.rig.count(t, `test_role_kept_copy_superseded{reason="`+in.reason+`"}`); got != int64(row.past) {
				t.Fatalf("%d superseded copies counted, want %d", got, row.past)
			}
			if holding, err := takenHoldingAt(testwait.Context(t), late.rig.cfg, late.lane.role, late.takenSequence(t)); err != nil || (holding == takenHeldByWithdrawal) != (row.past == 1) {
				t.Fatalf("the taken id holds %d (%v) after the walk, want a withdrawal mark exactly where the walk went past the frame", holding, err)
			}
		})
	}
}

func (l copyEndLateLane) takenSequence(t *testing.T) uint64 {
	t.Helper()
	frame := storedEnvelopes(t, l.rig.harness.client, contracts.LegacyAgentSubject(copyEndHolder))[0]
	msgID := takenFrameMsgID(strings.TrimPrefix(frame.item.DedupeKey, contracts.RoleForwardDedupePrefix), l.lane.role, frame.seq)
	for _, stored := range storedEnvelopes(t, l.rig.harness.client, bus.KeptRoleSubject(l.lane.role)) {
		raw, err := l.rig.harness.client.JS().GetMsg(bus.Stream, stored.seq)
		if err != nil {
			t.Fatal(err)
		}
		if raw.Header.Get(natsgo.MsgIdHdr) == msgID {
			return stored.seq
		}
	}
	t.Fatalf("nothing on %s's kept lane holds the taken id %s", l.lane.role, msgID)
	return 0
}

func storeTakenMark(t *testing.T, late copyEndLateLane, frame storedEnvelope, holding takenHolding) {
	t.Helper()
	taken := takenCopyEnding(late.lane.role, frame.item, frame.seq, frame.at, bus.Keep{Origin: contracts.LegacyAgentSubject(copyEndHolder)})
	late.rig.store(t, bus.KeptRoleSubject(late.lane.role), takenFrameMark(taken.item, holding), taken.id.msgID, taken.id.keep)
}

// TestASupersededCopyIsReportedOnceItsMessageIsForwarded holds the superseded line's claim, that the
// current copy carries the message: a walk whose forward of the current copy fails, or whose cursor
// write loses to another listener's, reports nothing, and the next walk, which settles the copy, that
// other listener's in the second case, reports the late frame once.
func TestASupersededCopyIsReportedOnceItsMessageIsForwarded(t *testing.T) {
	t.Parallel()
	failing := errors.New("the current copy's forward fails")
	in := copyEndPastInputs[0]
	for _, row := range []struct {
		name string
		lost bool
	}{{name: "its forward fails"}, {name: "its cursor write loses", lost: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var fail atomic.Bool
			fail.Store(true)
			var late copyEndLateLane
			late = newCopyEndLateLane(t, in, listenerCopy("copy-end-superseded", copyEndSender, "the input"), false, func(cfg *listenerDeliveryHandlerConfig) {
				forward := cfg.forwardRole
				cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
					if fail.Load() && strings.Contains(msgID, withdrawnFrameMark) {
						if !row.lost {
							return nil, failing
						}
						head, err := readKeptLaneHead(ctx, late.rig.harness.client, late.lane)
						if err != nil {
							return nil, err
						}
						writeCursorOn(t, late.rig.harness.client, late.lane, head.cursor, head.cursorSeq)
					}
					return forward(ctx, subject, item, msgID, timeout, keep)
				}
			})
			series := `test_role_kept_copy_superseded{reason="` + in.reason + `"}`
			if result, err := late.walk(t, time.Now); !row.lost && !errors.Is(err, failing) || row.lost && result.end == roleKeepLaneDrained {
				t.Fatalf("the walk = %+v, %v; want the current copy unsettled", result, err)
			}
			if got := late.rig.count(t, series); got != 0 {
				t.Fatalf("%d superseded copies counted before the current copy was settled, want none", got)
			}
			fail.Store(false)
			if row.lost {
				late.rig.cfg.attemptCache, late.rig.cfg.dedupeCache = dedupe.New[bus.MsgKey](time.Minute), dedupe.New[bus.MsgKey](time.Minute)
			}
			later := func() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Second) }
			if result, err := late.walk(t, later); err != nil || result.end != roleKeepLaneDrained {
				t.Fatalf("the next walk = %+v, %v; want the lane drained", result, err)
			}
			if got := late.rig.count(t, series); got != 1 {
				t.Fatalf("%d superseded copies counted once the current copy was settled, want 1", got)
			}
		})
	}
}
