package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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
// message in the band whose frame the relay cannot publish.
func storeSized(t *testing.T, rig *relayRig, subject string, size int) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(subject, "relay-too-large-"+id.New())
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
// That message is the largest the stream takes under no message id. The listener's own checks took
// it before they counted the relay's headers (bus.RelayFrameHeaderBytes), and no route takes it
// now, so it is stored by a publish of the stream's own. It stands for a message one of this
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
	rig, fake := newRelayRigOnFakeClock(t)
	agent := contracts.LegacyAgentSubject(sessionID)
	var switched atomic.Bool
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if switched.Load() {
			return afterBefore(frame)
		}
		return answerDone(frame)
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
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
		t.Errorf("the notice's reply subject is %q, want the frame's own: one token under %s%s.", notice.msg.Reply, rig.relays.replyPrefix, rig.sessionID)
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
// (publishTooLargeNotice sends the notice under the frame's own reply subject), so the consumer's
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
		rig, _ := newRelayRigOnFakeClock(t)
		const sessionID = "ses_too_large_restart"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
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
		if lines := len(rig.logLines(t, relayTooLargeLine, sessionID)); lines != 1 {
			t.Errorf("across the restart the listener wrote %d lines %q for sequence %d, want one after the message was settled",
				lines, relayTooLargeLine, bandSeq)
		}
	})

	t.Run("a restart before the session answered", func(t *testing.T) {
		t.Parallel()
		rig, _ := newRelayRigOnFakeClock(t)
		const sessionID = "ses_too_large_restart_unanswered"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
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
			rig, _ := newRelayRigOnFakeClock(t, shortenEdgeNakLadder)
			agent := contracts.LegacyAgentSubject(row.sessionID)
			standIn := startSessionStandIn(t, rig.url, row.sessionID, nil)
			rig.subscribe(t, consumerRegistration(row.sessionID, "epoch-1"))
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

// The notice of a frame too large to publish fits its own frame whatever the message it stands for
// holds. The row's message is the worst case: it takes the server's max payload to the byte, its
// topic is as long as NATS takes a subject (contracts.SubjectMaxBytes), its payload names a repo of
// nearly a megabyte, and its event id, its sender's session id and its summary are each kilobytes
// long. A notice that copied that repo whole would itself be too large to publish, and the relay
// would restart at the ack floor on the same message. The row asks that the notice still reaches
// the session within the max payload, still names the message by its stream sequence, its size
// and its topic whole, says which fields it cut, and that the later message arrives behind it. A
// role mark is no part of it: a frame with one is read against the role's claim before the relay
// publishes it (takeOverFrame), and the next row holds the notice's cut of one.
// The later message is the fence that reads the notice's settlement: the session answers it done
// after the notice, on the same connection (requireSettledBefore).
func TestTheNoticeOfAFrameTooLargeToPublishFitsWhateverTheMessageHolds(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const sessionID = "ses_too_large_worst"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	maxPayload := int(rig.harness.client.Conn.MaxPayload())

	long := strings.Repeat("x", 4000)
	item := listenerTestEnvelope("notifications.team."+strings.Repeat("t", contracts.SubjectMaxBytes-len("notifications.team.")), "relay-too-large-worst")
	item.EventID, item.SourceSession, item.PayloadSummary = long, long, long
	fixed := len(marshalListenerEnvelope(t, item))
	item.Payload = `{"repo":"owner/` + strings.Repeat("r", maxPayload-fixed-len(`,"payload":"{\"repo\":\"owner/\"}"`)) + `"}`
	data := marshalListenerEnvelope(t, item)
	if len(data) != maxPayload || len(item.Topic) != contracts.SubjectMaxBytes {
		t.Fatalf("UNKNOWN: the message takes %d bytes on a topic of %d, want the max payload of %d on a topic of %d", len(data), len(item.Topic), maxPayload, contracts.SubjectMaxBytes)
	}
	ack, err := rig.harness.client.JS().Publish(agent, data)
	if err != nil {
		t.Fatalf("store the worst-case message: %v", err)
	}
	after, afterSeq := rig.storeEvent(t, agent)

	notice := requireEventuallyDelivered(t, standIn, noticeEventOf(t, rig, ack.Sequence), listenerWaitBound(t))
	if size := bus.MessageBytes(notice.msg); size > maxPayload {
		t.Fatalf("the notice's frame takes %d bytes against the max payload of %d", size, maxPayload)
	}
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(notice.item.Payload), &payload); err != nil {
		t.Fatalf("decode the notice's payload: %v", err)
	}
	if payload.StreamSeq != ack.Sequence || payload.Size != maxPayload || payload.OriginalTopic != item.Topic || notice.item.Topic != item.Topic {
		t.Errorf("the notice names sequence %d, %d bytes, topic of %d bytes (envelope topic of %d); want sequence %d, %d bytes and the message's own topic of %d bytes",
			payload.StreamSeq, payload.Size, len(payload.OriginalTopic), len(notice.item.Topic), ack.Sequence, maxPayload, len(item.Topic))
	}
	if want := []string{"event_id", "source_session", "payload_summary", "repo"}; !slices.Equal(payload.Cut, want) {
		t.Errorf("the notice says it cut %v, want %v", payload.Cut, want)
	}
	if payload.Repo != "" || utf8.RuneCountInString(payload.EventID) != relayNoticeFieldRunes || !strings.HasSuffix(payload.EventID, "…") {
		t.Errorf("the notice carries repo %d bytes and an event id of %d runes, want no repo and the event id cut to %d runes with an ellipsis",
			len(payload.Repo), utf8.RuneCountInString(payload.EventID), relayNoticeFieldRunes)
	}
	requireEventuallyDelivered(t, standIn, after, listenerWaitBound(t))
	requireSettledBefore(t, rig.consumers, sessionID, ack.Sequence, afterSeq)
}

// A notice names in its cut each text of the message it does not carry as the message holds it,
// and no other (noticeTexts.cut). Each row builds the notice of a message straight
// (relayTooLargeNotice) and judges its cut against the notice it returned, read back from the
// notice's own encoding (wantNoticeCut): each text the message holds against the notice's value of
// it, the payload's for the six the payload carries and the envelope's for the role mark and the
// trace id. The cut must name exactly the texts that differ, in that order, each by the JSON name
// of a field the payload or the envelope carries, so a cut that misses a change, names a text the
// notice carries whole or one the message never held, or names a field neither carries, fails it.
//
// The messages reach every way a notice changes a text: a message held whole, which cuts nothing;
// one whose summary spans two lines, whose event id and role mark are past the field bound and
// whose repo names an owner past GitHub's own limit; one whose topic is past what NATS takes as a
// subject, which gives way to the stored subject; one whose texts carry spaces around them, which
// the notice trims; one whose trace id is past the field bound, a text the notice's envelope
// carries; one whose payload names its repo under two keys, which no notice carries; and, under a
// room one byte smaller than the first build, the bare notices of two messages, one stored on its
// own topic and one stored away from it, which must name exactly the texts each message held and
// the bare notice left out - the topic only where the stored subject is not the message's own. Each
// row also names the texts it stands on, the ones its message makes a bounded notice carry
// otherwise, so a notice that stops bounding a text, or a row whose message no longer reaches its
// case, fails rather than passing on an empty difference.
func TestATooLargeNoticeNamesEachFieldItCutAndNoOther(t *testing.T) {
	t.Parallel()
	const github = "notifications.github.acme.widgets.push.branch.main"
	agent := contracts.LegacyAgentSubject("ses_notice_cut")
	message := func(topic string, change func(*contracts.Envelope)) contracts.Envelope {
		item := listenerTestEnvelope(topic, "notice-cut")
		change(&item)
		return item
	}
	longOwner := strings.Repeat("o", githubOwnerRunes+1)
	payloadNames, envelopeNames := jsonFieldNames(relayTooLargePayload{}), jsonFieldNames(contracts.Envelope{})
	for _, row := range []struct {
		name string
		// stored is the subject the stream stored the message on.
		stored string
		item   contracts.Envelope
		// repo is the repository the message names, owner/name, and unread a message that names
		// one in a way readers disagree on.
		repo   string
		unread bool
		// bare builds the notice under a room one byte smaller than its first build.
		bare bool
		// stands is the cut the row's message makes the notice carry differently.
		stands []string
	}{
		{"a message held whole", github, message(github, func(item *contracts.Envelope) {
			item.Payload = `{"repo":"acme/widgets"}`
		}), "acme/widgets", false, false, nil},
		{"a message with four texts past the bounds", github, message(github, func(item *contracts.Envelope) {
			item.EventID = strings.Repeat("e", relayNoticeFieldRunes+1)
			item.PayloadSummary = "the first line\nthe second line"
			item.Payload = `{"repo":"` + longOwner + `/widgets"}`
			item.Role = strings.Repeat("r", relayNoticeFieldRunes+1)
		}), longOwner + "/widgets", false, false, []string{"event_id", "payload_summary", "repo", "role"}},
		{"a message whose topic is past what NATS takes as a subject", agent, message("notifications.team."+strings.Repeat("t", contracts.SubjectMaxBytes), func(*contracts.Envelope) {}),
			"", false, false, []string{"original_topic"}},
		{"a message whose texts carry spaces around them", github, message(github, func(item *contracts.Envelope) {
			item.Source, item.SourceSession = " agent", "ses_spaced\n"
		}), "", false, false, []string{"source", "source_session"}},
		{"a message whose trace id is past the field bound", github, message(github, func(item *contracts.Envelope) {
			item.TraceID = strings.Repeat("x", relayNoticeFieldRunes+1)
		}), "", false, false, []string{"trace_id"}},
		{"a message that names its repo under two keys", github, message(github, func(item *contracts.Envelope) {
			item.Payload = `{"repo":"acme/widgets","repo":"acme/other"}`
		}), "", true, false, []string{"repo"}},
		{"the bare notice of a message stored on its own topic", agent, message(agent, func(item *contracts.Envelope) {
			item.PayloadSummary = strings.Repeat("s", 150)
		}), "", false, true, []string{"event_id", "source", "payload_summary", "trace_id"}},
		{"the bare notice of a message stored away from its topic", agent, message(github, func(item *contracts.Envelope) {
			item.Payload = `{"repo":"acme/widgets"}`
		}), "acme/widgets", false, true, []string{"event_id", "original_topic", "source", "payload_summary", "repo", "trace_id"}},
	} {
		msg := bus.SessionMessage{StreamSeq: 7, Subject: row.stored, Data: marshalListenerEnvelope(t, row.item)}
		room := int64(1 << 20)
		if row.bare {
			first, _, err := relayTooLargeNotice(msg, "stream", 1<<20+1, 1<<20, room, relayNoticeTestIssuedAt)
			if err != nil {
				t.Fatalf("%s: the first build: %v", row.name, err)
			}
			room = int64(len(first)) - 1
		}
		data, returned, err := relayTooLargeNotice(msg, "stream", 1<<20+1, 1<<20, room, relayNoticeTestIssuedAt)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		notice, payload := decodeNotice(t, data)
		if row.bare && (payload.EventID != "" || payload.OriginalTopic != row.stored) {
			t.Errorf("%s: the notice built under a room of %d bytes, one byte smaller than its first build, carries event id %q on %q: it is not the bare notice", row.name, room, payload.EventID, payload.OriginalTopic)
		}
		want := wantNoticeCut(row.item, row.repo, row.unread, notice, payload)
		if !slices.Equal(payload.Cut, want) || !slices.Equal(returned.Cut, payload.Cut) {
			t.Errorf("%s: the notice says it cut %v (returned %v), want %v: the texts the notice's own fields carry otherwise than the message", row.name, payload.Cut, returned.Cut, want)
		}
		for _, name := range payload.Cut {
			if !payloadNames[name] && !envelopeNames[name] {
				t.Errorf("%s: the notice's cut names %q, a field neither its payload nor its envelope carries", row.name, name)
			}
		}
		if !slices.Equal(want, row.stands) {
			t.Errorf("%s: the notice carries %v otherwise than the message, want %v: it no longer bounds those texts, or the row's message no longer reaches its case", row.name, want, row.stands)
		}
	}
}

// A notice past the room its frame leaves is built again bare, and a bare notice still past that
// room is errRelayNoticeTooLarge. The rows build the notice of one message straight
// (relayTooLargeNotice). Under a room one byte smaller than its first build the notice is the bare
// one, within that room: the reason, the stream sequence, the size, the frame's size and the max
// payload kept, the topic the stored subject, the notice's own event id the full notice's, and no
// text of the message, its trace id and its role mark among them. Under a room one byte smaller
// than the bare notice nothing is built, and the error is errRelayNoticeTooLarge, which the relay
// answers as a failed publish. The control is the same message under the server's max payload,
// whose notice carries its texts, so a message with none could not pass the bare row.
func TestATooLargeNoticePastItsRoomIsBuiltBareAndABareOnePastItIsRefused(t *testing.T) {
	t.Parallel()
	agent := contracts.LegacyAgentSubject("ses_notice_bare")
	item := listenerTestEnvelope("notifications.team.bare", "notice-bare")
	item.SourceSession, item.Role, item.Payload = "ses_bare_sender", "bare-role", `{"repo":"acme/widgets"}`
	msg := bus.SessionMessage{StreamSeq: 9, Subject: agent, Data: marshalListenerEnvelope(t, item)}
	build := func(room int64) ([]byte, error) {
		data, _, err := relayTooLargeNotice(msg, "stream", 1<<20+1, 1<<20, room, relayNoticeTestIssuedAt)
		return data, err
	}

	whole, err := build(1 << 20)
	if err != nil {
		t.Fatalf("the notice under the max payload: %v", err)
	}
	fullNotice, full := decodeNotice(t, whole)
	if full.EventID != item.EventID || full.SourceSession != item.SourceSession || full.Repo != "acme/widgets" || fullNotice.Role != item.Role || fullNotice.TraceID != item.TraceID {
		t.Fatalf("control: the notice under the max payload carries event id %q, source session %q, repo %q, role %q and trace id %q, want the message's own",
			full.EventID, full.SourceSession, full.Repo, fullNotice.Role, fullNotice.TraceID)
	}

	room := int64(len(whole)) - 1
	bare, err := build(room)
	if err != nil {
		t.Fatalf("the notice under a room one byte smaller than its first build (%d bytes): %v", room, err)
	}
	notice, payload := decodeNotice(t, bare)
	if int64(len(bare)) > room {
		t.Errorf("the bare notice takes %d bytes against a room of %d", len(bare), room)
	}
	if payload.Reason != relayTooLargeReason || payload.StreamSeq != 9 || payload.Size != len(msg.Data) || payload.FrameSize != 1<<20+1 || payload.MaxPayload != 1<<20 ||
		payload.OriginalTopic != agent || notice.Topic != agent || notice.Source != "envoy" || notice.EventID != fullNotice.EventID {
		t.Errorf("the bare notice is %s's %s on %s saying %+v, want envoy's %s on the stored subject %s: reason %s, sequence 9, %d bytes, a frame of 1048577 and a max payload of 1048576",
			notice.Source, notice.EventID, notice.Topic, payload, fullNotice.EventID, agent, relayTooLargeReason, len(msg.Data))
	}
	if payload.EventID != "" || payload.Source != "" || payload.SourceSession != "" || payload.PayloadSummary != "" || payload.Repo != "" || notice.Role != "" || notice.TraceID != notice.EventID {
		t.Errorf("the bare notice carries event id %q, source %q, source session %q, summary %q, repo %q, role %q and trace id %q, want no text of the message, its trace id the notice's own %s",
			payload.EventID, payload.Source, payload.SourceSession, payload.PayloadSummary, payload.Repo, notice.Role, notice.TraceID, notice.EventID)
	}

	refused, err := build(int64(len(bare)) - 1)
	if !errors.Is(err, errRelayNoticeTooLarge) || refused != nil {
		t.Errorf("the notice under a room one byte smaller than the bare notice: %d bytes and %v, want nothing and errRelayNoticeTooLarge", len(refused), err)
	}
}

// decodeNotice is the notice data encodes (relayTooLargeNotice): its envelope and the payload it
// carries.
func decodeNotice(t *testing.T, data []byte) (contracts.Envelope, relayTooLargePayload) {
	t.Helper()
	var notice contracts.Envelope
	if err := json.Unmarshal(data, &notice); err != nil {
		t.Fatalf("decode the notice %.300s: %v", data, err)
	}
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(notice.Payload), &payload); err != nil {
		t.Fatalf("decode the notice's payload %.300s: %v", notice.Payload, err)
	}
	return notice, payload
}

