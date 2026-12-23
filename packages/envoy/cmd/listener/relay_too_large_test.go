package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// sendTextOfSize is the message text whose send to sessionID, under no idempotency key and no
// source session, makes the envelope the route builds (contracts.AgentSendEnvelope) encode to
// exactly size bytes (bandText).
func sendTextOfSize(t *testing.T, sessionID string, size int) string {
	t.Helper()
	return bandText(t, func(text string) int {
		item := contracts.AgentSendEnvelope(sessionID, "", listenerMessage(listenerwire.MessageBody{Source: "agent", Message: text}, contracts.ExpectsReplyUnset))
		return len(marshalListenerEnvelope(t, item))
	}, size)
}

// storeSized stores an envelope of exactly size bytes on subject, which must be the session's own
// agent subject or a topic its consumer filters, and returns it with its stream sequence. It is a
// publish of the stream's own, under no message id, so it can store what no route would accept: a
// message in the band whose frame the relay cannot publish. Each change is applied to the envelope
// before its size is measured.
func storeSized(t *testing.T, rig *relayRig, subject string, size int, change ...func(*contracts.Envelope)) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(subject, "relay-too-large-"+id.New())
	for _, apply := range change {
		apply(&item)
	}
	fixed := len(marshalListenerEnvelope(t, item))
	if size <= fixed {
		t.Fatalf("UNKNOWN: an envelope of %d bytes is smaller than its fixed fields, %d bytes", size, fixed)
	}
	item.Payload = strings.Repeat("p", size-fixed-len(`"payload":"",`))
	data := marshalListenerEnvelope(t, item)
	if len(data) != size {
		t.Fatalf("UNKNOWN: the envelope takes %d bytes, want %d", len(data), size)
	}
	ack, err := rig.harness.client.JS().Publish(subject, data)
	if err != nil {
		t.Fatalf("store a message of %d bytes on %s: %v", size, subject, err)
	}
	return item, ack.Sequence
}

// tooLargeRig is a relay rig with one session in consumer delivery whose stand-in answers each
// frame done, and the message of the server's max payload to the byte stored on the session's own
// subject once a first message has reached the session whole (the row's control: a session that
// received nothing cannot pass it).
//
// That message is the largest the stream takes under no message id. No route takes it, so it is
// stored by a publish of the stream's own. It stands for a message one of this
// build's writes held to the stream's bound alone still stores (bus.RelayFrameHeaderBytes names
// them), for one an older build stored, and for one stored under a max payload the server has
// since lowered.
type tooLargeRig struct {
	*relayRig
	sessionID, agent string
	standIn          *sessionStandIn
	maxPayload       int
	banded           contracts.Envelope
	bandSeq          uint64
}

func newTooLargeRig(t *testing.T, sessionID string) (tooLargeRig, *clocktest.Fake) {
	t.Helper()
	return newTooLargeRigWith(t, sessionID, answerDone)
}

func newTooLargeRigWith(t *testing.T, sessionID string, afterBefore func(relayedFrame) []string) (tooLargeRig, *clocktest.Fake) {
	t.Helper()
	window := newNoticeAckWindow(t)
	rig, fake := newRelayRigOnFakeClock(t, window.configure)
	agent := contracts.LegacyAgentSubject(sessionID)
	var switched atomic.Bool
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if switched.Load() {
			return afterBefore(frame)
		}
		return answerDone(frame)
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	window.require(t, rig.consumers, sessionID)
	before, beforeSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, listenerWaitBound(t)), before)
	awaitAcked(t, rig.consumers, sessionID, beforeSeq)
	switched.Store(true)
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	banded, bandSeq := storeSized(t, rig, agent, maxPayload)
	return tooLargeRig{relayRig: rig, sessionID: sessionID, agent: agent, standIn: standIn, maxPayload: maxPayload, banded: banded, bandSeq: bandSeq}, fake
}

