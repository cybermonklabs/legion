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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func sendTextOfSize(t *testing.T, sessionID string, size int) string {
	t.Helper()
	return bandText(t, func(text string) int {
		item := contracts.AgentSendEnvelope(sessionID, "", listenerMessage(listenerwire.MessageBody{Source: "agent", Message: text}, contracts.ExpectsReplyUnset))
		return len(marshalListenerEnvelope(t, item))
	}, size)
}

func storeSized(t *testing.T, rig *relayRig, subject string, size int, change ...func(*contracts.Envelope)) (contracts.Envelope, uint64) {
	t.Helper()
	return storeSizedFrom(t, rig, subject, "", size, change...)
}

func storeSizedFrom(t *testing.T, rig *relayRig, subject, origin string, size int, change ...func(*contracts.Envelope)) (contracts.Envelope, uint64) {
	t.Helper()
	msg := &natsgo.Msg{Subject: subject}
	if origin != "" {
		msg.Header = natsgo.Header{native.HeaderOriginSubject: {origin}}
		size -= bus.MessageBytes(msg)
	}
	item := listenerTestEnvelope(subject, "relay-too-large-"+id.New())
	item.Payload = ""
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
	msg.Data = data
	ack, err := rig.harness.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a message of %d bytes on %s: %v", size, subject, err)
	}
	return item, ack.Sequence
}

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
	return tooLargeRigOver(t, rig, window, sessionID, afterBefore), fake
}

func tooLargeRigOver(t *testing.T, rig *relayRig, window noticeAckWindow, sessionID string, afterBefore func(relayedFrame) []string) tooLargeRig {
	t.Helper()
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
	return tooLargeRig{relayRig: rig, sessionID: sessionID, agent: agent, standIn: standIn, maxPayload: maxPayload, banded: banded, bandSeq: bandSeq}
}