// wantNoticeCut is the cut the notice of message must carry, judged from the notice itself: the
// name of each text message holds whose value in the notice differs, the payload's value for the
// six the payload carries and the envelope's for the role mark and the trace id, in that order.
// repo is the repository message names, owner/name, and repoUnread a message that names one in a
// way readers disagree on, which no notice carries.
func wantNoticeCut(message contracts.Envelope, repo string, repoUnread bool, notice contracts.Envelope, payload relayTooLargePayload) []string {
	var want []string
	for _, text := range []struct {
		name, held, carried string
		unread              bool
	}{
		{"event_id", message.EventID, payload.EventID, false},
		{"original_topic", message.Topic, payload.OriginalTopic, false},
		{"source", message.Source, payload.Source, false},
		{"source_session", message.SourceSession, payload.SourceSession, false},
		{"payload_summary", message.PayloadSummary, payload.PayloadSummary, false},
		{"repo", repo, payload.Repo, repoUnread},
		{"role", message.Role, notice.Role, false},
		{"trace_id", message.TraceID, notice.TraceID, false},
	} {
		if text.unread || (text.held != "" && text.carried != text.held) {
			want = append(want, text.name)
		}
	}
	return want
}

// jsonFieldNames is the JSON name of each field of v's struct type, as its json tag gives it.
func jsonFieldNames(v any) map[string]bool {
	names := map[string]bool{}
	typ := reflect.TypeOf(v)
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		names[name] = true
	}
	return names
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
	// size is the same for every text of one length.
	text := bandText(t, func(text string) int {
		item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", Message: text}, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+id.New())
		item.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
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

// The room the listener's checks reserve for a frame's headers (bus.RelayFrameHeaderBytes) is 264
// bytes and the subject's length, the relay's headers counted by hand from the protocol below, and
// it is the relay's largest header block exactly: the gap with the longest reason the relay can
// write, over every bus.RelayGapReason below bus.RelayGapReasonCount, which are all
// bus.RelayFrameHeader takes; the highest stream sequence and delivery count a uint64 holds; a
// stream identity of the width the bus writes (bus.StreamIDBytes); and a stored time in RFC 3339
// with nanoseconds, whose longest is 30 bytes. The bus counts the reserve from that writer itself,
// so the hand count is what holds the writer to the protocol: a header the relay adds, stops
// writing, or writes longer or shorter moves the block, and the reserve with it, off the hand count
// and fails this row. So does a reserve the bus counts from other values than the relay's largest:
// smaller ones would store messages no session can be handed whole, and larger ones would refuse
// messages every session could be handed whole. So does a gap reason with no name.
//
// The hand count is the block's first line, "NATS/1.0" and CRLF (10), its closing CRLF (2), and
// each header's line, its name, ": ", its value and CRLF: Envoy-Subject without its subject (17),
// Envoy-Stream-Seq (20) and Envoy-Delivered (19) beside 20 digits each, a uint64's most,
// Envoy-Stream-Id (19) beside the 32 of a stream identity, Envoy-Stored-At (19) beside 30,
// Envoy-Gap (13) beside "true", and Envoy-Gap-Reason (20) beside its longest value,
// repository_withheld (19): 264 bytes, the reserve docs/architecture.md names.
//
// The control is each value the row passes at its largest given at its smallest instead: the block
// must shrink by exactly the bytes that value loses in the header it is written to, so the row's
// largest values are what the relay writes into the block. A header the relay writes from anything
// but the value it is handed, or stops writing, fails it.
func TestTheRelayFrameHeaderBoundIsTheRelaysLargestHeader(t *testing.T) {
	t.Parallel()
	longest := bus.RelayGapRetention
	for reason := range bus.RelayGapReasonCount {
		if reason != bus.RelayGapRetention && reason.Name() == "" {
			t.Errorf("the gap reason %d has no name, so a frame marking its gap says it is the stream's retention gap", reason)
		}
		if len(reason.Name()) > len(longest.Name()) {
			longest = reason
		}
	}
	storedAt := time.Date(2026, 11, 26, 20, 1, 14, 748147695, time.UTC)
	if width := len(storedAt.Format(time.RFC3339Nano)); width != 30 {
		t.Fatalf("UNKNOWN: the stored time takes %d bytes, want the 30 of nanoseconds with no zero trimmed", width)
	}
	const most = 1<<64 - 1
	const handCounted = 12 + 17 + (20 + 20) + (19 + 32) + (19 + 20) + (19 + 30) + (13 + 4) + (20 + 19)
	streamID := strings.Repeat("f", bus.StreamIDBytes)
	reasonLine := len(bus.RelayHeaderGapReason+": \r\n") + len(longest.Name())
	for _, subject := range []string{
		contracts.LegacyAgentSubject("ses_header_bound"),
		"notifications.dispatch.issue.ACME-1.comment",
		"notifications.github.cybermonklabs.legion.pull_request.opened",
	} {
		header := bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, most, streamID, most, storedAt, true, longest)})
		reserved := bus.RelayFrameHeaderBytes(subject)
		if want := handCounted + len(subject); reserved != want {
			t.Errorf("the listener reserves %d bytes for the relay's headers on %s, want %d, the protocol's headers counted by hand", reserved, subject, want)
		}
		if header != reserved {
			t.Errorf("the relay's largest header for %s takes %d bytes and the listener reserves %d: want them equal", subject, header, reserved)
		}
		for _, smaller := range []struct {
			name  string
			block natsgo.Header
			loses int
		}{
			{"a stream sequence of 1", bus.RelayFrameHeader(subject, 1, streamID, most, storedAt, true, longest), 19},
			{"a delivery count of 1", bus.RelayFrameHeader(subject, most, streamID, 1, storedAt, true, longest), 19},
			{"a stream identity of one byte", bus.RelayFrameHeader(subject, most, "f", most, storedAt, true, longest), bus.StreamIDBytes - 1},
			{"a stored time on the second", bus.RelayFrameHeader(subject, most, streamID, most, storedAt.Truncate(time.Second), true, longest), len(".748147695")},
			{"the stream's retention gap", bus.RelayFrameHeader(subject, most, streamID, most, storedAt, true, bus.RelayGapRetention), reasonLine},
			{"no gap", bus.RelayFrameHeader(subject, most, streamID, most, storedAt, false, longest), len(bus.RelayHeaderGap+": true\r\n") + reasonLine},
		} {
			if lost := header - bus.MessageBytes(&natsgo.Msg{Header: smaller.block}); lost != smaller.loses {
				t.Errorf("control: %s for %s takes %d bytes off the block, want %d: the row's largest value there is not what the relay writes", smaller.name, subject, lost, smaller.loses)
			}
		}
	}
}