// A stored message whose relay frame is past the server's max payload - the message within the
// bound, its frame past it by the relay's own headers - reaches its session as one notice naming
// it.
//
// What the row asks: the notice reaches the session in the frame's place, under the message's own
// stream sequence, naming its event id, its topic, its size and the frame's size past the max
// payload, and cutting nothing of a message whose texts are short; it decodes as an envelope that
// passes contracts.Envelope.Validate, whose summary says the message was too large to deliver;
// its frame carries the relay's own five headers and no other, each the message's, and the
// frame's own reply subject, whose done settles the message; nothing else reaches the session
// before a later marker, moving only retry deadlines the relay arms, at most four; and the
// listener writes exactly one line for it. It asks nothing of the session's later messages, which
// are the next row's.
//
// The done's settlement is read behind a fence: a message stored after the session's done to the
// notice, which the stand-in answers done on the same connection, so requireSettledBefore reads
// the consumer once that done is processed and a notice whose done settled nothing fails at once.
func TestAFrameTooLargeToPublishBecomesOneNoticeNamingTheMessage(t *testing.T) {
	t.Parallel()
	// Answer received alone on the notice until after the marker check, so done cannot race a
	// failed publish's restart and hide a second send of the notice.
	var holdDone atomic.Bool
	holdDone.Store(true)
	rig, fake := newTooLargeRigWith(t, "ses_too_large_notice", func(frame relayedFrame) []string {
		if holdDone.Load() {
			return []string{relayReplyReceived}
		}
		return answerDone(frame)
	})
	reserved := bus.RelayFrameHeaderBytes(rig.agent)

	notice := requireEventuallyDelivered(t, rig.standIn, noticeEventOf(t, rig.relayRig, rig.bandSeq), listenerWaitBound(t))
	payload := requireTooLargePayload(t, notice, rig.banded, rig.agent, rig.bandSeq, len(marshalListenerEnvelope(t, rig.banded)), int64(rig.maxPayload))
	if payload.FrameSize <= int64(rig.maxPayload) || payload.FrameSize-int64(payload.Size) > int64(reserved) {
		t.Errorf("the notice says the frame takes %d bytes for a message of %d: want it past the max payload of %d and within the message plus the relay's %d header bytes",
			payload.FrameSize, payload.Size, rig.maxPayload, reserved)
	}
	if len(payload.Cut) != 0 {
		t.Errorf("the notice of a message whose texts are short says it cut %v, want nothing cut", payload.Cut)
	}
	if seq := notice.msg.Header.Get(bus.RelayHeaderStreamSeq); seq != strconv.FormatUint(rig.bandSeq, 10) {
		t.Errorf("the notice carries stream sequence %q, want the message's own %d: the session answers it as it would the frame", seq, rig.bandSeq)
	}
	if err := notice.item.Validate(); err != nil {
		t.Errorf("the notice the session received is no valid envelope (contracts.Envelope.Validate): %v", err)
	}
	if !strings.HasPrefix(notice.item.PayloadSummary, "a message too large to deliver:") {
		t.Errorf("the notice's summary %q does not begin %q", notice.item.PayloadSummary, "a message too large to deliver:")
	}
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, rig.bandSeq)
	if err != nil {
		t.Fatalf("read the stored message at sequence %d: %v", rig.bandSeq, err)
	}
	// noticeAckWindow keeps automatic redelivery beyond the bounded test binary's deadline.
	// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run (noticeAckWindow).
	wantHeader := map[string]string{
		bus.RelayHeaderSubject:   rig.agent,
		bus.RelayHeaderStreamSeq: strconv.FormatUint(rig.bandSeq, 10),
		bus.RelayHeaderStreamID:  rig.streamID(t),
		bus.RelayHeaderDelivered: "1",
	}
	if names := slices.Sorted(maps.Keys(notice.msg.Header)); !slices.Equal(names, []string{bus.RelayHeaderDelivered, bus.RelayHeaderStoredAt, bus.RelayHeaderStreamID, bus.RelayHeaderStreamSeq, bus.RelayHeaderSubject}) {
		t.Errorf("the notice's frame carries the headers %v, want the relay's own five and no other", names)
	}
	for name, want := range wantHeader {
		if got := notice.msg.Header.Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("the notice's frame carries %s %q, want %q once", name, got, want)
		}
	}
	if storedAt, err := time.Parse(time.RFC3339Nano, notice.msg.Header.Get(bus.RelayHeaderStoredAt)); err != nil || !storedAt.Equal(stored.Time) {
		t.Errorf("the notice's frame carries %s %q, want the stream's stored time %s: %v", bus.RelayHeaderStoredAt, notice.msg.Header.Get(bus.RelayHeaderStoredAt), stored.Time.UTC().Format(time.RFC3339Nano), err)
	}
	if token, ok := strings.CutPrefix(notice.msg.Reply, rig.relays.replyPrefix+rig.sessionID+"."); !ok || token == "" || strings.Contains(token, ".") {
		t.Errorf("the notice's reply subject is %q, want one of the session's, whose token maps to the frame (noticeReply): one token under %s%s.", notice.msg.Reply, rig.relays.replyPrefix, rig.sessionID)
	}
	holdDone.Store(false)
	marker, _ := rig.storeEvent(t, rig.agent)
	retry, retries := relayRetryFirst, 0
	testwait.Until(t, "the marker after the too-large notice: "+marker.EventID, func() ([]time.Time, bool) {
		if len(rig.standIn.frames) != 0 {
			return nil, true
		}
		armed, moved := fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			// Only the next retry may move, with no earlier deadline crossed. In particular,
			// a receipt wait must not pause a session whose done is still being processed.
			if retries == 4 || len(armed) == 0 || !armed[0].Equal(now.Add(retry)) {
				return time.Time{}, false
			}
			return armed[0], true
		})
		if moved {
			retries++
			retry = min(retry*2, relayRetryMax)
		}
		return armed, len(rig.standIn.frames) != 0
	})
	rig.standIn.noneBefore(t, marker)
	// The exact WARN count uses the same noticeAckWindow as the delivery header above.
	// The measured 41.788 s run leaves more than 3558 s below that window's 1 h floor.
	rig.requireOneLogLine(t, "WARN", relayTooLargeLine, rig.sessionID, map[string]any{
		"stream_seq": rig.bandSeq,
		"event_id":   rig.banded.EventID,
		"topic":      rig.agent,
	})
	rig.standIn.reply(notice, relayReplyDone)
	fence, fenceSeq := rig.storeEvent(t, rig.agent)
	requireFrames(t, rig.standIn.receive(t, 1), fence)
	requireSettledBefore(t, rig.consumers, rig.sessionID, rig.bandSeq, fenceSeq)
}