func TestAFrameTooLargeToPublishBecomesOneNoticeNamingTheMessage(t *testing.T) {
	t.Parallel()
	var holdDone atomic.Bool
	holdDone.Store(true)
	rig, fake := newTooLargeRigWith(t, "ses_too_large_notice", func(frame relayedFrame) []string {
		if holdDone.Load() {
			return []string{bus.RelayReplyReceived}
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
	rig.standIn.reply(notice, bus.RelayReplyDone)
	fence, fenceSeq := rig.storeEvent(t, rig.agent)
	requireFrames(t, rig.standIn.receive(t, 1), fence)
	requireSettledBefore(t, rig.consumers, rig.sessionID, rig.bandSeq, fenceSeq)
}

func TestTheSessionsLaterMessagesArriveBehindAFrameTooLargeToPublish(t *testing.T) {
	t.Parallel()
	rig, _ := newTooLargeRig(t, "ses_too_large_later")
	first, _ := rig.storeEvent(t, rig.agent)
	second, secondSeq := rig.storeEvent(t, rig.agent)
	requireFrames(t, rig.standIn.receive(t, 3), noticeEventOf(t, rig.relayRig, rig.bandSeq), first, second)
	requireSettledBefore(t, rig.consumers, rig.sessionID, rig.bandSeq, secondSeq)
}

func TestTheRelayDeclinesAnOversizedAutomaticNoticeToAController(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_oversize_controller"
	window := newNoticeAckWindow(t)
	rig := newRelayRigPatient(t, func(relays *sessionRelays) {
		window.configure(relays)
	})
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	grantRoleClaim(t, rig.mux, sessionID, contracts.ControllerRoleToken("acme"), "", false)
	window.require(t, rig.consumers, sessionID)

	subject := contracts.LegacyAgentSubject(sessionID)
	before, beforeSeq := rig.storeEvent(t, subject)
	requireFrames(t, standIn.receive(t, 1), before)
	awaitAcked(t, rig.consumers, sessionID, beforeSeq)

	_, oversizeSeq := storeSized(t, rig, subject, int(rig.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) {
		item.Source = "envoy"
	})
	first, _ := rig.storeEvent(t, subject)
	second, secondSeq := rig.storeEvent(t, subject)
	frames := standIn.collect(t, 2, testwait.Bounded(t, 10*time.Second, time.Second))
	if frames[0].item.EventID == noticeEventOf(t, rig, oversizeSeq).EventID {
		t.Fatalf("relay sent the oversized controller replacement at sequence %d", oversizeSeq)
	}
	requireFrames(t, frames, first, second)
	requireSettledBefore(t, rig.consumers, sessionID, oversizeSeq, secondSeq)
}

func TestTheRelayDeliversAnOversizedDeliberateMessageToAController(t *testing.T) {
	t.Parallel()
	for _, class := range []string{contracts.ControllerDeliveryDeliberate, ""} {
		name := class
		if name == "" {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			sessionID := "ses_oversize_controller_" + name
			rig := newRelayRigPatient(t)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			grantRoleClaim(t, rig.mux, sessionID, contracts.ControllerRoleToken("acme"), "", false)
			subject := contracts.LegacyAgentSubject(sessionID)
			original, oversized := storeSized(t, rig, subject, int(rig.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) {
				item.Source = "human"
				item.ControllerDelivery = class
			})
			first, _ := rig.storeEvent(t, subject)
			second, secondSeq := rig.storeEvent(t, subject)
			frames := standIn.collect(t, 1, testwait.Bounded(t, 10*time.Second, time.Second))
			replacement := noticeEventOf(t, rig, oversized)
			if frames[0].item.EventID != replacement.EventID {
				t.Fatalf("the relay omitted the deliberate replacement for %s before later frames: got %s", original.EventID, frames[0].item.EventID)
			}
			frames = append(frames, standIn.receive(t, 2)...)
			requireFrames(t, frames, replacement, first, second)
			if item := frames[0].item; item.SourceEventID != original.EventID || item.DispatchDeliveryClass() != class {
				t.Errorf("the replacement names event %s with class %q, want %s with class %q",
					item.SourceEventID, item.DispatchDeliveryClass(), original.EventID, class)
			}
			requireCanonicalOversizeReplacement(t, rig, sessionID, frames[0])
			requireSettledBefore(t, rig.consumers, sessionID, oversized, secondSeq)
		})
	}
}

func TestAnOrdinaryOversizeNoticeCarriesTheEpochReadByTheRelay(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_oversize_ordinary"
	gate := dispatchstore.NewControllerDeliveryGate(storetest.Open(t).Pool)
	if err := gate.Initialize(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	rig := newRelayRigPatient(t, func(relays *sessionRelays) {
		relays.cfg.controllerDeliveryGate = true
		serveKeptControllerDelivery(t, relays.cfg.client, gate)
	})
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	state, err := rig.relays.cfg.client.ControllerDeliveryState(t.Context(), sessionID)
	if err != nil || state.Epoch == 0 || state.Controller || state.Pending {
		t.Fatalf("registered ordinary delivery state = %+v, %v", state, err)
	}

	subject := contracts.LegacyAgentSubject(sessionID)
	_, oversized := storeSized(t, rig, subject, int(rig.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) {
		item.Source = "envoy"
	})
	marker, markerSeq := rig.storeEvent(t, subject)
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, noticeEventOf(t, rig, oversized), marker)
	notice := frames[0]
	epoch, class := notice.msg.Header.Get(bus.ControllerDeliveryEpochHeader), notice.item.DispatchDeliveryClass()
	if epoch != strconv.FormatUint(state.Epoch, 10) || class != contracts.ControllerDeliveryRoutine {
		t.Fatalf("oversize replacement class %q and epoch %q, want routine at admitted epoch %d", class, epoch, state.Epoch)
	}
	requireCanonicalOversizeReplacement(t, rig, sessionID, notice)
	requireSettledBefore(t, rig.consumers, sessionID, oversized, markerSeq)
}

func requireCanonicalOversizeReplacement(t *testing.T, rig *relayRig, sessionID string, notice relayedFrame) {
	t.Helper()
	socket := &relaySocket{sockets: &relaySockets{client: rig.harness.client}, session: sessionID}
	verdict, err := socket.frameVerdict(contracts.LegacyAgentSubject(sessionID), notice.msg)
	if err != nil || verdict.action != framePass {
		t.Fatalf("the relay socket refused the actual oversize replacement: %+v, %v", verdict, err)
	}
}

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
		previous := rig.ownerOf(t, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
		awaitEnded(t, previous)
		after, _ := rig.storeEvent(t, agent)

		requireEventuallyDelivered(t, standIn, after, listenerWaitBound(t))
		rig.noneThroughMarker(t, standIn, sessionID)
		window.require(t, rig.consumers, sessionID)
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
		standIn.reply(first, bus.RelayReplyReceived)
		fence, fenceSeq := rig.storeEvent(t, agent)
		fenceFrame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{fenceFrame}, fence)
		standIn.reply(fenceFrame, bus.RelayReplyReceived)
		standIn.reply(fenceFrame, bus.RelayReplyDone)
		requireUnsettledBefore(t, rig.consumers, sessionID, bandSeq, fenceSeq)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
		again := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{again}, notice)
		if again.seq != bandSeq || again.msg.Reply == first.msg.Reply {
			t.Errorf("after the restart the session was sent stream sequence %d under reply %q (the first notice's %q), want the message's own %d in a frame of its own",
				again.seq, again.msg.Reply, first.msg.Reply, bandSeq)
		}
		window.require(t, rig.consumers, sessionID)
		if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Errorf("the notice sent after the restart carries %s %q, want its first delivery", bus.RelayHeaderDelivered, delivered)
		}
		if floor := ackFloorOf(t, rig.consumers, sessionID); floor >= bandSeq {
			t.Errorf("before the session answered either notice the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, bandSeq)
		}
		standIn.reply(again, bus.RelayReplyReceived)
		standIn.reply(again, bus.RelayReplyDone)
		awaitAcked(t, rig.consumers, sessionID, fenceSeq)
		requireSettledBefore(t, rig.consumers, sessionID, bandSeq, fenceSeq)
		rig.noneThroughMarker(t, standIn, sessionID)
		requireTooLargeLines(t, rig, sessionID, banded, bandSeq, 2)
	})
}