// relayNoticeTestIssuedAt is the issue time the rows that build a notice straight give the builder
// (tooLargeMessage), which reads no clock, so each build of one message is the same bytes.
const relayNoticeTestIssuedAt int64 = 1_800_000_000_000

// updateTooLargeNotice rewrites tooLargeNoticeFixture from this tree's notice builder.
var updateTooLargeNotice = flag.Bool("update", false,
	"rewrite packages/contracts/fixtures/relay-too-large-notice.json from the notice builder")

// tooLargeNoticeFixture is where the notices the relay builds are recorded for the session's
// side (packages/envoy-client/src/__tests__/relay-too-large-notice.test.ts), which renders each as
// the plugins render a frame.
const tooLargeNoticeFixture = "../../../contracts/fixtures/relay-too-large-notice.json"

// tooLargeNoticeRecord is the fixture: a case for each form of the notice of one fixed message.
type tooLargeNoticeRecord struct {
	Cases []tooLargeNoticeCase `json:"cases"`
}

// tooLargeNoticeCase is one notice the relay sends a session, beside what a reader checks it by,
// each taken from the message it stands for and not from the notice: the session it is sent to,
// the subject the message was stored on, its stream sequence and its size, its event id, topic,
// repo and trace id, and whether the notice is the bare one, which carries none of those four.
type tooLargeNoticeCase struct {
	Name      string `json:"name"`
	Session   string `json:"session"`
	Subject   string `json:"subject"`
	StreamSeq uint64 `json:"stream_seq"`
	Size      int    `json:"size"`
	EventID   string `json:"event_id"`
	Topic     string `json:"topic"`
	Repo      string `json:"repo"`
	TraceID   string `json:"trace_id"`
	Bare      bool   `json:"bare"`
	Notice    string `json:"notice"`
}