// A stored message whose relay frame is past the server's max payload holds none of its session's
// later messages: the two later messages reach the session behind its notice, in the order the
// stream stored them, and the consumer's ack floor passes the message and both, so nothing of
// them is sent again.
//
// The session answers each frame done and the relay's fake clock never moves, so nothing restarts
// the relay: the notice comes once, then each later message, and nothing else.
// The second message is the fence that reads the notice's settlement: the session answers it done
// after the notice, on the same connection, so requireSettledBefore reads the consumer once that
// done is processed.
func TestTheSessionsLaterMessagesArriveBehindAFrameTooLargeToPublish(t *testing.T) {
	t.Parallel()
	rig, _ := newTooLargeRig(t, "ses_too_large_later")
	first, _ := rig.storeEvent(t, rig.agent)
	second, secondSeq := rig.storeEvent(t, rig.agent)
	requireFrames(t, rig.standIn.receive(t, 3), noticeEventOf(t, rig.relayRig, rig.bandSeq), first, second)
	requireSettledBefore(t, rig.consumers, rig.sessionID, rig.bandSeq, secondSeq)
}

// A frame too large to publish is noticed once, however often the session's relay restarts after
// the session answered the notice: the session's done to the notice acknowledges the message
// (the notice's reply subject maps to the frame, noticeReply), so the consumer's
// ack floor passes it and a restart at that floor has nothing of it to deliver again. A notice
// whose answer settled nothing would be sent again by every restart - a new epoch, a pause after a
// missed receipt - and logged again each time.
//
// The first row restarts the relay with a registration of a new epoch once the notice is in, then
// requires the later message followed by a marker, with no second notice, and exactly one notice
// line. Before the restart, a fence shows the notice's answer settled the message: the session
// answers done to a message stored after it, after its answer to the notice and on the same
// connection, and requireSettledBefore reads the consumer once that done is processed, so a notice
// whose answer settled nothing fails at once.
//
// The second row restarts the relay the same way before the session answered the notice: the
// relay hands the message back to the server (handOver) and the next run's restart at the ack floor
// sends it again, so the session is sent the notice again, a frame of its own under the same event
// id and stream sequence, and the listener writes a second line for that send; the ack floor stays
// short of the message until the session's one done, to the notice it holds now, settles it, and
// then nothing of it comes again. Two fences read the floor, the two frames of one message stored
// after the notice. Before the restart the session answers the notice received alone and the fence
// done, and requireUnsettledBefore shows the message still unacknowledged, so a relay that
// acknowledged it itself fails at once rather than leaving the row to wait for a notice it never
// sends again. The restart creates the consumer again at the floor, below the message, so the new
// consumer delivers the fence's message again behind the notice, at its first delivery, though the
// old one acknowledged it out of order; the session answers it done after its done to the notice,
// and requireSettledBefore shows the settlement as in the first row.
func TestAFrameTooLargeToPublishIsNoticedOnceAcrossARelayRestart(t *testing.T) {
	t.Parallel()
	t.Run("a restart after the session answered", func(t *testing.T) {
		t.Parallel()
		window := newNoticeAckWindow(t)
		rig, _ := newRelayRigOnFakeClock(t, window.configure)
		const sessionID = "ses_too_large_restart"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		maxPayload := int(rig.harness.client.Conn.MaxPayload())

		_, bandSeq := storeSized(t, rig, agent, maxPayload)
		notice := noticeEventOf(t, rig, bandSeq)
		requireEventuallyDelivered(t, standIn, notice, listenerWaitBound(t))
		fence, fenceSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), fence)
		requireSettledBefore(t, rig.consumers, sessionID, bandSeq, fenceSeq)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
		after, _ := rig.storeEvent(t, agent)

		requireEventuallyDelivered(t, standIn, after, listenerWaitBound(t))
		rig.noneThroughMarker(t, standIn, sessionID)
		window.require(t, rig.consumers, sessionID)
		// Only the explicit relay restart can repeat broker work inside noticeAckWindow.
		// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
		if lines := len(rig.logLines(t, relayTooLargeLine, sessionID)); lines != 1 {
			t.Errorf("across the restart the listener wrote %d lines %q for sequence %d, want one after the message was settled",
				lines, relayTooLargeLine, bandSeq)
		}
	})

	t.Run("a restart before the session answered", func(t *testing.T) {
		t.Parallel()
		window := newNoticeAckWindow(t)
		rig, _ := newRelayRigOnFakeClock(t, window.configure)
		const sessionID = "ses_too_large_restart_unanswered"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		maxPayload := int(rig.harness.client.Conn.MaxPayload())

		banded, bandSeq := storeSized(t, rig, agent, maxPayload)
		notice := noticeEventOf(t, rig, bandSeq)
		first := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{first}, notice)
		fence, fenceSeq := rig.storeEvent(t, agent)
		fenceFrame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{fenceFrame}, fence)
		standIn.reply(first, relayReplyReceived)
		standIn.reply(fenceFrame, relayReplyReceived)
		standIn.reply(fenceFrame, relayReplyDone)
		requireUnsettledBefore(t, rig.consumers, sessionID, bandSeq, fenceSeq)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
		again := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{again}, notice)
		if again.seq != bandSeq || again.msg.Reply == first.msg.Reply {
			t.Errorf("after the restart the session was sent stream sequence %d under reply %q (the first notice's %q), want the message's own %d in a frame of its own",
				again.seq, again.msg.Reply, first.msg.Reply, bandSeq)
		}
		window.require(t, rig.consumers, sessionID)
		// The recreated consumer retains noticeAckWindow; this is its first delivery, not an expiry.
		// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
		if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Errorf("the notice sent after the consumer is recreated carries %s %q, want its first delivery", bus.RelayHeaderDelivered, delivered)
		}
		if floor := ackFloorOf(t, rig.consumers, sessionID); floor >= bandSeq {
			t.Errorf("before the session answered either notice the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, bandSeq)
		}
		standIn.reply(again, relayReplyReceived)
		standIn.reply(again, relayReplyDone)
		// The consumer created again at the floor delivers the fence's message again behind the
		// notice: the old consumer's acknowledgement of it was out of order.
		fenceAgain := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{fenceAgain}, fence)
		standIn.reply(fenceAgain, relayReplyReceived)
		standIn.reply(fenceAgain, relayReplyDone)
		requireSettledBefore(t, rig.consumers, sessionID, bandSeq, fenceSeq)
		rig.noneThroughMarker(t, standIn, sessionID)
		requireTooLargeLines(t, rig, sessionID, banded, bandSeq, 2)
	})
}