func TestANakOfTheTooLargeNoticeSendsTheNoticeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID, answer string
		sends                   int
	}{
		{"nak then done", "ses_too_large_nak", bus.RelayReplyNak, 2},
		{"progress then done", "ses_too_large_progress", bus.RelayReplyProgress, 1},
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
			standIn.reply(sent, bus.RelayReplyReceived)
			fence, fenceSeq := rig.storeEvent(t, agent)
			fenceFrame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{fenceFrame}, fence)
			standIn.reply(fenceFrame, bus.RelayReplyReceived)
			standIn.reply(fenceFrame, bus.RelayReplyDone)
			requireUnsettledBefore(t, rig.consumers, row.sessionID, bandSeq, fenceSeq)
			standIn.reply(sent, row.answer)
			for send := 2; send <= row.sends; send++ {
				again := standIn.receive(t, 1)[0]
				requireFrames(t, []relayedFrame{again}, notice)
				window.require(t, rig.consumers, row.sessionID)
				if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); again.seq != bandSeq || delivered != strconv.Itoa(send) {
					t.Errorf("the notice sent again after the session's %s carries stream sequence %d and %s %q, want the message's own %d and delivery %d",
						row.answer, again.seq, bus.RelayHeaderDelivered, delivered, bandSeq, send)
				}
				standIn.reply(again, bus.RelayReplyReceived)
				sent = again
			}
			if floor := ackFloorOf(t, rig.consumers, row.sessionID); floor >= bandSeq {
				t.Errorf("before the session's done the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, bandSeq)
			}
			standIn.reply(sent, bus.RelayReplyDone)
			rig.requireSettledBeforeFence(t, standIn, row.sessionID, bandSeq)
			rig.noneThroughMarker(t, standIn, row.sessionID)
			requireTooLargeLines(t, rig, row.sessionID, banded, bandSeq, row.sends)
		})
	}
}

