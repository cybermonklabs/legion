package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

const transcriptIssuedAt = 1798070400000

const transcriptAckWait = 3 * time.Second

type transcriptCase struct {
	name string
	run  func(t *testing.T, in *transcriptInput)
}

func runTranscriptInputs(t *testing.T, row string, cases []transcriptCase) {
	t.Helper()
	tr := newDeliveryTranscript(row)
	t.Run("inputs", func(t *testing.T) {
		for at, c := range cases {
			in := tr.input(at, c.name)
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				c.run(t, in)
			})
		}
	})
	tr.check(t)
}

func (in *transcriptInput) envelopeOn(topic, label string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        in.id(label),
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      in.id(label + " key"),
		IssuedAt:       transcriptIssuedAt,
		PayloadSummary: label,
		TraceID:        in.id(label + " trace"),
	}
}

func transcriptBody(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

func (in *transcriptInput) noticeOrBody(data []byte, body bool) string {
	var item contracts.Envelope
	if json.Unmarshal(data, &item) == nil && item.Source == "envoy" {
		if notice := in.payload(item.Payload); strings.HasPrefix(notice, "notice{") {
			return notice
		}
	}
	if !body {
		return "body not recorded"
	}
	return "body " + transcriptBody(data)
}

func (in *transcriptInput) frame(what string, frame relayedFrame, body bool) {
	header := frame.msg.Header
	fields := []string{"shown=" + header.Get(bus.RelayHeaderSubject), "event=" + in.ref(frame.item.EventID), "delivered=" + header.Get(bus.RelayHeaderDelivered)}
	if gap := header.Get(bus.RelayHeaderGap); gap != "" {
		fields = append(fields, "gap="+gap, "gap_reason="+header.Get(bus.RelayHeaderGapReason))
	}
	in.add("%s: %s %s", what, strings.Join(fields, " "), in.noticeOrBody(frame.msg.Data, body))
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptRelayFrames(t *testing.T) {
	own := contracts.LegacyAgentSubject(privIntruder)
	runTranscriptInputs(t, "1", []transcriptCase{
		{"an agent message on the session's agent subject", func(t *testing.T, in *transcriptInput) {
			item := in.envelopeOn(own, "the input")
			transcriptPrivateFrames(t, in, own, transcriptMarshal(t, item))
		}},
		{"an agent message on the session's agent subject of its project", func(t *testing.T, in *transcriptInput) {
			subject := contracts.AgentSubject("INFRA", privIntruder)
			transcriptPrivateFrames(t, in, subject, transcriptMarshal(t, in.envelopeOn(subject, "the input")))
		}},
		{"a Dispatch event of the session's project naming an issue of a private project", func(t *testing.T, in *transcriptInput) {
			in.label("dispatch-41", "the input")
			transcriptPrivateFrames(t, in, own, deliberateFrame(t, withTopic(t, dispatchFrame(t, "issue.updated on INFRA-1, naming its parent PRIV-2"), own)))
		}},
		{"a Dispatch event of a private project the session's token does not name", func(t *testing.T, in *transcriptInput) {
			in.label("dispatch-41", "the input")
			transcriptPrivateFrames(t, in, own, deliberateFrame(t, dispatchComment(t, "PRIV", "PRIV's comment", own, "")))
		}},
		{"a message too large to relay", func(t *testing.T, in *transcriptInput) {
			rig, _ := newTooLargeRig(t, "ses_corpus_too_large")
			in.label(rig.banded.EventID, "the input")
			frame, ok := transcriptFrame(t, in, rig.standIn, rig.sessionID, transcriptEnd(t))
			if !ok {
				return
			}
			in.frame("frame", frame, false)
			marker, seq := rig.storeEvent(t, rig.agent)
			next, ok := transcriptFrame(t, in, rig.standIn, rig.sessionID, transcriptEnd(t))
			if !ok {
				return
			}
			if next.item.EventID != marker.EventID {
				in.frame("a frame before the marker", next, false)
				return
			}
			awaitAcked(t, rig.consumers, rig.sessionID, seq)
		}},
	})
}

// deliberateFrame is a stored Dispatch frame as a deliberate copy, in the broker form the bus stores.
// The relay gives back a Dispatch copy with no class, and an ordinary copy needs the delivery epoch
// that only the publisher adds, so a frame stored by hand is a deliberate one.
func deliberateFrame(t *testing.T, frame []byte) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatalf("read the Dispatch frame: %v", err)
	}
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	return []byte(payloadJSON(t, item.ForBroker()))
}