// The session's answer to the notice of a frame too large to publish settles the message as its
// answer to the frame would (onReply): nak has the server deliver the message again, so the relay
// sends the notice again, and progress only restarts the message's ack wait, so the relay sends
// nothing more; done acknowledges it. The redelivery after a nak is the NATS server's own timer
// (NakWithDelay), not the relay's fake clock, so the row shortens the nak's first rung as
// shortenEdgeNakLadder does and waits for the second notice with only the shared give-up bound.
//
// The first row answers nak, then done to the notice sent again: that notice carries the same
// event id and stream sequence and delivery 2, and the listener writes a second line for it, since
// each send writes its own; the ack floor stays short of the message until the done and passes it
// after. The second row answers progress, then done: nothing more before a later marker, one line,
// and the floor short of the message until the done.
// In both rows a fence, a later frame the session answers done, reads the floor. Before the session
// answers the notice nak or progress, the fence shows the message still unacknowledged
// (requireUnsettledBefore), so a relay that acknowledged it itself fails at once rather than leaving
// the first row to wait for a notice sent again that never comes; after the session's done to the
// notice, a second fence shows the floor past it (requireSettledBeforeFence).
func TestANakOfTheTooLargeNoticeSendsTheNoticeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID, answer string
		// sends is how often the notice is sent, each send with its line.
		sends int
	}{
		{"nak then done", "ses_too_large_nak", relayReplyNak, 2},
		{"progress then done", "ses_too_large_progress", relayReplyProgress, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := newNoticeAckWindow(t)
			rig, _ := newRelayRigOnFakeClock(t, window.configure, shortenEdgeNakLadder)
			agent := contracts.LegacyAgentSubject(row.sessionID)
			standIn := startSessionStandIn(t, rig.url, row.sessionID, nil)
			rig.subscribe(t, consumerRegistration(row.sessionID, "epoch-1"))
			window.require(t, rig.consumers, row.sessionID)
			banded, bandSeq := storeSized(t, rig, agent, int(rig.harness.client.Conn.MaxPayload()))
			notice := noticeEventOf(t, rig, bandSeq)

			sent := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{sent}, notice)
			fence, fenceSeq := rig.storeEvent(t, agent)
			fenceFrame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{fenceFrame}, fence)
			standIn.reply(sent, relayReplyReceived)
			standIn.reply(fenceFrame, relayReplyReceived)
			standIn.reply(fenceFrame, relayReplyDone)
			requireUnsettledBefore(t, rig.consumers, row.sessionID, bandSeq, fenceSeq)
			standIn.reply(sent, row.answer)
			for send := 2; send <= row.sends; send++ {
				again := standIn.receive(t, 1)[0]
				requireFrames(t, []relayedFrame{again}, notice)
				window.require(t, rig.consumers, row.sessionID)
				// noticeAckWindow excludes automatic expiry; the explicit nak causes delivery 2.
				// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
				if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); again.seq != bandSeq || delivered != strconv.Itoa(send) {
					t.Errorf("the notice sent again after the session's %s carries stream sequence %d and %s %q, want the message's own %d and delivery %d",
						row.answer, again.seq, bus.RelayHeaderDelivered, delivered, bandSeq, send)
				}
				standIn.reply(again, relayReplyReceived)
				sent = again
			}
			if floor := ackFloorOf(t, rig.consumers, row.sessionID); floor >= bandSeq {
				t.Errorf("before the session's done the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, bandSeq)
			}
			standIn.reply(sent, relayReplyDone)
			rig.requireSettledBeforeFence(t, standIn, row.sessionID, bandSeq)
			rig.noneThroughMarker(t, standIn, row.sessionID)
			requireTooLargeLines(t, rig, row.sessionID, banded, bandSeq, row.sends)
		})
	}
}