// A notice of a message with a holder epoch names it on every send, a redelivery included, until an
// edge socket answers that the notice is not the one it builds (notice_not_canonical): from then on,
// after a restart of the relay too, it sends the message's notice as a build before the epoch makes
// it. A session's own nak and an edge that could not read the stream each have it sent again with its epoch, and so does a
// session's own nak that carries the edge's marks, since only a reply on the edge's subjects is an
// edge's answer (relayAnswerOf). Controls: a relay that leaves the epoch out on each delivery after
// the first fails those three rows, and one that reads the marks on any reply subject the last.
func TestANoticeNamesItsHolderEpochUntilAnEdgeRefusesThatForm(t *testing.T) {
	t.Parallel()
	const epoch = 7
	edgeAnswers := func(reason string) func(*sessionStandIn, relayedFrame) {
		return func(standIn *sessionStandIn, frame relayedFrame) {
			held := &natsgo.Msg{Subject: frame.msg.Reply, Header: natsgo.Header{}, Data: []byte(bus.RelayReplyNak)}
			held.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
			held.Header.Set(relayHeaderAnswerReason, reason)
			held.Header.Set(relayHeaderWithheld, "true")
			if err := standIn.conn.PublishMsg(held); err != nil {
				standIn.t.Errorf("answer the notice as an edge socket that holds it: %v", err)
			}
		}
	}
	for _, row := range []struct {
		name, sessionID string
		refuse          func(*sessionStandIn, relayedFrame)
		edge, older     bool
		role, scope     string
	}{
		{"a session's nak", "ses_notice_epoch_naked",
			func(standIn *sessionStandIn, frame relayedFrame) {
				standIn.reply(frame, bus.RelayReplyNak)
			}, false, false, "", ""},
		{"a session's nak with that edge's marks", "ses_notice_epoch_marked", edgeAnswers(withheldNoticeNotCanonical), false, false, "", ""},
		{"an edge that could not read the stream", "ses_notice_epoch_unread", edgeAnswers(withheldNoticeUnread), true, false, "", ""},
		{"an edge that builds another notice", "ses_notice_epoch_refused", edgeAnswers(withheldNoticeNotCanonical), true, true, "", ""},
		{"such an edge, and a role frame whose role and origin name a project", "ses_notice_epoch_refused_role", edgeAnswers(withheldNoticeNotCanonical), true, true, "PRIV.notice-epoch", ""},
		{"such an edge, and a role frame whose origin alone names a project", "ses_notice_epoch_refused_scope", edgeAnswers(withheldNoticeNotCanonical), true, true, "notice-epoch", contracts.RoleTopicPrefix + "PRIV.notice-epoch"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := newNoticeAckWindow(t)
			var grant *edgeGrant
			if row.edge {
				grant = testEdgeGrant(t, metrics.New())
			}
			rig, _ := newRelayRigUnownedOnFakeClockAs(t, grant)
			window.configure(rig.relays)
			shortenEdgeNakLadder(rig.relays)
			rig.relays.setOwned(endlessTerm())
			agent := contracts.LegacyAgentSubject(row.sessionID)
			standIn := startSessionStandIn(t, rig.url, row.sessionID, nil)
			rig.subscribe(t, consumerRegistration(row.sessionID, "epoch-1"))
			window.require(t, rig.consumers, row.sessionID)
			origin := ""
			if row.role != "" {
				origin = contracts.RoleTopicPrefix + "PRIV.notice-epoch"
				rig.post(t, "/v1/roles/set", `{"session_id":"`+row.sessionID+`","role":"`+row.role+`"}`)
			}
			_, bandSeq := storeSizedFrom(t, rig, agent, origin, int(rig.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) {
				item.HolderEpoch = new(int64(epoch))
				if row.role != "" {
					item.Topic, item.Role = contracts.RoleTopicPrefix+row.role, row.role
				}
			})

			first := standIn.receive(t, 1)[0]
			if first.seq != bandSeq || first.item.Source != "envoy" || first.item.HolderEpoch == nil || *first.item.HolderEpoch != epoch {
				t.Fatalf("the first send is %+v at sequence %d, want the notice of the message at %d naming the holder epoch %d", first.item, first.seq, bandSeq, epoch)
			}
			if scope := first.msg.Header.Get(scopeSubjectHeader); scope != row.scope {
				t.Fatalf("UNKNOWN: the notice names scope %q, want %q, so the row does not test its case", scope, row.scope)
			}
			row.refuse(standIn, first)
			again := standIn.receive(t, 1)[0]
			if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); again.seq != bandSeq || delivered == "1" {
				t.Fatalf("UNKNOWN: the second send is delivery %s of sequence %d, not a later delivery of the message at %d, so the row tests nothing", delivered, again.seq, bandSeq)
			}
			want := first.item
			want.IssuedAt = again.item.IssuedAt
			if row.older {
				want.HolderEpoch = nil
			}
			if !reflect.DeepEqual(again.item, want) {
				t.Errorf("the second send of the notice is %+v, want %+v", again.item, want)
			}
			if scope := again.msg.Header.Get(scopeSubjectHeader); scope != row.scope {
				t.Errorf("the second send of the notice names scope %q, want %q as the first did", scope, row.scope)
			}
			if row.older {
				standIn.reply(again, bus.RelayReplyNak)
				again = standIn.receive(t, 1)[0]
				if want.IssuedAt = again.item.IssuedAt; again.seq != bandSeq || !reflect.DeepEqual(again.item, want) {
					t.Errorf("after the session's own nak of the older form the notice is %+v at sequence %d, want %+v at %d: the relay sends no form that the edge refused", again.item, again.seq, want, bandSeq)
				}
				rig.subscribe(t, consumerRegistration(row.sessionID, "epoch-2"))
				again = standIn.receive(t, 1)[0]
				delivered := again.msg.Header.Get(bus.RelayHeaderDelivered)
				if want.IssuedAt = again.item.IssuedAt; again.seq != bandSeq || delivered != "1" || !reflect.DeepEqual(again.item, want) {
					t.Errorf("after a restart of the relay the notice is %+v at sequence %d, delivery %s, want %+v at %d, delivery 1", again.item, again.seq, delivered, want, bandSeq)
				}
			}
			standIn.reply(again, bus.RelayReplyReceived)
			standIn.reply(again, bus.RelayReplyDone)
			rig.requireSettledBeforeFence(t, standIn, row.sessionID, bandSeq)
			rig.noneThroughMarker(t, standIn, row.sessionID)
		})
	}
}