func transcriptPrivateFrames(t *testing.T, in *transcriptInput, subject string, data []byte) {
	t.Helper()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the session's registration")
	(&outcomeRig{relayRig: rig.relayRig}).awaitStarted(t, privIntruder)
	if _, err := rig.harness.client.JS().Publish(subject, data); err != nil {
		t.Fatalf("store the input on %s: %v", subject, err)
	}
	own := contracts.LegacyAgentSubject(privIntruder)
	marker := in.envelopeOn(own, "the marker")
	ack, err := rig.harness.client.JS().Publish(own, transcriptMarshal(t, marker))
	if err != nil {
		t.Fatalf("store the marker: %v", err)
	}
	end := transcriptEnd(t)
	for {
		frame, ok := transcriptFrame(t, in, standIn, privIntruder, end)
		if !ok {
			return
		}
		in.frame("frame", frame, true)
		if frame.item.EventID == marker.EventID {
			break
		}
	}
	awaitAcked(t, rig.consumers, privIntruder, ack.Sequence)
	in.counters(t, rig.met, []string{"envoy_"})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptPauseProbe(t *testing.T) {
	runTranscriptInputs(t, "2", []transcriptCase{
		{"a frame its host left unanswered, probed after another replica noted a repository gap", func(t *testing.T, in *transcriptInput) {
			const session = "ses_corpus_paused"
			rig := pausedEdgeRelay(t, session)
			in.label(rig.frame.item.EventID, "the paused frame")
			in.frame("frame", rig.frame, false)
			rig.noteMark(t, "mark-of-another-replica")
			rig.fake.Set(rig.backoff)
			resend, ok := transcriptFrame(t, in, rig.standIn, session, transcriptEnd(t))
			if !ok {
				return
			}
			if resend.seq != rig.frame.seq || resend.msg.Reply != rig.frame.msg.Reply {
				in.frame("a frame in place of the probe's resend", resend, false)
				return
			}
			in.frame("the probe's resend", resend, false)
			sent := outcomeCounts{outcomeSeries(outcomeSent): 2}
			if !transcriptReached(t, in, "the sent series", func() bool { return sent.mismatches(t, rig.met) == "" }) {
				return
			}
			in.counters(t, rig.met, []string{"envoy_"})
		}},
	})
}

func newTranscriptRedelivery(t *testing.T, in *transcriptInput, session string, proxied bool) (*relayRig, *sessionStandIn, *testnats.Proxy, bool) {
	t.Helper()
	url := testnats.URL(t)
	delivery := url
	var proxy *testnats.Proxy
	if proxied {
		proxy = testnats.StartProxy(t, url)
		delivery = proxy.URL()
	}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, delivery, nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = math.MaxInt64
	rig.relays.delivery.consumers.SetAckWait(transcriptAckWait)
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	(&outcomeRig{relayRig: rig}).awaitStarted(t, session)
	first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame, ok := transcriptFrame(t, in, standIn, session, transcriptEnd(t))
	if !ok {
		return rig, standIn, proxy, false
	}
	if frame.item.EventID != first.EventID {
		in.frame("a frame in place of the first message", frame, false)
		return rig, standIn, proxy, false
	}
	awaitAcked(t, rig.consumers, session, firstSeq)
	return rig, standIn, proxy, true
}

func transcriptRedelivered(t *testing.T, in *transcriptInput, standIn *sessionStandIn, session string, seq uint64, body bool) (relayedFrame, bool) {
	t.Helper()
	var first relayedFrame
	end := transcriptEnd(t)
	for {
		frame, ok := transcriptFrame(t, in, standIn, session, end)
		if !ok {
			return relayedFrame{}, false
		}
		if frame.seq != seq {
			continue
		}
		delivered, err := strconv.ParseUint(frame.msg.Header.Get(bus.RelayHeaderDelivered), 10, 64)
		if err != nil {
			t.Fatalf("the frame at %d carries %s %q: %v", seq, bus.RelayHeaderDelivered, frame.msg.Header.Get(bus.RelayHeaderDelivered), err)
		}
		if delivered < 2 {
			if first.msg == nil {
				first = frame
				in.frame("frame", frame, body)
			}
			continue
		}
		in.frame("the server's redelivery", frame, body)
		if first.msg != nil {
			in.add("the redelivery carries the first delivery's event id: %t", frame.item.EventID == first.item.EventID)
		}
		return frame, true
	}
}

func transcriptSilentRedelivery(t *testing.T, in *transcriptInput, session string, store func(rig *relayRig, own string) uint64, body bool) {
	t.Helper()
	rig, standIn, _, ok := newTranscriptRedelivery(t, in, session, false)
	if !ok {
		return
	}
	standIn.silent.Store(true)
	seq := store(rig, contracts.LegacyAgentSubject(session))
	redelivered, ok := transcriptRedelivered(t, in, standIn, session, seq, body)
	if !ok {
		return
	}
	standIn.silent.Store(false)
	standIn.reply(redelivered, bus.RelayReplyReceived)
	standIn.reply(redelivered, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, session, seq)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptServerRedelivery(t *testing.T) {
	storeData := func(t *testing.T, rig *relayRig, subject string, data []byte) uint64 {
		t.Helper()
		ack, err := rig.harness.client.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("store the input on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	runTranscriptInputs(t, "2b", []transcriptCase{
		{"an ordinary frame its host left unanswered", func(t *testing.T, in *transcriptInput) {
			transcriptSilentRedelivery(t, in, "ses_corpus_redelivered", func(rig *relayRig, own string) uint64 {
				return storeData(t, rig, own, transcriptMarshal(t, in.envelopeOn(own, "the input")))
			}, true)
		}},
		{"an ordinary frame whose acknowledgement the connection held", func(t *testing.T, in *transcriptInput) {
			const session = "ses_corpus_ack_held"
			rig, standIn, proxy, ok := newTranscriptRedelivery(t, in, session, true)
			if !ok {
				return
			}
			held := proxy.Withhold("", "+ACK")
			t.Cleanup(held.Release)
			own := contracts.LegacyAgentSubject(session)
			seq := storeData(t, rig, own, transcriptMarshal(t, in.envelopeOn(own, "the input")))
			if _, ok := transcriptReceived(t, in, held.Held(), "the proxy", transcriptEnd(t)); !ok {
				return
			}
			if _, ok := transcriptRedelivered(t, in, standIn, session, seq, true); !ok {
				return
			}
			held.Release()
			awaitAcked(t, rig.consumers, session, seq)
		}},
		{"a stored message that claims to be a notice", func(t *testing.T, in *transcriptInput) {
			transcriptSilentRedelivery(t, in, "ses_corpus_claimed", func(rig *relayRig, own string) uint64 {
				data, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: 1, Subject: own, Data: []byte("{}")}, "a-stream", 0, 0, transcriptIssuedAt).fitting(1 << 20)
				if err != nil {
					t.Fatalf("build the claimed notice: %v", err)
				}
				return storeData(t, rig, own, data)
			}, true)
		}},
		{"a message too large to relay", func(t *testing.T, in *transcriptInput) {
			transcriptSilentRedelivery(t, in, "ses_corpus_redelivered_large", func(rig *relayRig, own string) uint64 {
				item, seq := storeSized(t, rig, own, int(rig.harness.client.Conn.MaxPayload()))
				in.label(item.EventID, "the input")
				return seq
			}, false)
		}},
		{"a gap-marked frame its host left unanswered", func(t *testing.T, in *transcriptInput) {
			const session = "ses_corpus_gap_redelivered"
			rig := newOutcomeRig(t)
			rig.relays.receiptWait = math.MaxInt64
			rig.relays.delivery.consumers.SetAckWait(transcriptAckWait)
			standIn := startSessionStandIn(t, rig.url, session, nil)
			rig.relays.privateWithheld = newPrivateWithheldCounter(metrics.New())
			rig.subscribe(t, consumerRegistration(session, "epoch-1", "notifications.github.acme.widgets.ci.>"))
			_, deleted := storeAs(t, rig.relayRig, session, "done-")
			if _, err := rig.harness.client.JS().AddStream(&natsgo.StreamConfig{Name: cievidence.CopiesStream, Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
				t.Fatalf("make the stream that holds no CI copy: %v", err)
			}
			copyGone, _ := expiryCIMail(t)
			storeData(t, rig.relayRig, copyGone.Topic, marshalListenerEnvelope(t, copyGone))
			_, left := storeAs(t, rig.relayRig, session, "done-")
			if err := rig.harness.client.JS().DeleteMsg(bus.Stream, deleted); err != nil {
				t.Fatalf("delete the stored message at %d: %v", deleted, err)
			}
			requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, session, deleted-1)), true)
			rig.relays.setOwned(true)
			redelivered, ok := transcriptRedelivered(t, in, standIn, session, left, false)
			if !ok {
				return
			}
			in.label(redelivered.item.EventID, "the input")
			standIn.reply(redelivered, bus.RelayReplyReceived)
			standIn.reply(redelivered, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, session, left)
			in.counters(t, rig.met, []string{"envoy_"})
		}},
	})
}