// A relay whose own connection cannot hold even the bare notice of a message, with its subject
// and the relay's headers, sends no notice (errRelayNoticeTooLarge) and answers the frame as every
// failed publish: it restarts at the ack floor, where the same message comes first again, and
// leaves it unacknowledged. It is the one frame too large to publish that holds back the session's
// later messages. The row holds the connection the relay publishes on, the session-consumer
// connection, to such a max payload with bus.WithMaxPayloadCap, which the listener's own code never
// sets, given in newSessionConsumerRigWithConnections' deliveryOptions, on the package's shared
// server: SessionConsumers.Publish holds the frame to that bound first (checkSend), and
// publishTooLargeNotice takes the notice's room from that refusal.
//
// It asks that the relay logs the failed publish, that once the fake clock reaches the retry the
// relay arms (relayRetryFirst) it restarts and fails the same message again, that the consumer's
// ack floor stays short of the message, and that nothing of it reaches the session: a marker
// published afterwards on the relay's own connection, which orders it behind every frame the relay
// could have published there, is the session's next frame. Each wait for a failed publish reads
// the floor too, and fails at once where it has passed the message: a relay that acknowledged the
// message never meets it again, so the failure it waits for could never come.
func TestANoticeThatCannotBeSentLeavesTheMessageUnacknowledged(t *testing.T) {
	t.Parallel()
	const limit = 512
	url := testnats.URL(t)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, []bus.ConnectOption{bus.WithMaxPayloadCap(limit)})
	rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.setOwned(true)
	const sessionID = "ses_too_large_unsendable"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	banded, bandSeq := storeSized(t, rig, agent, 4*limit)
	bare, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: bandSeq, Subject: agent, Data: marshalListenerEnvelope(t, banded)},
		rig.streamID(t), int64(4*limit+bus.RelayFrameHeaderBytes(agent)), limit, relayNoticeTestIssuedAt).bareNotice()
	if err != nil || len(bare.data) <= limit {
		t.Fatalf("UNKNOWN: the bare notice of the message takes %d bytes (%v), want more than the connection's %d, so no frame of it can fit", len(bare.data), err, limit)
	}

	const failed = "session relay could not publish a frame; restarting at the ack floor"
	awaitFailures := func(n int) []map[string]any {
		return testwait.Until(t, fmt.Sprintf("the relay to fail its publish of the message %d times", n), func() ([]map[string]any, bool) {
			info, err := rig.consumers.Info(testwait.Context(t), sessionID)
			switch {
			case errors.Is(err, bus.ErrSessionConsumerNotFound):
				// A restart deletes the consumer before it creates it again at the ack floor.
			case err != nil:
				t.Fatalf("read the consumer of %s: %v", sessionID, err)
			default:
				floor := bus.AckFloor(bus.ConsumerPosition{
					AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
					OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
					NumAckPending: info.NumAckPending,
				})
				if floor >= bandSeq {
					t.Fatalf("while waiting for failed publish %d of the message, the consumer has everything through %d acknowledged, want the message at %d unacknowledged: the relay acknowledged a message whose notice it could not send",
						n, floor, bandSeq)
				}
			}
			lines := rig.logLines(t, failed, sessionID)
			return lines, len(lines) >= n
		})
	}
	awaitFailures(1)
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's retry after its failed publish", retry)
	fake.Set(retry)
	lines := awaitFailures(2)
	for _, line := range lines[:2] {
		if text, _ := line["error"].(string); !strings.Contains(text, errRelayNoticeTooLarge.Error()) || text != lines[0]["error"] {
			t.Errorf("the relay's failed publish says %q, want the same refusal of the bare notice (%q) each time the restart meets the message", text, errRelayNoticeTooLarge)
		}
	}
	if floor := ackFloorOf(t, rig.consumers, sessionID); floor >= bandSeq {
		t.Errorf("after two failed publishes the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, bandSeq)
	}
	marker := contracts.Envelope{EventID: "marker-" + id.New()}
	if err := rig.deps.consumers.consumers.Publish(testwait.Context(t), &natsgo.Msg{
		Subject: bus.DeliverSubject(sessionID),
		Header:  natsgo.Header{bus.RelayHeaderStreamSeq: []string{"0"}},
		Data:    marshalListenerEnvelope(t, marker),
	}); err != nil {
		t.Fatalf("publish the marker on the relay's own connection: %v", err)
	}
	standIn.noneBefore(t, marker)
}