// A hand-over raises the message's delivery count with no edge refusing its notice, so the next relay
// sends the second delivery's notice with the holder epoch. Control: as above.
func TestAHandedOverNoticeNamesItsHolderEpoch(t *testing.T) {
	t.Parallel()
	const sessionID, epoch = "ses_notice_epoch_handover", 7
	rig, _ := newRelayRigOnFakeClock(t, newNoticeAckWindow(t).configure)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	storeSized(t, rig, contracts.LegacyAgentSubject(sessionID), int(rig.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) { item.HolderEpoch = new(int64(epoch)) })
	first := standIn.receive(t, 1)[0]
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.relays.clearOwned(nil)
	requireWholeRelayHandOver(t, rig, sessionID, 1)
	pull := openNextOwnerPull(t, rig.consumers, sessionID)
	defer pull.Stop()
	ctx := testwait.Context(t)
	msg, err := pull.Next(ctx)
	if err != nil || msg.StreamSeq != first.seq || msg.Delivered != 2 {
		t.Fatalf("UNKNOWN: the next relay was delivered sequence %d (delivery %d), %v; want %d as delivery 2, so the test tests nothing", msg.StreamSeq, msg.Delivered, err, first.seq)
	}
	run := &relayRun{sessionID: sessionID}
	frame := &relayFrame{run: run, reply: bus.SessionReplySubject(rig.relays.inbox, sessionID), streamID: rig.streamID(t), whole: &relayToken{}}
	if _, err := rig.relays.sendFrame(ctx, run, msg, frame, nil); err != nil {
		t.Fatalf("send the handed-over message: %v", err)
	}
	again := standIn.receive(t, 1)[0]
	want := first.item
	want.IssuedAt = again.item.IssuedAt
	if want.HolderEpoch == nil || *want.HolderEpoch != epoch || !reflect.DeepEqual(again.item, want) {
		t.Errorf("after the hand-over the notice is %+v, want the first, %+v, naming the holder epoch %d", again.item, first.item, epoch)
	}
}

func TestANoticeThatCannotBeSentLeavesTheMessageUnacknowledged(t *testing.T) {
	t.Parallel()
	const limit = 512
	url := testnats.URL(t)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, []bus.ConnectOption{bus.WithMaxPayloadCap(limit)})
	rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.setOwned(endlessTerm())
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
	}, nil); err != nil {
		t.Fatalf("publish the marker on the relay's own connection: %v", err)
	}
	standIn.noneBefore(t, marker)
}

type unmarkedNoticeRig struct {
	*outcomeRig
	standIn   *sessionStandIn
	sessionID string
	seq       uint64
	first     relayedFrame
}

func newUnmarkedNoticeRig(t *testing.T, sessionID string) unmarkedNoticeRig {
	t.Helper()
	agent := contracts.LegacyAgentSubject(sessionID)
	item := listenerTestEnvelope(agent, "relay-too-large-"+id.New())
	item.PayloadSummary = strings.Repeat("s", 4096)
	data := marshalListenerEnvelope(t, item)
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	streamID, next := nextStreamSeq(t, client)
	plainWidest, markedNarrowest := frameHeaderBounds(agent, next, streamID)
	var limit int64
	for range 2 {
		bare, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: next, Subject: agent, Data: data}, streamID, int64(len(data))+plainWidest, limit, relayNoticeTestIssuedAt).bareNotice()
		if err != nil {
			t.Fatalf("build the message's bare notice: %v", err)
		}
		limit = int64(len(bare.data)) + (plainWidest+markedNarrowest)/2
	}
	rig := cappedNoticeRig(t, client, url, limit)
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)

	seq, plain, marked := storeFramed(t, client, agent, streamID, data)
	msg := bus.SessionMessage{StreamSeq: seq, Subject: agent, Data: data}
	_, _, plainErr := newTooLargeMessage(msg, streamID, int64(len(data))+plain, limit, relayNoticeTestIssuedAt).fitting(limit - plain)
	_, _, markedErr := newTooLargeMessage(msg, streamID, int64(len(data))+marked, limit, relayNoticeTestIssuedAt).fitting(limit - marked)
	if int64(len(data))+plain <= limit || plainErr != nil || !errors.Is(markedErr, errRelayNoticeTooLarge) {
		t.Fatalf("UNKNOWN: against %d bytes the message's %d bytes under %d header bytes, or %d with the gap mark, have a notice whose unmarked frame says %v and marked frame %v: want the message's frame too large, its notice fitting unmarked and not marked",
			limit, len(data), plain, marked, plainErr, markedErr)
	}
	first := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{first}, noticeEventOf(t, rig.relayRig, seq))
	return unmarkedNoticeRig{outcomeRig: rig, standIn: standIn, sessionID: sessionID, seq: seq, first: first}
}

