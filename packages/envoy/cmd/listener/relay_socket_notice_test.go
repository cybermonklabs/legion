package main

// relay_socket_notice_test.go holds the relay socket's judgment of a frame that claims to be a
// too-large notice (relay_socket_notice.go), on a real in-process bus.

import (
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A relay socket judges a frame that claims to be a too-large notice by the message the stream
// holds, bound by the frame's own headers (relaySocket.noticeVerdict), on a real in-process bus
// whose connection is held to a max payload of 4 KiB (bus.WithMaxPayloadCap), past which the
// message's frame is too large to relay. The notice the relay sends of the message at those headers
// passes. A frame whose headers do not bind one message is held, answered nak and counted nowhere:
// a header missing, named twice or in another case beside its own, sequence 0, a subject the stream
// holds nothing on at that sequence or a wildcard matching the message's, another stream's
// identity, and a sequence the stream holds nothing at. So is a notice of that message whose bytes
// are not the relay's; the relay's notice with its dedupe key spelt twice, or beside a spelling of
// it in another case, which some reader may still read as a notice's; and the relay's notice of a
// message whose frame the max payload takes, which the relay relays as itself and never replaces. A
// message stored to look like a notice and relayed as itself, byte for byte what the stream holds,
// is judged as every frame is and passes on the session's own subject, never held for good; and a
// frame whose source readers disagree on claims no notice and is withheld as every such frame is.
// A notice under the session's agent subject is read at its sequence whatever subject the stream
// stored it on, and taken only where the relay shows that subject as the session's agent subject:
// the relay's notice of a copy on the session's own Dispatch form passes, and a notice at the
// sequence of another session's form copy, or of a copy on the session's agent subject of a
// project, which the relay shows under that subject itself, is held. A frame that shows a form's
// subject is no frame the relay sends, and is withheld, its notice among them. On a stream that
// captures the notice lane, a notice under the session's agent subject at the sequence of a direct
// get's answer aimed at the session's notice lane is withheld as lane_direct_get, naming the
// subject the answer is stored under, and one at the sequence of the listener's notice stored there
// under its writer's id passes (bus.LaneMessageRefusal).
// The holds a socket answers are logged once for the run, which a verified notice ends with a line
// of its own.
func TestARelaySocketJudgesAClaimedNoticeByTheMessageTheStreamHolds(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	addStreamSubject(t, client.JS(), native.NoticePrefix+">")
	if held := client.PayloadLimit(); held != limit {
		t.Fatalf("UNKNOWN: the socket's connection holds sends to %d bytes, want the cap's %d", held, limit)
	}
	const session, other = "ses_socket_claimed_notice", "ses_socket_claimed_other"
	agent := contracts.LegacyAgentSubject(session)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	store := func(subject string, item contracts.Envelope) (uint64, []byte) {
		t.Helper()
		data := marshalListenerEnvelope(t, item)
		ack, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence, data
	}
	headerOf := func(seq uint64) natsgo.Header {
		return bus.RelayFrameHeader(agent, seq, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	}
	// noticeOf is the notice the relay sends of the message of data stored at seq, framed under
	// header, whose Envoy-Subject names the subject the frame shows, on a connection held to limit
	// (relayTooLargeNotice), whether or not its frame is past limit.
	noticeOf := func(seq uint64, data []byte, header natsgo.Header) []byte {
		t.Helper()
		headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
		notice, _, err := relayTooLargeNotice(bus.SessionMessage{StreamSeq: seq, Subject: header.Get(bus.RelayHeaderSubject), Data: data}, streamID,
			int64(len(data))+headerBytes, limit, limit-headerBytes, relayNoticeTestIssuedAt)
		if err != nil {
			t.Fatalf("build the notice of sequence %d: %v", seq, err)
		}
		return notice
	}
	original := listenerTestEnvelope(agent, "socket-claimed-"+id.New())
	original.PayloadSummary = strings.Repeat("s", limit)
	seq, data := store(agent, original)
	header := func(change func(natsgo.Header)) natsgo.Header {
		header := headerOf(seq)
		if change != nil {
			change(header)
		}
		return header
	}
	honest := header(nil)
	if frame := len(data) + bus.MessageBytes(&natsgo.Msg{Header: honest}); frame <= limit {
		t.Fatalf("UNKNOWN: the message reaches the session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", frame, limit)
	}
	notice := func(header natsgo.Header) []byte {
		t.Helper()
		return noticeOf(seq, data, header)
	}
	altered := notice(honest)
	altered = []byte(strings.Replace(string(altered), "a message too large to deliver:", "a message too large to deliver;", 1))
	// respelt is the relay's notice of the message with spelling, a dedupe key of an ordinary
	// message, written before its own dedupe key: a key readers disagree on.
	respelt := func(spelling string) []byte {
		t.Helper()
		own := string(notice(honest))
		respelt := strings.Replace(own, `"dedupe_key":"`, spelling+`"dedupe_key":"`, 1)
		if respelt == own {
			t.Fatalf("UNKNOWN: the notice %.300s names no dedupe key", own)
		}
		return []byte(respelt)
	}
	fitting := listenerTestEnvelope(agent, "socket-fitting-"+id.New())
	fittingSeq, fittingData := store(agent, fitting)
	if frame := len(fittingData) + bus.MessageBytes(&natsgo.Msg{Header: headerOf(fittingSeq)}); frame > limit {
		t.Fatalf("UNKNOWN: the fitting message reaches the session in a frame of %d bytes, past the max payload of %d", frame, limit)
	}
	resembling := listenerTestEnvelope(agent, relayNoticeDedupePrefix+"stored-to-look-like-one")
	resembling.Source = "envoy"
	resemblingSeq, resemblingData := store(agent, resembling)
	// tooLarge is a message on topic whose frame is past limit, as original is.
	tooLarge := func(topic string) contracts.Envelope {
		item := listenerTestEnvelope(topic, "socket-claimed-"+id.New())
		item.PayloadSummary = strings.Repeat("s", limit)
		return item
	}
	ownForm := "notifications.dispatch.agent.PRIV." + session
	formSeq, formData := store(ownForm, tooLarge(contracts.AgentSubject("PRIV", session)))
	otherFormSeq, otherFormData := store("notifications.dispatch.agent.PRIV."+other, tooLarge(contracts.AgentSubject("PRIV", other)))
	projectSeq, projectData := store(contracts.AgentSubject("PRIV", session), tooLarge(contracts.AgentSubject("PRIV", session)))
	shownForm := bus.RelayFrameHeader(ownForm, formSeq, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	// The aimed answer is a direct get of a key of a bucket of the test's own, whose value is past
	// the max payload, with its reply on the session's notice lane: ENVOY_NOTIFICATIONS allows no
	// direct get, and the in-process bus holds no grant that refuses the reply.
	lane := noticeLaneOf(t, "PRIV", session)
	bucket, err := client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "notice_lane_answers"})
	if err != nil {
		t.Fatalf("create the answered bucket: %v", err)
	}
	if _, err := bucket.Put("aimed", marshalListenerEnvelope(t, tooLarge(agent))); err != nil {
		t.Fatalf("write the answered key: %v", err)
	}
	if err := client.Conn.PublishRequest("$JS.API.DIRECT.GET.KV_notice_lane_answers.$KV.notice_lane_answers.aimed", lane, nil); err != nil {
		t.Fatalf("send the direct get aimed at %s: %v", lane, err)
	}
	answer := testwait.Until(t, "the stream to store the direct get's answer on "+lane, func() (bus.StoredMessage, bool) {
		stored, err := client.NextStoredMessage(testwait.Context(t), lane, 1)
		return stored, err == nil
	})
	keptMsg := natsgo.NewMsg(lane)
	keptMsg.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
	keptMsg.Data = marshalListenerEnvelope(t, tooLarge(agent))
	kept, err := client.JS().PublishMsg(keptMsg)
	if err != nil {
		t.Fatalf("store the listener's notice on %s: %v", lane, err)
	}
	doubled := []byte(`{"source":"envoy","source":"agent","dedupe_key":"` + relayNoticeDedupePrefix + `x","topic":"` + agent + `"}`)
	logs := &cmdtest.LockedBuffer{}
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", logs)}, session: session,
		admitted: ciphertoken.Caller{Projects: []string{"PRIV"}}}
	unread, uncanonical := noticeHold(withheldNoticeUnread), noticeHold(withheldNoticeNotCanonical)
	for _, row := range []struct {
		name   string
		header natsgo.Header
		data   []byte
		want   frameVerdict
	}{
		{"the relay's notice of the message at the frame's headers", honest, notice(honest), framePasses()},
		{"a frame naming no stream identity", header(func(h natsgo.Header) { h.Del(bus.RelayHeaderStreamID) }), notice(honest), unread},
		{"a frame naming its stream sequence twice", header(func(h natsgo.Header) { h.Add(bus.RelayHeaderStreamSeq, strconv.FormatUint(seq, 10)) }), notice(honest), unread},
		{"a frame naming its subject in another case beside its own", header(func(h natsgo.Header) { h["envoy-subject"] = []string{agent} }), notice(honest), unread},
		{"a frame naming stream sequence 0", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamSeq, "0") }), notice(honest), unread},
		{"a frame naming another session's subject", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderSubject, contracts.LegacyAgentSubject("ses_socket_other")) }), notice(honest), unread},
		{"a frame naming a wildcard over the message's subject", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderSubject, contracts.AgentTopicPrefix+"*") }), notice(honest), unread},
		{"a frame naming another stream", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamID, strings.Repeat("f", bus.StreamIDBytes)) }), notice(honest), unread},
		{"a frame naming a sequence the stream holds nothing at", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamSeq, strconv.FormatUint(resemblingSeq+100, 10)) }), notice(honest), unread},
		{"a notice of the message whose bytes are not the relay's", honest, altered, uncanonical},
		{"the relay's notice with its dedupe key spelt twice", honest, respelt(`"dedupe_key":"agent.ordinary-copy",`), uncanonical},
		{"the relay's notice with its dedupe key beside a spelling of it in another case", honest, respelt(`"Dedupe_Key":"agent.ordinary-copy",`), uncanonical},
		{"the relay's notice of a message whose frame the max payload takes", headerOf(fittingSeq), noticeOf(fittingSeq, fittingData, headerOf(fittingSeq)), uncanonical},
		{"a message stored to look like a notice, relayed as itself", headerOf(resemblingSeq), resemblingData, framePasses()},
		{"a frame whose source readers disagree on", honest, doubled, frameDrops(withheldAmbiguousKey)},
		{"the relay's notice of the session's own form copy, under the session's agent subject", headerOf(formSeq), noticeOf(formSeq, formData, headerOf(formSeq)), framePasses()},
		{"a notice under the session's agent subject at the sequence of another session's form copy", headerOf(otherFormSeq), noticeOf(otherFormSeq, otherFormData, headerOf(otherFormSeq)), unread},
		{"a notice under the session's agent subject at the sequence of a copy on its agent subject of a project", headerOf(projectSeq), noticeOf(projectSeq, projectData, headerOf(projectSeq)), unread},
		{"a notice of the session's own form copy framed under that form", shownForm, noticeOf(formSeq, formData, shownForm), frameDrops(withheldShownFormSubject)},
		{"a notice under the session's agent subject at the sequence of a direct get's answer aimed at its notice lane", headerOf(answer.Sequence), noticeOf(answer.Sequence, answer.Data, headerOf(answer.Sequence)),
			frameVerdict{action: frameDrop, reason: bus.LaneRefusedDirectGet, storedSubject: lane}},
		{"a notice under the session's agent subject at the sequence of the listener's notice on its notice lane", headerOf(kept.Sequence), noticeOf(kept.Sequence, keptMsg.Data, headerOf(kept.Sequence)), framePasses()},
	} {
		t.Run(row.name, func(t *testing.T) {
			msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: row.header, Data: row.data}
			if verdict, cause := socket.frameVerdict(row.header.Get(bus.RelayHeaderSubject), msg); verdict != row.want {
				t.Fatalf("the socket's verdict = {action %d, reason %q, stored subject %q} (%v), want {action %d, reason %q, stored subject %q}", verdict.action, verdict.reason, verdict.storedSubject, cause, row.want.action, row.want.reason, row.want.storedSubject)
			}
		})
	}

	t.Run("a run of holds is logged once and ended by a verified notice", func(t *testing.T) {
		// A socket that passed the altered notice fails here, not in enqueue, which panics on a socket with no caller.
		msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered}
		if verdict, cause := socket.frameVerdict(agent, msg); verdict != uncanonical {
			t.Fatalf("the socket's verdict on the altered notice = {action %d, reason %q} (%v), want {action %d, reason %q}", verdict.action, verdict.reason, cause, uncanonical.action, uncanonical.reason)
		}
		answers, err := client.Conn.SubscribeSync(bus.RelayReplyPrefix + ">")
		if err != nil {
			t.Fatalf("watch the receipts: %v", err)
		}
		t.Cleanup(func() { _ = answers.Unsubscribe() })
		if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the watch: %v", err)
		}
		for range 2 {
			socket.forward(1, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered})
			answer, err := answers.NextMsgWithContext(testwait.Context(t))
			if err != nil || string(answer.Data) != relayReplyNak {
				t.Fatalf("the socket answered a held notice %v (%v), want nak", answer, err)
			}
		}
		const held, verified = "listener: the relay socket held a notice", "listener: the relay socket verifies its session's notices"
		if lines := edgeSessionLogLines(logs.String(), "WARN", held, session); len(lines) != 1 || lines[0]["reason"] != withheldNoticeNotCanonical {
			t.Fatalf("two held notices logged %v, want one WARN naming %s:\n%s", lines, withheldNoticeNotCanonical, logs.String())
		}
		if verdict, cause := socket.frameVerdict(agent, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: notice(honest)}); verdict != framePasses() {
			t.Fatalf("the relay's own notice after the holds: {action %d, reason %q} (%v), want it passed", verdict.action, verdict.reason, cause)
		}
		if lines := edgeSessionLogLines(logs.String(), "INFO", verified, session); len(lines) != 1 || lines[0]["held"] != float64(2) {
			t.Fatalf("the verified notice logged %v, want one line naming the 2 notices held:\n%s", lines, logs.String())
		}
	})
}