// A frame too large to publish becomes its notice wherever the relay meets it, and the session's
// later messages follow it. In the first row the message is stored on a topic the session
// follows, not its own agent subject: the notice is on that topic, its frame names that subject,
// and the later messages, one on the topic and one on the agent subject, follow it in stream
// order. In the second row the message is the first frame after a restart below the stream's first
// sequence: the session's consumer stands at a sequence the stream has since discarded when the
// relay starts, so the frame it sends first marks the gap, with the reason the relay names for the
// stream's own gap (bus.RelayGapRetention), and the notice carries that mark as the message's frame
// would have; the later messages follow it unmarked.
// In both rows the last later message is the fence that reads the notice's settlement: the session
// answers it done after the notice, on the same connection (requireSettledBefore).
func TestATooLargeFrameOfAFollowedTopicOrAfterAGapBecomesItsNotice(t *testing.T) {
	t.Parallel()
	t.Run("a message on a topic the session follows", func(t *testing.T) {
		t.Parallel()
		rig, _ := newRelayRigOnFakeClock(t)
		const sessionID, topic = "ses_too_large_followed", "notifications.team.too-large-followed"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
		maxPayload := int(rig.harness.client.Conn.MaxPayload())
		banded, bandSeq := storeSized(t, rig, topic, maxPayload)
		onTopic, _ := rig.storeEvent(t, topic)
		onAgent, lastSeq := rig.storeEvent(t, agent)

		frames := standIn.receive(t, 3)
		requireFrames(t, frames, noticeEventOf(t, rig, bandSeq), onTopic, onAgent)
		requireTooLargePayload(t, frames[0], banded, topic, bandSeq, maxPayload, int64(maxPayload))
		if subject := frames[0].msg.Header.Get(bus.RelayHeaderSubject); subject != topic {
			t.Errorf("the notice's frame names %s %q, want the followed topic %s the message was stored on", bus.RelayHeaderSubject, subject, topic)
		}
		requireSettledBefore(t, rig.consumers, sessionID, bandSeq, lastSeq)
	})

	t.Run("a message that is the first frame after a gap", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
		rig.relays.clock = clocktest.New(time.Unix(0, 0))
		const sessionID = "ses_too_large_gap"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		// The relay starts only once the stream has moved past the consumer's start: what stood
		// below the start is purged, which leaves the consumer as it is, and every message from the
		// start on is deleted, so the stream's first sequence is past it and the restart that starts
		// the relay is one below that first sequence.
		start := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		if start.Delivery == nil || start.Delivery.ConsumerStart == 0 {
			t.Fatalf("UNKNOWN: the registration answered %s, with no consumer start", start.raw)
		}
		consumerStart := start.Delivery.ConsumerStart
		_, goneSeq := rig.storeEvent(t, "notifications.team.too-large-gone")
		if consumerStart > goneSeq {
			t.Fatalf("UNKNOWN: the consumer starts at %d, past the discarded sequence %d, so its start is no gap", consumerStart, goneSeq)
		}
		js := rig.harness.client.JS()
		if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: consumerStart}); err != nil {
			t.Fatalf("purge the stream below the consumer's start %d: %v", consumerStart, err)
		}
		for seq := consumerStart; seq <= goneSeq; seq++ {
			if err := js.DeleteMsg(bus.Stream, seq); err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("delete the stored message at %d: %v", seq, err)
			}
		}
		maxPayload := int(rig.harness.client.Conn.MaxPayload())
		banded, bandSeq := storeSized(t, rig, agent, maxPayload)
		rig.relays.setOwned(true)
		first, _ := rig.storeEvent(t, agent)
		second, lastSeq := rig.storeEvent(t, agent)

		frames := standIn.receive(t, 3)
		requireFrames(t, frames, noticeEventOf(t, rig, bandSeq), first, second)
		requireTooLargePayload(t, frames[0], banded, agent, bandSeq, maxPayload, int64(maxPayload))
		reason := strings.Join(frames[0].msg.Header.Values(bus.RelayHeaderGapReason), ",")
		if gap := frames[0].msg.Header.Get(bus.RelayHeaderGap); gap != "true" || reason != bus.RelayGapRetention.Name() {
			t.Errorf("the notice of the first frame after the gap carries %s %q and %s %q, want true and the stream's own gap's %q",
				bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, bus.RelayGapRetention.Name())
		}
		for _, later := range frames[1:] {
			if gap := later.msg.Header.Get(bus.RelayHeaderGap); gap != "" {
				t.Errorf("the later message %s carries %s %q, want no mark: the notice carried the gap", later.item.EventID, bus.RelayHeaderGap, gap)
			}
		}
		requireSettledBefore(t, rig.consumers, sessionID, bandSeq, lastSeq)
	})
}

// ackFloorOf is the stream sequence through which sessionID's consumer holds every message
// acknowledged (bus.AckFloor), read once.
func ackFloorOf(t *testing.T, consumers *bus.SessionConsumers, sessionID string) uint64 {
	t.Helper()
	info, err := consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return bus.AckFloor(bus.ConsumerPosition{
		AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
		NumAckPending: info.NumAckPending,
	})
}

// requireTooLargeLines fails the test unless the listener wrote exactly n lines relayTooLargeLine
// for sessionID, one for each send of the notice of banded, stored at seq: each a WARN naming the
// message's event id and stream sequence.
// Callers configure noticeAckWindow before any consumer is created and read it back after a
// restart: automatic acknowledgement expiry cannot add a send before the binary's deadline.
// The measured 41.788 s run leaves more than 3558 s below the window's conservative 1 h floor.
func requireTooLargeLines(t *testing.T, rig *relayRig, sessionID string, banded contracts.Envelope, seq uint64, n int) {
	t.Helper()
	lines := rig.logLines(t, relayTooLargeLine, sessionID)
	if len(lines) != n {
		t.Errorf("the listener wrote %d lines %q for %s, want %d, one for each send of the notice: %v", len(lines), relayTooLargeLine, sessionID, n, lines)
		return
	}
	for _, line := range lines {
		if line["level"] != "WARN" || line["event_id"] != banded.EventID || line["stream_seq"] != json.Number(strconv.FormatUint(seq, 10)) {
			t.Errorf("the line %v names level %v, event %v and sequence %v, want WARN naming event %s at stream sequence %d", line, line["level"], line["event_id"], line["stream_seq"], banded.EventID, seq)
		}
	}
}

// noticeEventOf is the envelope a test waits for in place of the message stored at seq: only its
// event id is read, which the notice derives from the stream and the sequence
// (relayTooLargeNotice).
func noticeEventOf(t *testing.T, rig *relayRig, seq uint64) contracts.Envelope {
	t.Helper()
	data, _, err := relayTooLargeNotice(bus.SessionMessage{StreamSeq: seq, Subject: "x", Data: []byte("{}")}, rig.streamID(t), 0, 0, 1<<20, relayNoticeTestIssuedAt)
	if err != nil {
		t.Fatalf("build the notice the relay would send for stream sequence %d: %v", seq, err)
	}
	var notice contracts.Envelope
	if err := json.Unmarshal(data, &notice); err != nil {
		t.Fatalf("decode that notice: %v", err)
	}
	return notice
}