func (r unmarkedNoticeRig) requireLateDoneCounted(t *testing.T) {
	t.Helper()
	fenceID := r.sessionID + "_fence"
	r.standIn.reply(r.first, bus.RelayReplyDone)
	fenceIn := startSessionStandInOn(t, r.standIn.conn, fenceID, nil)
	r.register(t, fenceID)
	fenceItem, fenceSeq := r.storeEvent(t, contracts.LegacyAgentSubject(fenceID))
	fence := fenceIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{fence}, fenceItem)
	fenceIn.reply(fence, bus.RelayReplyDone)
	awaitAcked(t, r.consumers, fenceID, fenceSeq)
	requireCounts(t, r.met, outcomeCounts{refusedOutcome: 1, tooLargeRefusal: 1, doneOutcome: 1})
	if view, _ := r.relayOf(r.sessionID); slices.Contains(view.identities, r.seq) {
		t.Fatalf("after the done to the earlier notice the relay's record holds the message at %d among %v, want it settled", r.seq, view.identities)
	}
}

// Notices that cannot be sent leave the reply tokens of an earlier notice the session holds among
// the four a forget keeps of a message (relayForgottenTokensKept): a failed publish keeps neither
// its frame's token nor its notice's (framePublishFailed marks the frame unsent, noticeUnsent), so
// after four failed notices the session's done to the earlier one counts the message's refusal
// under too_large once and settles the message in the relay's record. Four, because the earlier
// frame's token and its notice's are the oldest two kept: keeping each failed frame's token would
// push out the notice's at the fourth failure, and keeping each failed frame's and notice's tokens
// at the second.
//
// The relay's connection takes frames of up to limit bytes, which leaves the message's bare notice
// room in a frame without a gap mark, whatever the width of the stored time the frame carries, and
// none in a frame with a repository gap mark. The first notice goes out unmarked, and the session
// answers it received. The relay then owes the session a repository gap mark (owedRepositoryGap),
// and a registration of a new delivery epoch hands the run over, which forgets the notice's two
// tokens; the next run meets the message under the mark, so its notice does not fit, nor do those
// of its three retries. A second session's frame, answered done on the same connection after the
// late done, shows the relay read that done; that session registers only then, so no deadline of
// its registration is among the controlled clock's timers the row waits for.
func TestAnEarlierNoticesLateDoneCountsAfterFourNoticesThatCannotBeSent(t *testing.T) {
	t.Parallel()
	r := newUnmarkedNoticeRig(t, "ses_too_large_failed_notices")
	r.standIn.reply(r.first, bus.RelayReplyReceived)

	oweRepositoryGap(r.relays, r.sessionID)
	r.subscribe(t, consumerRegistration(r.sessionID, "epoch-2"))
	retry := relayRetryFirst
	for failed := 1; failed <= 4; failed++ {
		awaitNoticeRefusals(t, r.relayRig, r.sessionID, failed)
		at := r.fake.Now().Add(retry)
		r.fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry after failed publish %d", failed), at)
		if failed < 4 {
			r.fake.Set(at)
		}
		retry *= 2
	}
	r.requireLateDoneCounted(t)
}

// A pause probe whose notice cannot be sent keeps the reply token of the earlier notice the
// session holds: that notice reached the session, so sendFrame drops a notice token at the failure
// only where it registered that token for the probe's own copy (noticeUnsent, fresh), and the
// forget of the rewind that follows keeps the earlier notice's token, through which the session's
// late done counts the message's refusal under too_large once and settles the message.
//
// The relay's connection is the row above's. The first notice goes out unmarked, and the session
// leaves it unanswered, so the relay pauses on it. The relay then owes the session a repository gap
// mark, and the probe at the end of the pause backoff resends the message under the mark
// (probeNATS): neither its frame nor its notice fits, so the probe rewinds (relayRewindSendFailed).
// The pass after the rewind fails the same way and waits out its retry. The second session of the
// row above registers after the late done here too. Control: a failed notice that drops its frame's
// notice token whether or not it registered it.
func TestAProbeWhoseNoticeCannotBeSentKeepsTheTokenOfTheNoticeTheSessionHolds(t *testing.T) {
	t.Parallel()
	r := newUnmarkedNoticeRig(t, "ses_too_large_probe_held_notice")
	awaitSessionConsumerStored(t, r.harness.client.Conn, r.sessionID)
	expireReceiptWait(t, r.fake)
	backoff := r.fake.Now().Add(relayPauseFirst)
	r.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	oweRepositoryGap(r.relays, r.sessionID)
	r.fake.Set(backoff)
	awaitNoticeRefusals(t, r.relayRig, r.sessionID, 1)
	r.fake.AwaitArmedAt(t, "the relay's retry after the pass after the rewind failed", r.fake.Now().Add(relayRetryFirst))
	requireRewinds(t, r.relayRig, r.sessionID, relayRewindSendFailed.String())
	r.requireLateDoneCounted(t)
}

