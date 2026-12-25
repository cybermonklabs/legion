package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReplayOfAWithdrawnFramePastTheMaxEndsThatFrameAndForwardsTheCurrentCopy holds a late frame's
// replay apart from the current copy: the frame's takeover copy fits and its
// withdrawal mark is confirmed, and its replay to the holder does not fit the forward's limit, in
// the band or past it without the origin header. The frame ends through the one end, and the
// current copy is forwarded whole past it.
func TestAReplayOfAWithdrawnFramePastTheMaxEndsThatFrameAndForwardsTheCurrentCopy(t *testing.T) {
	t.Parallel()
	const forwardLimit = copyEndCap / 2
	for _, in := range copyEndPastInputs {
		t.Run(in.name, func(t *testing.T) {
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
			replayBytes := func(withOrigin bool) func(contracts.Envelope) int {
				return func(item contracts.Envelope) int {
					header := natsgo.Header{natsgo.MsgIdHdr: {withdrawnForwardMsgID(handed(item).msgID(agent), seq)}}
					if withOrigin {
						originHeader(header, agent)
					}
					return copyEndBytes(header, marshalListenerEnvelope(t, late(item)))
				}
			}
			input := in.sizeTo(t, forwardLimit, listenerCopy(role, copyEndSender, "the input"), replayBytes(true), replayBytes(false))
			if taken := takenCopyBytes(t, role, seq, late(input), true, agent); taken > copyEndCap {
				t.Fatalf("UNKNOWN: the frame's takeover copy takes %d bytes, past the listener's max of %d", taken, copyEndCap)
			}
			frame := late(input)
			if got := rig.store(t, agent, frame, handed(input).msgID(agent), bus.Keep{}); got != seq {
				t.Fatalf("the late frame landed at %d, want %d", got, seq)
			}
			key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
			rig.store(t, lane, withdrawnFrame(frame, key, seq), takenFrameMsgID(key, role, seq), bus.Keep{})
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
				t.Fatalf("the walk past the withdrawn frame = %+v, %v; want the lane drained", result, err)
			}
			sent := storedEnvelopes(t, rig.harness.client, agent)
			if events := eventsOf(sent); len(sent) != 3 || sent[1].item.EventID != current.EventID || sent[1].item.Payload != "" || sent[2].item.EventID != next.EventID {
				t.Fatalf("the holder's subject holds %v, want the late frame, then the current copy whole and the next copy", events)
			}
			rig.requireDeadLetter(t, "the withdrawn frame's replay", copyEndSender, input, in.reason)
			requireNoHolderNotice(t, rig.harness.client, "the withdrawn frame's replay", agent)
		})
	}
}

func heldLetters(t *testing.T, rig *copyEndRig, sender string, always bool) *atomic.Int32 {
	t.Helper()
	proxy := testnats.StartProxy(t, rig.url)
	held := setupPublishTestClientOn(t, proxy.URL())
	withheld := proxy.Withhold(contracts.LegacyAgentSubject(sender), "")
	t.Cleanup(withheld.Release)
	attempts := &atomic.Int32{}
	cfg := rig.cfg
	publish := cfg.publishDeadLetter
	cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
		if attempts.Add(1) == 1 || always {
			short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			err := held.PublishStoredAs(short, subject, letter, msgID)
			if !always {
				withheld.Release()
			}
			if err == nil {
				return errors.New("the withheld dead letter was answered")
			}
			return err
		}
		return publish(ctx, subject, letter, msgID)
	}
	rig.cfg = wireTestRoleForwarder(t, cfg)
	return attempts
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
// dead letter whose first publish meets a timeout is tried again and stored
// once, on the kept walk and on the role lane's forward; on the role lane, whose message nothing
// redelivers, the forward's bound ends it with the unaccounted ERROR line. Two copies too large for
// one role get two letters under two keys.
func TestADeadLetterThatMeetsATimeoutIsTriedAgainAndARefusalIsFinal(t *testing.T) {
	t.Parallel()
	t.Run("the role lane's forward", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-forward"
		claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
		attempts := heldLetters(t, rig, copyEndSender, false)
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
		attempts := heldLetters(t, rig, copyEndSender, true)
		topic, input := rig.bandForward(t, role, "the input")
		rig.deliver(t, topic, input)
		if got := attempts.Load(); got < 2 {
			t.Fatalf("the dead letter was published %d times, want it tried again within the forward's bound", got)
		}
		requireUnaccounted(t, rig, "origin_too_large", "end_unsent", input)
	})
	t.Run("the kept walk", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		const role = "copy-end-policy-walk"
		kept := newCopyEndLane(t, rig, copyEndInputs[1], listenerCopy(role, copyEndSender, "the input"), bus.KeptRoleSubject(role), bus.Keep{})
		attempts := heldLetters(t, rig, copyEndSender, false)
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
}
