package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const relayTooLargeLine = "session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message"

const relayPausedPrefix = "session relay paused: the session answered no frame"

const nearLimitFeedRole = "legion-tt-controller"

type nearLimitFeed struct {
	item      contracts.Envelope
	stored    *natsgo.RawStreamMsg
	size      int
	textBytes int
}

func storeNearLimitFeed(t *testing.T, rig *relayRig, agent string, limit int) nearLimitFeed {
	t.Helper()
	item := contracts.Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41",
		Topic: contracts.RoleTopicPrefix + nearLimitFeedRole, DedupeKey: contracts.RoleForwardDedupePrefix + "dispatch-41",
		IssuedAt: 1767225600000, TraceID: "dispatch-41", PayloadSummary: "TT controller feed: Created TT-1",
	}
	msg := &natsgo.Msg{Subject: agent, Header: natsgo.Header{
		natsgo.ExpectedStreamHdr: {bus.Stream},
		natsgo.MsgIdHdr:          {bus.ForwardMsgID(item.DedupeKey, agent)},
	}}
	return storeNearLimitFeedOn(t, rig, msg, item, limit)
}

func storeNearLimitFeedOn(t *testing.T, rig *relayRig, msg *natsgo.Msg, item contracts.Envelope, limit int) nearLimitFeed {
	t.Helper()
	const payload = `{"id":41,"issue_key":null,"artifact_id":null,"project":"TT","seq":1,"type":"controller.feed","actor":{"kind":"system","id":"controller-feed"},"notify":true,"created_at":"2026-01-01T00:00:00Z","quiet":false,"payload":{"project":"TT","write":{"event_type":"issue.created","event_id":40,"actor":{"kind":"user","id":"alice"}},"changes":[{"kind":"created","issue":"TT-1","title":"Test issue"},{"kind":"membership","issue":"TT-1","priority":"board"}],"text":%q}}`
	const prefix = "Created TT-1\n界 "
	padding := bandText(t, func(text string) int {
		item.Payload = fmt.Sprintf(payload, prefix+text)
		msg.Data = marshalListenerEnvelope(t, item)
		return bus.MessageBytes(msg)
	}, limit-1)
	ack, err := rig.harness.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store the full %d-byte feed: %v", bus.MessageBytes(msg), err)
	}
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the stored feed at sequence %d: %v", ack.Sequence, err)
	}
	if !bytes.Equal(stored.Data, msg.Data) {
		t.Fatalf("the stored feed at sequence %d differs from the full envelope", ack.Sequence)
	}
	return nearLimitFeed{item: item, stored: stored, size: bus.MessageBytes(msg), textBytes: len(prefix) + len(padding)}
}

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
		warnings := edgeSessionLogLines(rig.harness.logs.String(), "WARN", relayTooLargeLine, sessionID)
		if len(warnings) != 1 || warnings[0]["event_id"] != large.EventID || warnings[0]["stream_seq"] != float64(largeSeq) {
			t.Errorf("the relay wrote %+v, want one WARN %q naming event %s at stream sequence %d", warnings, relayTooLargeLine, large.EventID, largeSeq)
		}
		if n := len(edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayPausedPrefix, sessionID)); n != 0 {
			t.Errorf("the relay paused the session %d times; want none, the session having answered the notice as any frame:\n%s", n, rig.harness.logs.String())
		}
		requireTooLargePayload(t, first, large, agent, largeSeq, limit-64, int64(limit))
	})

	t.Run("a stored controller feed is relayed once as a quiet manifest", func(t *testing.T) {
		const sessionID = "ses_near_limit_feed"
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		window.require(t, rig.consumers, sessionID)
		opened, openedSeq := rig.storeEvent(t, agent)
		answered := standIn.receive(t, 1)
		requireFrames(t, answered, opened)
		for _, reply := range answerDone(answered[0]) {
			standIn.reply(answered[0], reply)
		}
		awaitAcked(t, rig.consumers, sessionID, openedSeq)
		grantRoleClaim(t, rig.mux, sessionID, nearLimitFeedRole, "", false)
		feed := storeNearLimitFeed(t, rig, agent, limit)
		item, stored, textBytes := feed.item, feed.stored, feed.textBytes
		seq := stored.Sequence
		first := standIn.receive(t, 1)[0]
		headerBytes := bus.MessageBytes(&natsgo.Msg{Header: first.msg.Header})
		relayBytes := len(stored.Data) + headerBytes
		t.Logf("NATS limit %d, stored feed %d (%d envelope + %d storage headers), full relay %d (%d relay headers), delivered frame %d, feed text %d bytes",
			limit, feed.size, len(stored.Data), feed.size-len(stored.Data), relayBytes, headerBytes, bus.MessageBytes(first.msg), textBytes)
		if relayBytes <= limit {
			t.Fatalf("the full relay would fit: %d bytes against the NATS limit of %d", relayBytes, limit)
		}
		if first.item.Source == "envoy" {
			requireTooLargePayload(t, first, item, item.Topic, seq, len(stored.Data), int64(limit))
			for _, reply := range answerDone(first) {
				standIn.reply(first, reply)
			}
			awaitAcked(t, rig.consumers, sessionID, seq)
			t.Fatalf("stored controller.feed %s became a generic size notice", item.EventID)
		}
		if got := first.item; first.seq != seq || got.EventID != item.EventID || got.Source != item.Source ||
			got.SourceEventID != item.SourceEventID || got.DedupeKey != item.DedupeKey || got.Topic != item.Topic ||
			got.PayloadSummary != item.PayloadSummary || got.TraceID != item.TraceID {
			t.Fatalf("relayed sequence %d and envelope %.512s do not match the stored feed %s at sequence %d",
				first.seq, first.msg.Data, item.EventID, seq)
		}
		var manifest struct {
			ID      int    `json:"id"`
			Type    string `json:"type"`
			Project string `json:"project"`
			Actor   struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
			Quiet   bool                       `json:"quiet"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(first.item.Payload), &manifest); err != nil {
			t.Fatalf("decode the relay manifest: %v", err)
		}
		var parts struct {
			Changes   int `json:"changes"`
			TextBytes int `json:"text_bytes"`
		}
		if err := json.Unmarshal(manifest.Payload["parts"], &parts); err != nil {
			t.Fatalf("decode the relay manifest parts: %v", err)
		}
		if manifest.ID != 41 || manifest.Type != "controller.feed" || manifest.Project != "TT" ||
			manifest.Actor.Kind != "system" || manifest.Actor.ID != "controller-feed" || !manifest.Quiet ||
			len(manifest.Payload) != 2 || string(manifest.Payload["project"]) != `"TT"` ||
			parts.Changes != 2 || parts.TextBytes != textBytes {
			t.Fatalf("invalid quiet manifest for two changes and %d text bytes: %.512s", textBytes, first.item.Payload)
		}
		withHeldRelayFrame(t, rig, first, func(held *relayFrame) {
			if held.reply != first.msg.Reply || held.noticeReply != "" || held.streamSeq != seq {
				t.Fatalf("manifest reply %q does not identify the normal frame for stored sequence %d", first.msg.Reply, seq)
			}
		})
		marker := rig.noneThroughMarker(t, standIn, sessionID)
		for _, reply := range answerDone(marker) {
			standIn.reply(marker, reply)
		}
		requireUnsettledBefore(t, rig.consumers, sessionID, seq, marker.seq)
		for _, reply := range answerDone(first) {
			standIn.reply(first, reply)
		}
		awaitAcked(t, rig.consumers, sessionID, marker.seq)
	})

	t.Run("the replacement controller receives the same feed from a full unacknowledged original", func(t *testing.T) {
		rig := newDelivererRig(t)
		const previous, next = "ses_p", "ses_feed_replacement"
		old := startSessionStandIn(t, rig.url, previous, answerReceived)
		rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
		rig.claim(t, previous, nearLimitFeedRole, "")
		agent := contracts.LegacyAgentSubject(previous)
		limit := int(rig.harness.client.Conn.MaxPayload())
		feed := storeNearLimitFeed(t, rig.relayRig, agent, limit)
		item, seq := feed.item, feed.stored.Sequence

		kept := item
		kept.DedupeKey = "agent.takeover." + strings.Repeat("f", 32)
		header := natsgo.Header{
			natsgo.MsgIdHdr:     {fmt.Sprintf("dispatch-41:%s:frame:%d", bus.KeptRoleSubject(nearLimitFeedRole), seq)},
			bus.KeptSinceHeader: {fmt.Sprint(feed.stored.Time.UnixMilli())},
		}
		copyData := marshalListenerEnvelope(t, kept)
		headerBytes := bus.MessageBytes(&natsgo.Msg{Header: header})
		copyBytes := len(copyData) + headerBytes
		t.Logf("NATS limit %d, original storage %d, full takeover copy without the origin header %d (%d envelope + %d headers)",
			limit, feed.size, copyBytes, len(copyData), headerBytes)
		if copyBytes <= limit {
			t.Fatalf("a full takeover copy would fit: %d bytes against the NATS limit of %d", copyBytes, limit)
		}
		first := old.receive(t, 1)[0]
		if first.item.EventID != item.EventID || first.item.Source != item.Source || first.item.Payload == item.Payload {
			t.Fatalf("the predecessor received %.512s, want the relay manifest for %s", first.msg.Data, item.EventID)
		}
		info, err := rig.consumers.Info(testwait.Context(t), previous)
		if err != nil {
			t.Fatal(err)
		}
		if first.seq != seq || info.AckFloor.Stream >= seq || info.NumAckPending == 0 {
			t.Fatalf("feed %s at sequence %d is not pending on its predecessor: received %d, ack floor %d, pending %d",
				item.EventID, seq, first.seq, info.AckFloor.Stream, info.NumAckPending)
		}
		old.close()

		replacement := startSessionStandIn(t, rig.url, next, answerDone)
		rig.subscribe(t, consumerRegistration(next, "epoch-1"))
		rig.claim(t, next, nearLimitFeedRole, "")
		received := replacement.collect(t, 1, listenerWaitBound(t))[0]
		if got := received.item; got.EventID != item.EventID || got.SourceEventID != item.SourceEventID ||
			got.Source != item.Source || got.Topic != item.Topic || got.Payload != first.item.Payload {
			t.Fatalf("replacement received %.512s, want Dispatch feed %s with its original manifest", received.msg.Data, item.EventID)
		}
		retained, err := rig.harness.client.JS().GetLastMsg(bus.Stream, bus.KeptRoleSubject(nearLimitFeedRole))
		if err != nil {
			t.Fatalf("read the manifest on the kept role lane: %v", err)
		}
		retainedBytes := bus.MessageBytes(&natsgo.Msg{Data: retained.Data, Header: retained.Header})
		t.Logf("stored takeover manifest %d (%d envelope + %d stored headers)",
			retainedBytes, len(retained.Data), retainedBytes-len(retained.Data))
		t.Logf("replacement relay frame %d bytes, predecessor relay frame %d bytes", bus.MessageBytes(received.msg), bus.MessageBytes(first.msg))
		awaitAcked(t, rig.consumers, next, received.seq)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, previous)
		returned := startSessionStandIn(t, rig.url, previous, answerDone)
		rig.subscribe(t, consumerRegistration(previous, "epoch-2"))
		rig.awaitAckedThrough(t, previous, seq)
		rig.noneThroughMarker(t, returned, previous)
		rig.noneThroughMarker(t, replacement, next)
	})

	t.Run("the kept lane forwards a manifest when the full successor copy would exceed the limit", func(t *testing.T) {
		rig := newDelivererRig(t)
		const holder = "ses_controller_replacement_with_a_long_session_id"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item := contracts.Envelope{
			EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41",
			Topic: contracts.RoleTopicPrefix + nearLimitFeedRole, DedupeKey: "agent.takeover." + strings.Repeat("f", 32),
			IssuedAt: rig.clock.Now().UnixMilli(), TraceID: "dispatch-41", PayloadSummary: "TT controller feed: Created TT-1",
		}
		subject := bus.KeptRoleSubject(nearLimitFeedRole)
		msg := &natsgo.Msg{Subject: subject, Header: natsgo.Header{
			natsgo.MsgIdHdr:     {"dispatch-41:" + subject + ":frame:1"},
			bus.KeptSinceHeader: {fmt.Sprint(rig.clock.Now().UnixMilli())},
		}}
		limit := int(rig.harness.client.Conn.MaxPayload())
		feed := storeNearLimitFeedOn(t, rig.relayRig, msg, item, limit)
		t.Logf("NATS limit %d, stored full kept copy %d (%d envelope + %d headers)",
			limit, feed.size, len(feed.stored.Data), feed.size-len(feed.stored.Data))

		rig.claim(t, holder, nearLimitFeedRole, "")
		frame := standIn.collect(t, 1, listenerWaitBound(t))[0]
		forward, err := rig.harness.client.JS().GetMsg(bus.Stream, frame.seq)
		if err != nil {
			t.Fatalf("read the successor's broker copy: %v", err)
		}
		if frame.item.EventID != item.EventID || frame.item.SourceEventID != item.SourceEventID ||
			frame.item.Source != item.Source || frame.item.Topic != item.Topic || frame.item.Payload == feed.item.Payload ||
			!bytes.Equal(frame.msg.Data, forward.Data) {
			t.Fatalf("the successor's agent subject must already store the manifest for %s: %.512s", item.EventID, frame.msg.Data)
		}
		frameBytes := bus.MessageBytes(&natsgo.Msg{Data: forward.Data, Header: forward.Header})
		t.Logf("successor broker copy %d (%d envelope + %d headers), relay %d bytes, %d feed text bytes",
			frameBytes, len(forward.Data), frameBytes-len(forward.Data), bus.MessageBytes(frame.msg), feed.textBytes)
		awaitAcked(t, rig.consumers, holder, frame.seq)
		rig.noneThroughMarker(t, standIn, holder)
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
		expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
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
		expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
		requireOnePause(t, rig, sessionID)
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