// A pause probe whose notice cannot be sent leaves no reply token of that notice kept: the notice
// reached no session, so sendFrame drops the token it registered for it when its publish fails
// (noticeUnsent), and the forget of the rewind that follows keeps the token of the whole frame
// the session did receive and none of the notice's.
//
// The session leaves the message's whole frame unanswered, so the relay pauses on it. The server's
// max payload then falls below the notice's headers, and the probe at the end of the pause backoff
// resends the message (probeNATS): neither its frame nor its notice fits, so the probe rewinds
// (relayRewindSendFailed), and the rewind's forget names the message. The pass after the rewind
// fails the same way and waits out its retry, so the relay's token maps hold still when the row
// reads them.
func TestAProbeWhoseNoticeCannotBeSentKeepsNoTokenOfTheNotice(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_too_large_probe_notice"
	rig := newNoticeOutcomeRig(t, newNoticeAckWindow(t), nil)
	limit := limitFrames(rig.relays)
	_, lines := withRelayLog(t, rig)
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)

	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	whole := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{whole}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, rig.fake)
	backoff := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	limit.Store(1)
	rig.fake.Set(backoff)

	forgets := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID}, 1)
	if forgets[0]["cause"] != string(relayForgetPause) || !slices.Equal(recordSeqs(t, forgets[0]), []uint64{seq}) {
		t.Fatalf("the rewind wrote the forget record %v, want cause pause naming %d", forgets[0], seq)
	}
	awaitNoticeRefusals(t, rig.relayRig, sessionID, 1)
	rig.fake.AwaitArmedAt(t, "the relay's retry after the pass after the rewind failed", rig.fake.Now().Add(relayRetryFirst))
	requireRewinds(t, rig.relayRig, sessionID, relayRewindSendFailed.String())
	if live, kept := rig.tokenHeld(whole); live || !kept {
		t.Fatalf("after the rewind the whole frame's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}
	rig.relays.framesMu.Lock()
	var kept, mapped []string
	for token, receipt := range rig.relays.forgotten {
		if receipt.notice && receipt.identity != nil && receipt.identity.key.seq == seq {
			kept = append(kept, token)
		}
	}
	for notice, frameToken := range rig.relays.noticeFrames {
		if frame := rig.relays.frames[frameToken]; frame == nil || frame.streamSeq == seq {
			mapped = append(mapped, notice)
		}
	}
	rig.relays.framesMu.Unlock()
	if len(kept) != 0 || len(mapped) != 0 {
		t.Fatalf("after the rewind the relay keeps the notice tokens %v of the message at %d and maps the notice tokens %v to frames of it, want none: the probe's notice reached no session", kept, seq, mapped)
	}
}

func frameHeaderBytes(subject string, seq uint64, streamID string, storedAt time.Time, marked bool) int64 {
	return int64(bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, seq, streamID, 1, storedAt, marked, bus.RelayGapRepositoryWithheld)}))
}

func frameHeaderBounds(subject string, seq uint64, streamID string) (plainWidest, markedNarrowest int64) {
	return frameHeaderBytes(subject, seq, streamID, time.Date(2026, time.January, 1, 0, 0, 0, 123456789, time.UTC), false),
		frameHeaderBytes(subject, seq, streamID, time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), true)
}

func nextStreamSeq(t *testing.T, client *bus.Client) (string, uint64) {
	t.Helper()
	streamID, last, err := client.StreamIDAndLastSequence(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	return streamID, last + 1
}

func cappedNoticeRig(t *testing.T, client *bus.Client, url string, limit int64) *outcomeRig {
	t.Helper()
	consumers := newSessionConsumerRigWithConnections(t, client, url, url, nil, []bus.ConnectOption{bus.WithMaxPayloadCap(limit)})
	rig := outcomeRigOver(relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	newNoticeAckWindow(t).configure(rig.relays)
	return rig
}

func storeFramed(t *testing.T, client *bus.Client, subject, streamID string, data []byte) (seq uint64, plain, marked int64) {
	t.Helper()
	ack, err := client.JS().Publish(subject, data)
	if err != nil {
		t.Fatalf("store the message on %s: %v", subject, err)
	}
	stored, err := client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the message at stream sequence %d: %v", ack.Sequence, err)
	}
	return ack.Sequence, frameHeaderBytes(subject, ack.Sequence, streamID, stored.Time, false), frameHeaderBytes(subject, ack.Sequence, streamID, stored.Time, true)
}

func awaitNoticeRefusals(t *testing.T, rig *relayRig, sessionID string, n int) {
	t.Helper()
	lines := testwait.Until(t, fmt.Sprintf("the relay to fail its publish of the message %d times", n), func() ([]map[string]any, bool) {
		lines := rig.logLines(t, "session relay could not publish a frame; restarting at the ack floor", sessionID)
		return lines, len(lines) >= n
	})
	if text, _ := lines[n-1]["error"].(string); !strings.Contains(text, errRelayNoticeTooLarge.Error()) {
		t.Fatalf("failed publish %d of the message says %q, want the refusal of its notice under the gap mark (%q)", n, text, errRelayNoticeTooLarge)
	}
}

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
		registerPastItsStart(t, rig, sessionID)
		maxPayload := int(rig.harness.client.Conn.MaxPayload())
		banded, bandSeq := storeSized(t, rig, agent, maxPayload)
		rig.relays.setOwned(endlessTerm())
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

func registerPastItsStart(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	registerPastItsStartAs(t, rig, consumerRegistration(sessionID, "epoch-1"))
}

func registerPastItsStartAs(t *testing.T, rig *relayRig, registration string) {
	t.Helper()
	start := rig.subscribe(t, registration)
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
}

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

func noticeEventOf(t *testing.T, rig *relayRig, seq uint64) contracts.Envelope {
	t.Helper()
	data, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: "x", Data: []byte("{}")}, rig.streamID(t), 0, 0, relayNoticeTestIssuedAt).fitting(1 << 20)
	if err != nil {
		t.Fatalf("build the notice the relay would send for stream sequence %d: %v", seq, err)
	}
	var notice contracts.Envelope
	if err := json.Unmarshal(data, &notice); err != nil {
		t.Fatalf("decode that notice: %v", err)
	}
	return notice
}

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

