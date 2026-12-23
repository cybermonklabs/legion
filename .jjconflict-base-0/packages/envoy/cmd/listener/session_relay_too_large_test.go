package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayTooLargeLine is the WARN written for each replacement notice.
const relayTooLargeLine = "session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message"

// relayPausedPrefix begins the INFO line for a session that answered no frame.
const relayPausedPrefix = "session relay paused: the session answered no frame"

// An oversized relay frame becomes a notice, and only the session's answer settles it. The fake
// clock holds every receipt, pause and retry deadline until the row advances it.
func TestRelayStoredNearLimitEnvelopeDoesNotBlockFollowingFrame(t *testing.T) {
	t.Parallel()
	window := newNoticeAckWindow(t)
	rig, fake := newRelayRigOnFakeClock(t, window.configure)
	limit := int(rig.harness.client.Conn.MaxPayload())

	t.Run("a message 64 bytes under the limit is sent as a notice the session's done settles, with one WARN", func(t *testing.T) {
		const sessionID = "ses_near_limit"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		large, largeSeq := storeSized(t, rig, agent, limit-64)
		first := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{first}, noticeEventOf(t, rig, largeSeq))
		if first.seq != largeSeq {
			t.Errorf("the notice goes under a frame of stream sequence %d, want the message's own %d: the session answers it as it would the frame", first.seq, largeSeq)
		}
		for _, reply := range answerDone(first) {
			standIn.reply(first, reply)
		}
		marker := rig.noneThroughMarker(t, standIn, sessionID)
		var run *relayRun
		withHeldRelayFrame(t, rig, marker, func(held *relayFrame) { run = held.run })
		for _, reply := range answerDone(marker) {
			standIn.reply(marker, reply)
		}
		// The marker is answered after the notice, on the stand-in's connection, so it is the fence
		// that reads the notice's settlement.
		requireSettledBefore(t, rig.consumers, sessionID, largeSeq, marker.seq)
		func() {
			rig.relays.framesMu.Lock()
			defer rig.relays.framesMu.Unlock()
			for _, frame := range run.unanswered {
				if !frame.answered {
					t.Fatalf("the relay still awaits a receipt for send %d after acknowledging the marker", frame.sentSeq)
				}
			}
		}()
		// noticeAckWindow keeps automatic redelivery beyond the bounded binary's deadline.
		// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
		warnings := edgeSessionLogLines(rig.harness.logs.String(), "WARN", relayTooLargeLine, sessionID)
		if len(warnings) != 1 || warnings[0]["event_id"] != large.EventID || warnings[0]["stream_seq"] != float64(largeSeq) {
			t.Errorf("the relay wrote %+v, want one WARN %q naming event %s at stream sequence %d", warnings, relayTooLargeLine, large.EventID, largeSeq)
		}
		if n := len(edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayPausedPrefix, sessionID)); n != 0 {
			t.Errorf("the relay paused the session %d times; want none, the session having answered the notice as any frame:\n%s", n, rig.harness.logs.String())
		}
		requireTooLargePayload(t, first, large, agent, largeSeq, limit-64, int64(limit))
	})

	t.Run("a message half the limit is relayed with no WARN", func(t *testing.T) {
		const sessionID = "ses_half_limit"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		half, _ := storeSized(t, rig, agent, limit/2)
		marker, markerSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 2), half, marker)
		awaitAcked(t, rig.consumers, sessionID, markerSeq)
		if warnings := edgeSessionLogLines(rig.harness.logs.String(), "WARN", relayTooLargeLine, sessionID); len(warnings) != 0 {
			t.Fatalf("the relay wrote %+v for a message half the limit, want no WARN", warnings)
		}
	})

	t.Run("control: a session that answers no frame is paused, with one line", func(t *testing.T) {
		const sessionID = "ses_near_limit_silent"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		marker, _ := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), marker)
		expireReceiptWait(t, fake)
		fake.AwaitArmedAt(t, "the silent session's pause backoff", fake.Now().Add(relayPauseFirst))
		requireOnePause(t, rig, sessionID)
	})

	t.Run("control: a session that answers no notice leaves the message unacknowledged", func(t *testing.T) {
		const sessionID = "ses_near_limit_unanswered"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		large, largeSeq := storeSized(t, rig, agent, limit-64)
		requireFrames(t, standIn.receive(t, 1), noticeEventOf(t, rig, largeSeq))
		expireReceiptWait(t, fake)
		fake.AwaitArmedAt(t, "the unanswered notice's pause backoff", fake.Now().Add(relayPauseFirst))
		requireOnePause(t, rig, sessionID)
		// The pause has been armed, but not expired: read before it restarts at the ack floor.
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		floor := bus.AckFloor(bus.ConsumerPosition{
			AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
			OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
			NumAckPending: info.NumAckPending,
		})
		if floor >= largeSeq {
			t.Errorf("past the receipt wait of a notice the session never answered, the consumer has everything through %d acknowledged, %d awaiting an ack; want event %s at %d still awaiting the session's answer: the relay acknowledged it itself",
				floor, info.NumAckPending, large.EventID, largeSeq)
		}
	})
}
