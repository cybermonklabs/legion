package main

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
)

func TestARelaySocketJudgesAClaimedNoticeByTheMessageTheStreamHolds(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	if held := client.PayloadLimit(); held != limit {
		t.Fatalf("UNKNOWN: the socket's connection holds sends to %d bytes, want the cap's %d", held, limit)
	}
	const session = "ses_socket_claimed_notice"
	agent := contracts.LegacyAgentSubject(session)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	store := func(item contracts.Envelope) (uint64, []byte) {
		t.Helper()
		data := marshalListenerEnvelope(t, item)
		ack, err := client.JS().Publish(agent, data)
		if err != nil {
			t.Fatalf("store a message on %s: %v", agent, err)
		}
		return ack.Sequence, data
	}
	headerOf := func(seq uint64) natsgo.Header {
		return bus.RelayFrameHeader(agent, seq, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	}
	noticeOf := func(seq uint64, data []byte, header natsgo.Header) []byte {
		t.Helper()
		headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
		notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: agent, Data: data}, streamID,
			int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
		if err != nil {
			t.Fatalf("build the notice of sequence %d: %v", seq, err)
		}
		return notice
	}
	original := listenerTestEnvelope(agent, "socket-claimed-"+id.New())
	original.PayloadSummary = strings.Repeat("s", limit)
	seq, data := store(original)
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
	respelt := func(spelling string) []byte {
		t.Helper()
		own := string(notice(honest))
		respelt := strings.Replace(own, `"dedupe_key":"`, spelling+`"dedupe_key":"`, 1)
		if respelt == own {
			t.Fatalf("UNKNOWN: the notice %.300s names no dedupe key", own)
		}
		return []byte(respelt)
	}
	replaced := func(notice []byte, text, with string) []byte {
		t.Helper()
		if strings.Count(string(notice), text) != 1 {
			t.Fatalf("UNKNOWN: the notice %.400s names %s %d times, want once", notice, text, strings.Count(string(notice), text))
		}
		return []byte(strings.Replace(string(notice), text, with, 1))
	}
	const epochText, epochCutText = `"holder_epoch":7,`, `,\"cut\":[\"holder_epoch\"]`
	epoch, noEpoch := int64(7), int64(0)
	stamped := listenerTestEnvelope(agent, "socket-stamped-"+id.New())
	stamped.HolderEpoch, stamped.Payload = &epoch, strings.Repeat("p", limit)
	stampedSeq, stampedData := store(stamped)
	stampedNotice := noticeOf(stampedSeq, stampedData, headerOf(stampedSeq))
	olderStampedNotice := replaced(stampedNotice, epochText, "")
	misstamped := stamped
	misstamped.EventID, misstamped.DedupeKey, misstamped.HolderEpoch = "socket-misstamped-"+id.New(), "socket-misstamped-"+id.New(), &noEpoch
	misstampedSeq, misstampedData := store(misstamped)
	misstampedNotice := noticeOf(misstampedSeq, misstampedData, headerOf(misstampedSeq))
	bareStamped := func(room func(bare, older []byte) int) (header natsgo.Header, bare, older []byte) {
		t.Helper()
		padded := func(padding int) (natsgo.Header, int) {
			header := headerOf(stampedSeq)
			header.Set("Envoy-Test-Padding", strings.Repeat("h", padding))
			return header, bus.MessageBytes(&natsgo.Msg{Header: header})
		}
		forms := func(headerBytes int) (bare, older []byte) {
			message := newTooLargeMessage(bus.SessionMessage{StreamSeq: stampedSeq, Subject: agent, Data: stampedData}, streamID,
				int64(len(stampedData)+headerBytes), limit, relayNoticeTestIssuedAt)
			form, err := message.bareNotice()
			if err != nil {
				t.Fatalf("build the bare notice: %v", err)
			}
			return form.data, replaced(form.data, `,\"holder_epoch\"`, "")
		}
		_, unpadded := padded(1)
		header, headerBytes := padded(1 + limit - unpadded - room(forms(unpadded)))
		bare, older = forms(headerBytes)
		if left := limit - headerBytes; left != room(bare, older) {
			t.Fatalf("UNKNOWN: the padded headers leave the notice %d bytes, want %d", left, room(bare, older))
		}
		return header, bare, older
	}
	bareHeader, bareNotice, olderBareNotice := bareStamped(func(bare, _ []byte) int { return len(bare) })
	tightHeader, _, olderTightNotice := bareStamped(func(_, older []byte) int { return len(older) })
	fitting := listenerTestEnvelope(agent, "socket-fitting-"+id.New())
	fittingSeq, fittingData := store(fitting)
	if frame := len(fittingData) + bus.MessageBytes(&natsgo.Msg{Header: headerOf(fittingSeq)}); frame > limit {
		t.Fatalf("UNKNOWN: the fitting message reaches the session in a frame of %d bytes, past the max payload of %d", frame, limit)
	}
	resembling := listenerTestEnvelope(agent, relayNoticeDedupePrefix+"stored-to-look-like-one")
	resembling.Source = "envoy"
	resemblingSeq, resemblingData := store(resembling)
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
		{"the notice of a message with a holder epoch", headerOf(stampedSeq), stampedNotice, framePasses()},
		{"that notice as a build before the epoch makes it", headerOf(stampedSeq), olderStampedNotice, framePasses()},
		{"that notice naming another epoch", headerOf(stampedSeq), replaced(stampedNotice, epochText, `"holder_epoch":8,`), uncanonical},
		{"that notice naming no epoch and the epoch cut", headerOf(stampedSeq), replaced(olderStampedNotice, `}","trace_id"`, epochCutText+`}","trace_id"`), uncanonical},
		{"the bare notice of a message with a holder epoch", bareHeader, bareNotice, framePasses()},
		{"that bare notice as a build before the epoch makes it", bareHeader, olderBareNotice, framePasses()},
		{"a bare notice of a build before the epoch where this build's does not fit", tightHeader, olderTightNotice, framePasses()},
		{"the notice of a message whose holder epoch is 0", headerOf(misstampedSeq), misstampedNotice, framePasses()},
		{"that notice of epoch 0 as a build before the epoch makes it", headerOf(misstampedSeq), replaced(misstampedNotice, epochCutText, ""), framePasses()},
		{"the notice of a message without an epoch, naming one", honest, replaced(notice(honest), `"payload":`, epochText+`"payload":`), uncanonical},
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
	} {
		t.Run(row.name, func(t *testing.T) {
			msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: row.header, Data: row.data}
			if verdict, cause := socket.frameVerdict(row.header.Get(bus.RelayHeaderSubject), msg); verdict != row.want {
				t.Fatalf("the socket's verdict = {action %d, reason %q} (%v), want {action %d, reason %q}", verdict.action, verdict.reason, cause, row.want.action, row.want.reason)
			}
		})
	}

	t.Run("a run of holds is logged once and ended by a verified notice", func(t *testing.T) {
		msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered}
		if verdict, cause := socket.frameVerdict(agent, msg); verdict != uncanonical {
			t.Fatalf("the socket's verdict on the altered notice = {action %d, reason %q} (%v), want {action %d, reason %q}", verdict.action, verdict.reason, cause, uncanonical.action, uncanonical.reason)
		}
		answers, err := client.Conn.SubscribeSync(bus.RelayReplyPrefix + ">")
		if err != nil {
			t.Fatalf("watch the receipts: %v", err)
		}
		t.Cleanup(func() { _ = answers.Unsubscribe() })
		if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the watch: %v", err)
		}
		for range 2 {
			socket.forward(1, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered})
			answer, err := answers.NextMsgWithContext(testwait.Context(t))
			if err != nil || string(answer.Data) != bus.RelayReplyNak {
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