// The notice the relay sends a session in place of a frame too large to publish is an envelope of
// the shared schema, so every client build reads it as it reads any message. This row
// records the builder's own notices of one fixed message - a GitHub event stored at a fixed stream
// sequence of a fixed stream, with a fixed trace id, whose body puts its relay frame past the
// production default max payload of 1 MiB - in its full form and its bare one, for the session's
// side to render (relay-too-large-notice.test.ts), and holds each to contracts.Envelope.Validate.
// The fixture keeps the notices alone, never the message, so the message's size costs it nothing.
// The builder reads no clock (tooLargeMessage), so the issue time the relay would stamp is the one
// input the row fixes for it, and nothing else is left to normalize. The fixture must hold this
// tree's notices: `go test -count=1 -run '^TestTheTooLargeNoticeFixtureIsTheBuildersOwn$'
// ./cmd/listener/ -update` rewrites it.
func TestTheTooLargeNoticeFixtureIsTheBuildersOwn(t *testing.T) {
	t.Parallel()
	const (
		session    = "ses_notice_reader"
		subject    = "notifications.github.acme.widgets.pull_request.opened"
		streamID   = "0123456789abcdef0123456789abcdef"
		seq        = 4242
		maxPayload = 1 << 20
	)
	original := contracts.Envelope{
		EventID:        "evt_relay_notice_fixture",
		Source:         "github",
		SourceEventID:  "delivery-relay-notice-fixture",
		Topic:          subject,
		DedupeKey:      "github.delivery-relay-notice-fixture",
		IssuedAt:       relayNoticeTestIssuedAt - 60_000,
		PayloadSummary: "acme/widgets#7 opened: a pull request whose frame is too large to relay",
		Payload:        `{"kind":"pr","action":"opened","repo":"acme/widgets","body":"` + strings.Repeat("b", maxPayload) + `"}`,
		TraceID:        "trace-relay-notice-fixture",
	}
	data := marshalListenerEnvelope(t, original)
	frameSize := int64(len(data) + bus.RelayFrameHeaderBytes(subject))
	if frameSize <= maxPayload {
		t.Fatalf("UNKNOWN: the fixture's message reaches a session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", frameSize, maxPayload)
	}
	message := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: subject, Data: data}, streamID, frameSize, maxPayload, relayNoticeTestIssuedAt)
	full, err := message.fullNotice()
	if err != nil {
		t.Fatalf("build the full notice of the fixture's message: %v", err)
	}
	bare, err := message.bareNotice()
	if err != nil {
		t.Fatalf("build the bare notice of the fixture's message: %v", err)
	}
	computed := tooLargeNoticeRecord{}
	for _, form := range []struct {
		name string
		bare bool
		data []byte
	}{{"full", false, full.data}, {"bare", true, bare.data}} {
		notice, payload := decodeNotice(t, form.data)
		if err := notice.Validate(); err != nil {
			t.Errorf("the %s notice is no valid envelope (contracts.Envelope.Validate): %v", form.name, err)
		}
		if notice.Source != "envoy" || payload.Reason != relayTooLargeReason || payload.StreamSeq != seq || payload.Size != len(data) || notice.IssuedAt != relayNoticeTestIssuedAt {
			t.Errorf("the %s notice is %s's at %d saying %+v, want envoy's at %d saying reason %s, sequence %d, %d bytes",
				form.name, notice.Source, notice.IssuedAt, payload, relayNoticeTestIssuedAt, relayTooLargeReason, seq, len(data))
		}
		whole := payload.EventID == original.EventID && payload.Repo == "acme/widgets" && notice.TraceID == original.TraceID
		none := payload.EventID == "" && payload.Repo == "" && notice.TraceID != original.TraceID
		if (form.bare && !none) || (!form.bare && !whole) {
			t.Errorf("the %s notice carries event id %q, repo %q and trace id %q: want the message's own in the full notice and none of them in the bare one",
				form.name, payload.EventID, payload.Repo, notice.TraceID)
		}
		computed.Cases = append(computed.Cases, tooLargeNoticeCase{
			Name: form.name, Session: session, Subject: subject, StreamSeq: seq, Size: len(data),
			EventID: original.EventID, Topic: original.Topic, Repo: "acme/widgets", TraceID: original.TraceID,
			Bare: form.bare, Notice: string(form.data),
		})
	}
	out, err := json.MarshalIndent(computed, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	out = append(out, '\n')
	if *updateTooLargeNotice {
		if err := os.WriteFile(tooLargeNoticeFixture, out, 0o644); err != nil {
			t.Fatalf("write %s: %v", tooLargeNoticeFixture, err)
		}
		t.Logf("wrote %s: %d notices", tooLargeNoticeFixture, len(computed.Cases))
		return
	}
	recorded, err := os.ReadFile(tooLargeNoticeFixture)
	if err != nil {
		t.Fatalf("read the notice fixture: %v", err)
	}
	if !bytes.Equal(recorded, out) {
		t.Fatalf("%s does not hold this tree's notices (%d bytes recorded, %d built): the builder changed without the fixture; rerun with -update",
			tooLargeNoticeFixture, len(recorded), len(out))
	}
}