// requireTooLargePayload fails the test unless frame carries the notice of the message banded,
// stored on subject at seq and taking size bytes against maxPayload, and returns its payload.
func requireTooLargePayload(t *testing.T, frame relayedFrame, banded contracts.Envelope, subject string, seq uint64, size int, maxPayload int64) relayTooLargePayload {
	t.Helper()
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(frame.item.Payload), &payload); err != nil {
		t.Fatalf("decode the notice's payload %.300s: %v", frame.item.Payload, err)
	}
	if payload.Reason != relayTooLargeReason || payload.EventID != banded.EventID || payload.OriginalTopic != banded.Topic ||
		payload.StreamSeq != seq || payload.Size != size || payload.MaxPayload != maxPayload {
		t.Fatalf("the notice says %+v, want reason %s for event %s on %s at sequence %d, %d bytes against a max payload of %d",
			payload, relayTooLargeReason, banded.EventID, banded.Topic, seq, size, maxPayload)
	}
	if frame.item.Topic != banded.Topic || frame.item.Source != "envoy" {
		t.Fatalf("the notice is %s's own message on %s, want envoy's on the message's own topic %s", frame.item.Source, frame.item.Topic, banded.Topic)
	}
	if !strings.Contains(frame.item.PayloadSummary, banded.EventID) || !strings.Contains(frame.item.PayloadSummary, subject) {
		t.Fatalf("the notice's summary %q names neither the message %s nor its topic %s", frame.item.PayloadSummary, banded.EventID, subject)
	}
	return payload
}