func TestTheLargestMessageTheRouteAcceptsIsRelayedWholeAndOneBytePastIs413(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const sessionID = "ses_accepted_relays"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	largest := maxPayload - bus.RelayFrameHeaderBytes(agent)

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

func TestARoleSendWhoseForwardCouldNotBeRelayedWholeIs413(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	withPublishRoute(t, rig.deps)
	const holder, role = "ses_role_forward_bound", "forward-bound-holder"
	topic := contracts.RoleTopicPrefix + role
	standIn := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`)
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	largest := maxPayload - bus.RelayFrameHeaderBytes(contracts.LegacyAgentSubject(holder))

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

// A frame whose publish failed reached no session, so the relay keeps none of its reply tokens
// (framePublishFailed), but it still holds the message the consumer delivered for it: a hand-over
// that follows, as when the run's cancellation is what failed the publish, gives that message back
// with the run's other frames (release), so the next owner does not wait out the acknowledgement
// wait for it. Control: a failed publish that drops the frame from the run's outstanding frames
// gives nothing back.
func TestAFrameWhosePublishFailedIsGivenBackAtTheHandOver(t *testing.T) {
	t.Parallel()
	const token, seq = "failed", 7
	rig := newFloorRig(time.Unix(1, 0))
	acker := &countingAcker{}
	frame := &relayFrame{run: rig.run, acker: acker, streamID: floorStream, streamSeq: seq, relay: rig.run.relay, whole: &relayToken{name: token}}
	rig.relays.framesMu.Lock()
	rig.relays.frames = map[string]*relayFrame{token: frame}
	rig.run.outstanding = map[string]*relayFrame{token: frame}
	rig.relays.frameRecordedLocked(frame, bus.SessionMessage{Subject: "notifications.agent.ses_floor", StreamSeq: seq, Delivered: 1, StoredAt: presenceStoredAt(seq)})
	rig.relays.framesMu.Unlock()

	rig.relays.framePublishFailed(frame)
	left := rig.relays.takeLeft(rig.run)
	returned, err := rig.relays.release(rig.run.sessionID, rig.relays.forget(rig.run, relayForgetHandOver), left)
	if err != nil || returned != 1 || acker.naks.Load() != 1 {
		t.Fatalf("the hand-over after the failed publish gave back %d messages (%d naks, error %v), want the failed frame's message", returned, acker.naks.Load(), err)
	}
	if _, kept := rig.relays.forgotten[token]; kept {
		t.Fatalf("the relay kept the reply token %s of a frame that reached no session", token)
	}
}

// A role frame too large to publish reaches its holder as the relay's notice, and the notice
// carries the frame's holder_epoch beside its role mark, as every role frame to a holder carries
// the epoch of the claim it was forwarded under. No route stores such a frame for a waiting sender
// (the row above answers it 413), and the stream keeps no role lane, so the row stores the forward
// itself, of the server's max payload to the byte, where a forwarded role frame stands: on the
// holder's own agent subject, on the role's lane, with the role mark and the epoch of the holder's
// claim (envelopeHolderEpoch). The claim names the holder, so the relay sends the frame rather than
// copy it away (takeOverCheckedFrame), and the publish refuses it for its size.
func TestTheNoticeOfARoleFrameTooLargeToPublishCarriesItsHolderEpoch(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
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