type transcriptSocket struct {
	rig      *relaySocketRig
	client   *relaySocketClient
	words    *natsgo.Subscription
	session  string
	answered map[string]bool
}

func newTranscriptSocket(t *testing.T, session string) *transcriptSocket {
	t.Helper()
	rig := newRelaySocketRig(t)
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	watcher := testnats.Connect(t, rig.owner.url)
	words, err := watcher.SubscribeSync(rig.owner.relays.replyPrefix + session + ".>")
	if err != nil {
		t.Fatalf("watch the owner's replies of %s: %v", session, err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the reply watcher: %v", err)
	}
	return &transcriptSocket{rig: rig, client: client, words: words, session: session, answered: map[string]bool{}}
}

func (s *transcriptSocket) store(t *testing.T, subject string, data []byte) {
	t.Helper()
	if _, err := s.rig.owner.harness.client.JS().Publish(subject, data); err != nil {
		t.Fatalf("store the input on %s: %v", subject, err)
	}
}

func (s *transcriptSocket) outcome(t *testing.T, in *transcriptInput, body bool) {
	t.Helper()
	began, end := time.Now(), transcriptEnd(t)
	for time.Now().Before(end) {
		select {
		case frame := <-s.client.frames:
			if frame.Op != "msg" {
				in.add("the socket sent %s", frame.Op)
				continue
			}
			data := frame.data(t)
			var item contracts.Envelope
			_ = json.Unmarshal(data, &item)
			in.add("the socket forwarded: shown=%s event=%s %s", strings.Join(frame.Headers[bus.RelayHeaderSubject], ","), in.ref(item.EventID), in.noticeOrBody(data, body))
			s.answered[frame.Reply] = true
			s.client.pub(frame.Reply, bus.RelayReplyReceived)
			s.client.pub(frame.Reply, bus.RelayReplyDone)
			t.Logf("a copy reached %s after %s", s.session, time.Since(began))
			return
		default:
		}
		msg, err := s.words.NextMsg(10 * time.Millisecond)
		if err != nil || s.answered[msg.Subject] {
			continue
		}
		s.answered[msg.Subject] = true
		in.add("the socket answered %s", msg.Data)
		t.Logf("an answer of %s came after %s", s.session, time.Since(began))
		return
	}
	in.add("no copy reached %s within the bound", s.session)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptRelaySocketFrames(t *testing.T) {
	const session = "ses_corpus_socket"
	own := contracts.LegacyAgentSubject(session)
	runTranscriptInputs(t, "3", []transcriptCase{
		{"an agent message on the session's agent subject", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			socket.store(t, own, transcriptMarshal(t, in.envelopeOn(own, "the input")))
			socket.outcome(t, in, true)
		}},
		{"an agent message on the session's agent subject of its project", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			subject := contracts.AgentSubject(relaySocketProject, session)
			socket.store(t, subject, transcriptMarshal(t, in.envelopeOn(subject, "the input")))
			socket.outcome(t, in, true)
		}},
		{"a Dispatch event of a project the socket's token does not hold", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			in.label("dispatch-41", "the input")
			socket.store(t, own, deliberateFrame(t, dispatchComment(t, relaySocketOtherProject, "a comment", own, "")))
			socket.outcome(t, in, true)
		}},
		{"a Dispatch event of the token's project naming another project's issue", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			in.label("dispatch-41", "the input")
			socket.store(t, own, deliberateFrame(t, withTopic(t, dispatchFrame(t, "issue.updated on "+relaySocketProject+"-1, naming its parent "+relaySocketOtherProject+"-2"), own)))
			socket.outcome(t, in, true)
		}},
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptRelaySocketNotices(t *testing.T) {
	const session = "ses_corpus_socket_notice"
	own := contracts.LegacyAgentSubject(session)
	runTranscriptInputs(t, "4", []transcriptCase{
		{"the owner's notice of the session's message too large to relay", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			item, _ := storeSized(t, socket.rig.owner, own, int(socket.rig.owner.harness.client.Conn.MaxPayload()))
			in.label(item.EventID, "the input")
			socket.outcome(t, in, false)
		}},
		{"the owner's notice of another project's Dispatch event too large to relay", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			in.label("dispatch-41", "the input")
			limit := int(socket.rig.owner.harness.client.Conn.MaxPayload())
			event := func(body string) []byte {
				return deliberateFrame(t, dispatchComment(t, relaySocketOtherProject, body, own, ""))
			}
			socket.store(t, own, event(strings.Repeat("x", limit-len(event("")))))
			socket.outcome(t, in, false)
		}},
		{"a claimed notice of a message the stream does not hold", func(t *testing.T, in *transcriptInput) {
			socket := newTranscriptSocket(t, session)
			data, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: 999999, Subject: own, Data: []byte("{}")}, "a-stream", 0, 0, transcriptIssuedAt).fitting(1 << 20)
			if err != nil {
				t.Fatalf("build the claimed notice: %v", err)
			}
			conn := testnats.Connect(t, socket.rig.owner.url)
			msg := &natsgo.Msg{
				Subject: bus.DeliverSubject(session),
				Reply:   socket.rig.owner.relays.replyPrefix + session + ".forged",
				Header:  natsgo.Header{bus.RelayHeaderSubject: {own}, bus.RelayHeaderStreamSeq: {"999999"}, bus.RelayHeaderStreamID: {"a-stream"}},
				Data:    data,
			}
			if err := conn.PublishMsg(msg); err != nil {
				t.Fatalf("publish the claimed notice: %v", err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the claimed notice: %v", err)
			}
			socket.outcome(t, in, false)
		}},
	})
}