// requireRelayedWhole fails the test unless frame carries, byte for byte, the message the stream
// stored and the request sent: its data must be the stored copy at the subject and stream sequence
// the frame names (bus.RelayHeaderSubject, bus.RelayHeaderStreamSeq), read back from the stream
// with client, and that copy's payload must be text whole, the message the request carried. A
// frame of the right length whose bytes differ fails it, as one cut short does.
func requireRelayedWhole(t *testing.T, client *bus.Client, frame relayedFrame, text string) {
	t.Helper()
	seq, err := strconv.ParseUint(frame.msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	if err != nil {
		t.Fatalf("the frame names stream sequence %q: %v", frame.msg.Header.Get(bus.RelayHeaderStreamSeq), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), listenerWaitBound(t))
	defer cancel()
	stored, err := client.NextStoredMessage(ctx, frame.msg.Header.Get(bus.RelayHeaderSubject), seq)
	if err != nil || stored.Sequence != seq {
		t.Fatalf("read the stored copy at stream sequence %d: sequence %d, %v", seq, stored.Sequence, err)
	}
	if !bytes.Equal(frame.msg.Data, stored.Data) {
		at := 0
		for at < len(frame.msg.Data) && at < len(stored.Data) && frame.msg.Data[at] == stored.Data[at] {
			at++
		}
		t.Errorf("the session was relayed %d bytes that differ from the %d the stream stored at sequence %d, first at byte %d: the message did not reach it whole",
			len(frame.msg.Data), len(stored.Data), seq, at)
	}
	var kept contracts.Envelope
	if err := json.Unmarshal(stored.Data, &kept); err != nil || kept.Payload != text {
		t.Errorf("the stored copy at sequence %d carries a payload of %d bytes (%v), want the %d bytes of the message the request sent, whole", seq, len(kept.Payload), err, len(text))
	}
}

// A message the send route accepts for a session reaches that session whole: the route's size
// check reserves the bytes the relay's headers add to the frame (bus.RelayFrameHeaderBytes), so
// the largest message it accepts is relayed, byte for byte the message the stream stored and the
// request sent (requireRelayedWhole), and one byte more is answered 413 in the words of the relay
// frame's refusal: the message's size, the relay frame it reaches a session in and the max
// payload. Without the reserve the route would accept the larger one, the stream would store it,
// and no frame of it could ever be published.
func TestTheLargestMessageTheRouteAcceptsIsRelayedWholeAndOneBytePastIs413(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const sessionID = "ses_accepted_relays"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	largest := maxPayload - bus.RelayFrameHeaderBytes(agent)

	// A send carrying no source_session takes no sender stamp, so the envelope the route checks
	// is the one it stores: its text is grown until that envelope takes exactly the bytes the
	// frame leaves it.
	text := sendTextOfSize(t, sessionID, largest)
	accepted := sendThroughRoutes(t, rig.mux, sessionID, map[string]any{"source_session": "", "message": text})
	if accepted.status != http.StatusOK {
		t.Fatalf("a send whose envelope takes exactly the %d bytes the frame leaves it: status %d, body %.300s", largest, accepted.status, accepted.raw)
	}
	frame := requireEventuallyDelivered(t, standIn, contracts.Envelope{EventID: accepted.EventID}, listenerWaitBound(t))
	if len(frame.msg.Data) != largest {
		t.Errorf("the session was relayed %d bytes of a stored message of %d: the message must reach it whole", len(frame.msg.Data), largest)
	}
	if size := bus.MessageBytes(frame.msg); size > maxPayload {
		t.Errorf("its frame takes %d bytes against the server's max payload of %d", size, maxPayload)
	}
	requireRelayedWhole(t, rig.harness.client, frame, text)

	refused := sendThroughRoutes(t, rig.mux, sessionID, map[string]any{"source_session": "", "message": sendTextOfSize(t, sessionID, largest+1)})
	if refused.status != http.StatusRequestEntityTooLarge || !strings.Contains(refused.raw, "which reaches a session in a relay frame of") || !strings.Contains(refused.raw, "max payload of 1048576 bytes") {
		t.Fatalf("a send one byte past that: status %d, want 413 naming the relay frame and the server's max payload; body %.300s", refused.status, refused.raw)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

// A role send to a live holder is held to the room its forward's relay frame leaves
// (bus.Client.RelayFrameTooLarge): the forward is the role message under the role forward's
// dedupe key, stored on the holder's agent subject, and its sender is still waiting for the answer.
// The largest role send whose forward leaves the relay's headers exactly their room is answered 200
// and reaches the holder whole, byte for byte the forward the stream stored (requireRelayedWhole);
// one byte more is the 413 naming the frame's size and the max payload, with nothing forwarded. The
// route's own size check of the role message passes both, since a role lane is no stored topic, so
// only the forward's check can tell them apart. The forwards no sender waits on make no such check
// (sendToRole says why), and their holder is handed them whole or as the relay's notice.
func TestARoleSendWhoseForwardCouldNotBeRelayedWholeIs413(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	// The publish route's role sends and POST /v1/roles/set need the delivery config main wires
	// for them; the relay keeps the rig's own.
	withPublishRoute(t, rig.deps)
	const holder, role = "ses_role_forward_bound", "forward-bound-holder"
	topic := contracts.RoleTopicPrefix + role
	standIn := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`)
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	largest := maxPayload - bus.RelayFrameHeaderBytes(contracts.LegacyAgentSubject(holder))

	// A publish under no key gets a minted one of a fixed width (publishHandler), so the forward's
	// size is the same for every text of one length. The forward carries the holder epoch of the
	// claim the send resolves (sendToRole), which the size counts.
	epoch := envelopeHolderEpoch(epochLeaderClaim(t, rig.deps.registry, role).HolderEpoch())
	text := bandText(t, func(text string) int {
		item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", Message: text}, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+id.New())
		item.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
		item.HolderEpoch = epoch
		return len(marshalListenerEnvelope(t, item))
	}, largest)
	publish := func(message string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{"topic": topic, "message": message, "source": "agent"})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", string(body)))
		return recorder
	}

	accepted := publish(text)
	if accepted.Code != http.StatusOK {
		t.Fatalf("a role send whose forward takes exactly the %d bytes its frame leaves: status %d, body %.300s", largest, accepted.Code, accepted.Body.String())
	}
	frame := standIn.collect(t, 1, listenerWaitBound(t))[0]
	if len(frame.msg.Data) != largest || frame.item.Topic != topic {
		t.Errorf("the holder was relayed %d bytes on %s, want the forward whole, %d bytes, on %s", len(frame.msg.Data), frame.item.Topic, largest, topic)
	}
	if size := bus.MessageBytes(frame.msg); size > maxPayload {
		t.Errorf("its frame takes %d bytes against the server's max payload of %d", size, maxPayload)
	}
	requireRelayedWhole(t, rig.harness.client, frame, text)

	refused := publish(text + "m")
	if refused.Code != http.StatusRequestEntityTooLarge || !strings.Contains(refused.Body.String(), "which reaches a session in a relay frame of") || !strings.Contains(refused.Body.String(), "max payload of 1048576 bytes") {
		t.Fatalf("a role send one byte past that: status %d, want 413 naming the relay frame and the server's max payload; body %.300s", refused.Code, refused.Body.String())
	}
	rig.noneThroughMarker(t, standIn, holder)
}

// A role frame too large to publish reaches its holder as the relay's notice, and the notice
// carries the frame's holder_epoch beside its role mark, as every role frame to a holder carries
// the epoch of the claim it was forwarded under. No route stores such a frame for a waiting sender
// (the row above answers it 413), and the stream keeps no role lane, so the row stores the forward
// itself, of the server's max payload to the byte, where a forwarded role frame stands: on the
// holder's own agent subject, on the role's lane, with the role mark and the epoch of the holder's
// claim (envelopeHolderEpoch). The claim names the holder, so the relay sends the frame rather than
// copy it away (takeOverFrame), and the publish refuses it for its size.
func TestTheNoticeOfARoleFrameTooLargeToPublishCarriesItsHolderEpoch(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	// POST /v1/roles/set needs the delivery config main wires for it; the relay keeps the rig's own.
	withPublishRoute(t, rig.deps)
	const holder, role = "ses_role_notice_epoch", "notice-epoch-holder"
	topic := contracts.RoleTopicPrefix + role
	standIn := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`)
	claim := epochLeaderClaim(t, rig.deps.registry, role)
	requireClaimEpoch(t, claim, holder)

	_, seq := storeSized(t, rig, contracts.LegacyAgentSubject(holder), int(rig.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) {
		item.Topic, item.Role, item.HolderEpoch = topic, role, envelopeHolderEpoch(claim.HolderEpoch())
	})
	notice := requireEventuallyDelivered(t, standIn, noticeEventOf(t, rig, seq), listenerWaitBound(t))
	if notice.item.Source != "envoy" || notice.item.Topic != topic || notice.item.Role != role {
		t.Fatalf("the holder was handed %s's %s on %s with role mark %q, want envoy's notice on %s marked %s", notice.item.Source, notice.item.EventID, notice.item.Topic, notice.item.Role, topic, role)
	}
	requireFrameEpoch(t, "the notice of the role frame", notice.msg.Data, claim.HolderEpoch())
}
