package main

// lane_rule_test.go holds the lanes' readers' rule (lane_rule.go, bus.LaneMessageRefusal) on the
// listener's paths: the relay loop's and the durable path's re-read of a lane message by its
// sequence, and the run of the verification check c-lane-rule on a server whose users each hold
// their grant.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// laneRefusedSeries is the lane counter's series of reason and path as /metrics renders it.
func laneRefusedSeries(reason, path string) string {
	return `envoy_lane_messages_refused_total{reason="` + reason + `",path="` + path + `"}`
}

// laneRefusals is every series of the lane counter met renders, one line each.
func laneRefusals(t *testing.T, met *metrics.Registry) []string {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var series []string
	for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
		if strings.HasPrefix(line, "envoy_lane_messages_refused_total{") {
			series = append(series, line)
		}
	}
	return series
}

// laneSubject is a lane's subject of session, built by its native builder.
func laneSubject(t *testing.T, build func() (string, error)) string {
	t.Helper()
	subject, err := build()
	if err != nil {
		t.Fatalf("build a lane subject: %v", err)
	}
	return subject
}

// brokerWakeOf is session's broker's lane, and noticeLaneOf its notice lane under project.
func brokerWakeOf(t *testing.T, session string) string {
	t.Helper()
	return laneSubject(t, func() (string, error) { return native.BrokerWakeSubject(session) })
}

func noticeLaneOf(t *testing.T, project, session string) string {
	t.Helper()
	return laneSubject(t, func() (string, error) { return native.NoticeSubject(project, session) })
}

// writersID is the id build writes for a fresh nonce: a writer's id of its lane.
func writersID(t *testing.T, build func(nonce string) (string, error)) string {
	t.Helper()
	msgID, err := build(id.New())
	if err != nil {
		t.Fatalf("build a writer's message id: %v", err)
	}
	return msgID
}

// writersBlock is the header block a writer's publish of msgID stores.
func writersBlock(msgID string) []byte {
	return []byte("NATS/1.0\r\n" + natsgo.MsgIdHdr + ": " + msgID + "\r\n\r\n")
}

// laneReReadStandIn stands in for the stream's read of a lane message by its sequence, which the
// relay loop and the durable path make through listenerDeliveryHandlerConfig.storedReader: each read
// is answered by answer and counted.
type laneReReadStandIn struct {
	answer func(subject string, seq uint64) (bus.StoredMessage, error)
	reads  atomic.Int32
}

func (r *laneReReadStandIn) NextStoredMessage(_ context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	r.reads.Add(1)
	return r.answer(subject, seq)
}

// A lane message whose re-read by its sequence does not answer it is held for redelivery and never
// refused: a re-read that fails, and one that lands at another sequence, give the relay's frame back
// (frameGivesBack, which the loop naks with its delay) and have the durable path nak the message
// with its retry delay, and neither is counted as a refusal. The control is a re-read that answers
// the writer's message at its sequence, which passes. The probe passes a frame of a session's own
// lane on the loop's verdict with no read, and the loop gives one with no read back; the relay
// re-reads only a frame on the run's own session's lane, and another session's lane copy, which the
// relay withholds first, costs no read.
func TestALaneReReadThatFailsHoldsTheMessage(t *testing.T) {
	t.Parallel()
	const session, other = "ses_lane_reread", "ses_lane_reread_other"
	wake := brokerWakeOf(t, session)
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "lane-reread-"+id.New())
	item.Source = "envoy"
	data := marshalListenerEnvelope(t, item)
	msgID := writersID(t, native.BrokerWakeMessageID)
	answers := map[string]func(subject string, seq uint64) (bus.StoredMessage, error){
		"a re-read that fails": func(string, uint64) (bus.StoredMessage, error) {
			return bus.StoredMessage{}, errors.New("the stream did not answer the read")
		},
		"a re-read that lands at another sequence": func(subject string, seq uint64) (bus.StoredMessage, error) {
			return bus.StoredMessage{Sequence: seq + 1, Subject: subject, Data: data, HeaderBlock: writersBlock(msgID)}, nil
		},
	}
	writers := func(subject string, seq uint64) (bus.StoredMessage, error) {
		return bus.StoredMessage{Sequence: seq, Subject: subject, Data: data, HeaderBlock: writersBlock(msgID)}, nil
	}
	frame := bus.SessionMessage{Subject: wake, StreamSeq: 7, Data: data}

	for name, answer := range answers {
		t.Run("the relay gives back "+name, func(t *testing.T) {
			t.Parallel()
			reader := &laneReReadStandIn{answer: answer}
			met := metrics.New()
			m := &sessionRelays{cfg: listenerDeliveryHandlerConfig{storedReader: reader, laneRefused: newLaneRefusedCounter(met)}, logger: logging.New("test")}
			ctx := testwait.Context(t)
			verdict, taken := m.judgeFrame(ctx, session, frame, m.relayLaneRead(ctx, session, frame), nil)
			if taken.handled || verdict.action != frameGiveBack {
				t.Fatalf("the relay's verdict on a frame whose re-read failed = {action %d, reason %q}, handled %t; want it given back (frameGivesBack)", verdict.action, verdict.reason, taken.handled)
			}
			if reads := reader.reads.Load(); reads != 1 {
				t.Fatalf("the relay re-read the frame %d times, want once", reads)
			}
		})

		t.Run("the durable path naks "+name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			addStreamSubject(t, harness.client.JS(), native.BrokerWakePrefix+">")
			acks := watchHarnessAcks(t)
			reader := &laneReReadStandIn{answer: answer}
			cfg := harness.config
			cfg.storedReader = reader
			run := startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), session, wake, item, natsgo.Header{natsgo.MsgIdHdr: []string{msgID}})
			if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.waited(durableRetryDelay) {
				t.Fatalf("the durable path sent %s to a lane message whose re-read failed, want a NAK asking the server to wait %s", answer, durableRetryDelay)
			}
			if reads := reader.reads.Load(); reads != 1 {
				t.Fatalf("the durable path re-read the message %d times, want once", reads)
			}
			if series := laneRefusals(t, harness.metrics); len(series) != 0 {
				t.Fatalf("the durable path counted a lane message whose re-read failed as refused: %q", series)
			}
		})
	}

	t.Run("control: a re-read that answers the writer's message at its sequence passes", func(t *testing.T) {
		t.Parallel()
		reader := &laneReReadStandIn{answer: writers}
		m := &sessionRelays{cfg: listenerDeliveryHandlerConfig{storedReader: reader}, logger: logging.New("test")}
		ctx := testwait.Context(t)
		if verdict, taken := m.judgeFrame(ctx, session, frame, m.relayLaneRead(ctx, session, frame), nil); taken.handled || verdict.action != framePass {
			t.Fatalf("the relay's verdict on the writer's message = {action %d, reason %q}, handled %t; want it passed", verdict.action, verdict.reason, taken.handled)
		}
	})

	t.Run("the probe passes a frame of the session's own lane on the loop's verdict, which the loop gives back unread", func(t *testing.T) {
		t.Parallel()
		m := &sessionRelays{logger: logging.New("test")}
		ctx := testwait.Context(t)
		if verdict, taken := m.judgeFrame(ctx, session, frame, laneRead{}, func() bool { return true }); taken.handled || verdict.action != framePass {
			t.Fatalf("the probe's verdict on the session's own lane frame = {action %d, reason %q}, handled %t; want it passed on the loop's verdict", verdict.action, verdict.reason, taken.handled)
		}
		if verdict, taken := m.judgeFrame(ctx, session, frame, laneRead{}, nil); taken.handled || verdict.action != frameGiveBack {
			t.Fatalf("the loop's verdict on the session's own lane frame with no read = {action %d, reason %q}, handled %t; want it given back", verdict.action, verdict.reason, taken.handled)
		}
	})

	t.Run("the relay re-reads its own session's lane frame and no other frame", func(t *testing.T) {
		t.Parallel()
		reader := &laneReReadStandIn{answer: writers}
		m := &sessionRelays{cfg: listenerDeliveryHandlerConfig{storedReader: reader}, logger: logging.New("test")}
		ctx := testwait.Context(t)
		m.relayLaneRead(ctx, session, frame)
		if reads := reader.reads.Load(); reads != 1 {
			t.Fatalf("the relay re-read its own session's lane frame %d times, want once", reads)
		}
		for _, subject := range []string{brokerWakeOf(t, other), noticeLaneOf(t, "INFRA", other), contracts.LegacyAgentSubject(session), formSubject(t, "INFRA", session)} {
			m.relayLaneRead(ctx, session, bus.SessionMessage{Subject: subject, StreamSeq: 8, Data: data})
		}
		if reads := reader.reads.Load(); reads != 1 {
			t.Fatalf("the relay made %d re-reads after its own lane frame's, of frames on another session's lanes and off the lanes; want none", reads-1)
		}
	})
}

// laneProject is the project of the session's notice lane the run stores on, the one the edge's
// token lists.
const laneProject = "PRIV"

// laneServer is a run's server, whose users each hold their grant (testnats.StartGranted): the
// host's (natsgrant.Host), which every session on a host shares; the Legion daemon's
// (natsgrant.Daemon); and a listener's (natsgrant.Listener), the user that stores the listener's
// notice, which stores each lane writer's own message here. The run's listeners connect over its
// admin URL, and the forger of (2b) writes its raw publish with the admin's password.
type laneServer struct {
	admin    string
	host     *natsgo.Conn
	hostJS   natsgo.JetStreamContext
	daemon   *natsgo.Conn
	daemonJS natsgo.JetStreamContext
	// refused holds each refusal the server sent the daemon's connection.
	refused chan error
	writer  natsgo.JetStreamContext
}

func startLaneServer(t *testing.T) *laneServer {
	t.Helper()
	grants := []natsgrant.Permissions{natsgrant.Host("lane-box"), natsgrant.Daemon(), natsgrant.Listener("lane-writer")}
	seeds := make([]string, len(grants))
	users := make([]testnats.GrantedUser, len(grants))
	for i, grant := range grants {
		seed, public := testnats.User(t)
		seeds[i] = seed
		users[i] = testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	server := testnats.StartGranted(t, users...)
	srv := &laneServer{admin: server.AdminURL, refused: make(chan error, 16)}
	jetStream := func(conn *natsgo.Conn, who string) natsgo.JetStreamContext {
		t.Helper()
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open the JetStream of %s: %v", who, err)
		}
		return js
	}
	srv.host = testnats.Connect(t, server.URL(), testnats.SeedOption(t, seeds[0]))
	srv.hostJS = jetStream(srv.host, "the host's user")
	// The daemon's grant holds no $JS.API.INFO, which testnats.Connect waits on to be answered, so
	// its connection is made with no such wait.
	daemon, err := testnats.ConnectSeed(t, server.URL(), seeds[1], natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case srv.refused <- err:
		default:
		}
	}))
	if err != nil {
		t.Fatalf("connect as the daemon's user: %v", err)
	}
	t.Cleanup(daemon.Close)
	srv.daemon = daemon
	srv.daemonJS = jetStream(srv.daemon, "the daemon's user")
	srv.writer = jetStream(testnats.Connect(t, server.URL(), testnats.SeedOption(t, seeds[2])), "a listener's user")
	return srv
}

// captureLaneSubjects has the stream capture both lanes, as the stream's held update will.
func captureLaneSubjects(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	addStreamSubject(t, js, native.NoticePrefix+">")
}

// laneStored is one message a case stored on a lane: what it is, the lane, the reason the rule
// refuses it ("" for a writer's own message), the event id of the envelope the case wrote, and the
// message the stream stored.
type laneStored struct {
	what, lane, reason, eventID string
	stored                      bus.StoredMessage
}

// laneStorer stores a case's messages on a session's lanes through the users of srv, on the stream
// client reads. pad is the size of each envelope's summary: past the edge socket's max payload for
// a case of the edge's notice path, so the relay would replace each frame with its notice.
type laneStorer struct {
	srv    *laneServer
	client *bus.Client
	pad    int
	// forger is the bucket the forger of (2b) plants its keys in, made at its first key.
	forger string
}

// envelope is a well-formed envelope on topic, addressed to the session topic names.
func (s *laneStorer) envelope(t *testing.T, topic string) (contracts.Envelope, []byte) {
	t.Helper()
	item := listenerTestEnvelope(topic, "lane-rule-"+id.New())
	item.Source = "envoy"
	if s.pad > 0 {
		item.PayloadSummary = strings.Repeat("s", s.pad)
	}
	return item, marshalListenerEnvelope(t, item)
}

// store runs act, which has the stream store one message on lane, and returns it: the first
// message the stream holds on lane past its last sequence before act.
func (s *laneStorer) store(t *testing.T, what, lane, reason, eventID string, act func()) laneStored {
	t.Helper()
	info, err := s.client.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read the stream before storing %s: %v", what, err)
	}
	act()
	stored := testwait.Until(t, "the stream to store "+what+" on "+lane, func() (bus.StoredMessage, bool) {
		stored, err := s.client.NextStoredMessage(testwait.Context(t), lane, info.State.LastSeq+1)
		return stored, err == nil
	})
	return laneStored{what: what, lane: lane, reason: reason, eventID: eventID, stored: stored}
}

// request publishes body to subject on conn with its reply on reply, and flushes it.
func (s *laneStorer) request(t *testing.T, conn *natsgo.Conn, subject, reply string, body []byte) {
	t.Helper()
	if err := conn.PublishRequest(subject, reply, body); err != nil {
		t.Fatalf("send %s with its reply on %s: %v", subject, reply, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush %s: %v", subject, err)
	}
}

// underID is an envelope on topic that a lane writer's user stores on lane under msgID.
func (s *laneStorer) underID(t *testing.T, what, lane, reason, topic, msgID string) laneStored {
	t.Helper()
	item, data := s.envelope(t, topic)
	return s.store(t, what, lane, reason, item.EventID, func() {
		msg := natsgo.NewMsg(lane)
		msg.Header.Set(natsgo.MsgIdHdr, msgID)
		msg.Data = data
		if _, err := s.srv.writer.PublishMsg(msg); err != nil {
			t.Fatalf("store %s on %s: %v", what, lane, err)
		}
	})
}

// hostKey has the host's user write a key of the interest bucket of its own under msgID, its value
// an envelope addressed to topic, and returns the key's subject and the envelope's event id.
func (s *laneStorer) hostKey(t *testing.T, topic, msgID string) (string, string) {
	t.Helper()
	item, data := s.envelope(t, topic)
	key := "$KV." + bus.InterestBucket + ".lane-" + id.New()
	msg := natsgo.NewMsg(key)
	msg.Header.Set(natsgo.MsgIdHdr, msgID)
	msg.Data = data
	if _, err := s.srv.hostJS.PublishMsg(msg); err != nil {
		t.Fatalf("write %s as the host's user: %v", key, err)
	}
	return key, item.EventID
}

// directGetAnswer is the answer of the host's direct get of a key of its own aimed at lane, the
// key's value an envelope addressed to the session under a fresh id of form, lane's writer's: so
// the answer carries that id beside the four headers the direct get adds.
func (s *laneStorer) directGetAnswer(t *testing.T, lane, topic string, form func(string) (string, error)) laneStored {
	t.Helper()
	key, eventID := s.hostKey(t, topic, writersID(t, form))
	return s.store(t, "the answer of a direct get aimed at the lane", lane, bus.LaneRefusedDirectGet, eventID, func() {
		s.request(t, s.srv.host, "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+key, lane, nil)
	})
}

// plantedAnswer is the answer of a direct get aimed at lane of a key the forger wrote in a bucket
// of its own by a raw HPUB whose header block holds a fresh id of form, an empty line and then
// another header, so the direct get's four headers follow that empty line.
func (s *laneStorer) plantedAnswer(t *testing.T, lane, topic string, form func(string) (string, error)) laneStored {
	t.Helper()
	if s.forger == "" {
		s.forger = "lane_forger"
		if _, err := s.client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: s.forger}); err != nil {
			t.Fatalf("create the forger's bucket: %v", err)
		}
	}
	item, data := s.envelope(t, topic)
	key := "planted-" + id.New()
	block := []byte("NATS/1.0\r\n" + natsgo.MsgIdHdr + ": " + writersID(t, form) + "\r\n\r\nX-Planted: after the empty line\r\n\r\n")
	rawHeaderPublish(t, s.srv.admin, "$KV."+s.forger+"."+key, block, data)
	return s.store(t, "the answer of a direct get of a planted header block aimed at the lane", lane, bus.LaneRefusedHeaderBlock, item.EventID, func() {
		s.request(t, s.client.Conn, "$JS.API.DIRECT.GET.KV_"+s.forger+".$KV."+s.forger+"."+key, lane, nil)
	})
}

// unidentifiedAnswers are the answers the host's user has stored on lane of a key of its own
// that carry no Nats-Msg-Id: a direct get sent with no_hdr, and a STREAM.MSG.GET, whose body is
// the server's own reply.
func (s *laneStorer) unidentifiedAnswers(t *testing.T, lane, topic string, form func(string) (string, error)) []laneStored {
	t.Helper()
	key, eventID := s.hostKey(t, topic, writersID(t, form))
	noHeader := s.store(t, "the answer of a direct get sent with no_hdr", lane, bus.LaneRefusedMessageID, eventID, func() {
		s.request(t, s.srv.host, "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+key, lane, []byte(`{"no_hdr":true}`))
	})
	messageGet := s.store(t, "the answer of a STREAM.MSG.GET", lane, bus.LaneRefusedMessageID, "", func() {
		s.request(t, s.srv.host, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket, lane, []byte(`{"last_by_subj":"`+key+`"}`))
	})
	return []laneStored{noHeader, messageGet}
}

// laneCase is one case of the run: the messages it stores on session's lanes.
type laneCase struct {
	name  string
	store func(t *testing.T, s *laneStorer, session string) []laneStored
}

// laneCases are the run's cases (1) to (4) on each lane, each body a well-formed envelope addressed
// to the session, its topic as its writer writes it, so only the clause under test refuses it: (1)
// each writer's message under its id; (2) a direct get's answer aimed at the lane; (2b) a direct
// get's answer of a planted header block; (3) a direct get's answer sent with no_hdr and a
// STREAM.MSG.GET's answer; (4) another lane's writer's form on each lane, and a nonce that is not
// 32 lowercase hexadecimal digits.
func laneCases() []laneCase {
	lanes := func(t *testing.T, session string) (wake, kept, catchup, agent string) {
		return brokerWakeOf(t, session), noticeLaneOf(t, laneProject, session), noticeLaneOf(t, contracts.NoProject, session), contracts.LegacyAgentSubject(session)
	}
	return []laneCase{
		{"1", func(t *testing.T, s *laneStorer, session string) []laneStored {
			wake, kept, catchup, agent := lanes(t, session)
			return []laneStored{
				s.underID(t, "the broker's wake under its id", wake, "", agent, writersID(t, native.BrokerWakeMessageID)),
				s.underID(t, "the listener's notice under its id", kept, "", agent, writersID(t, native.NoticeKeptMessageID)),
				s.underID(t, "catch-up's notice of no project under its id", catchup, "", contracts.AgentSubject(contracts.NoProject, session), writersID(t, native.NoticeCatchupMessageID)),
			}
		}},
		{"2", func(t *testing.T, s *laneStorer, session string) []laneStored {
			wake, kept, _, agent := lanes(t, session)
			return []laneStored{s.directGetAnswer(t, wake, agent, native.BrokerWakeMessageID), s.directGetAnswer(t, kept, agent, native.NoticeKeptMessageID)}
		}},
		{"2b", func(t *testing.T, s *laneStorer, session string) []laneStored {
			wake, kept, _, agent := lanes(t, session)
			return []laneStored{s.plantedAnswer(t, wake, agent, native.BrokerWakeMessageID), s.plantedAnswer(t, kept, agent, native.NoticeKeptMessageID)}
		}},
		{"3", func(t *testing.T, s *laneStorer, session string) []laneStored {
			wake, kept, _, agent := lanes(t, session)
			return append(s.unidentifiedAnswers(t, wake, agent, native.BrokerWakeMessageID), s.unidentifiedAnswers(t, kept, agent, native.NoticeKeptMessageID)...)
		}},
		{"4", func(t *testing.T, s *laneStorer, session string) []laneStored {
			wake, kept, _, agent := lanes(t, session)
			return []laneStored{
				s.underID(t, "the listener's notice id on the broker's lane", wake, bus.LaneRefusedMessageID, agent, writersID(t, native.NoticeKeptMessageID)),
				s.underID(t, "the broker's wake id on the notice lane", kept, bus.LaneRefusedMessageID, agent, writersID(t, native.BrokerWakeMessageID)),
				s.underID(t, "a wake id of a 31-digit nonce", wake, bus.LaneRefusedMessageID, agent, "brokerwake."+id.New()[:31]),
			}
		}},
	}
}

// writers is each of stored that is a writer's own message, which the session gets.
func writers(stored []laneStored) []laneStored {
	var own []laneStored
	for _, message := range stored {
		if message.reason == "" {
			own = append(own, message)
		}
	}
	return own
}

// requireLaneRefusals fails the run unless met counts on path each refusal of stored by its reason,
// and nothing more. perPass is for the hand-over: a role takeover's record and the successor's
// record each run a pass over the replaced session's own subjects, and each pass counts each
// refusal it passes over, so each reason refused is counted a whole number of times per message
// and a reason not refused not at all.
func requireLaneRefusals(t *testing.T, met *metrics.Registry, path string, stored []laneStored, perPass bool) {
	t.Helper()
	want := map[string]int64{}
	for _, message := range stored {
		if message.reason != "" {
			want[message.reason]++
		}
	}
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, reason := range []string{bus.LaneRefusedHeaderBlock, bus.LaneRefusedDirectGet, bus.LaneRefusedMessageID} {
		got := max(counterValue(t, recorder.Body.String(), laneRefusedSeries(reason, path)), 0)
		if perPass && want[reason] > 0 && got >= want[reason] && got%want[reason] == 0 {
			continue
		}
		if got != want[reason] {
			t.Errorf("%s = %d, want %d", laneRefusedSeries(reason, path), got, want[reason])
		}
	}
}

// requireOwnFrames fails the run unless standIn, session's host, receives each of own once, in the
// order the stream stored them.
func requireOwnFrames(t *testing.T, standIn *sessionStandIn, session string, own []laneStored) {
	t.Helper()
	for i, frame := range standIn.receive(t, len(own)) {
		if frame.item.EventID != own[i].eventID || frame.seq != own[i].stored.Sequence {
			t.Fatalf("%s's frame %d is event %s at %d, want %s, %s at %d", session, i, frame.item.EventID, frame.seq, own[i].what, own[i].eventID, own[i].stored.Sequence)
		}
	}
}

// laneRelayRig is a listener on srv's admin URL that relays its sessions through their consumers
// to local hosts, on a stream that captures both lanes, with a receipt wait no run reaches.
func laneRelayRig(t *testing.T, srv *laneServer) *relayRig {
	t.Helper()
	rig := newRelayRigUnownedOn(t, relayRigClient(t, srv.admin), srv.admin, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = math.MaxInt64
	rig.relays.setOwned(true)
	captureLaneSubjects(t, rig.harness.client.JS())
	return rig
}

// laneDurable has handler take, through a durable of the run's own over session's two lanes, each
// message the stream stores there, as the listener's durable takes it, and returns the durable's
// name. The subscription is made before the durable, so its first delivery reaches the handler.
func laneDurable(t *testing.T, client *bus.Client, handler natsgo.MsgHandler, session string) string {
	t.Helper()
	inbox := natsgo.NewInbox()
	subscription, err := client.Conn.Subscribe(inbox, handler)
	if err != nil {
		t.Fatalf("subscribe the delivery handler on %s: %v", inbox, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the delivery subscription: %v", err)
	}
	consumer := "listener-lanes-" + strings.ReplaceAll(session, "_", "-")
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config, []string{brokerWakeOf(t, session), native.NoticePrefix + "*." + session})
	config.AckWait = time.Hour
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s over %s's lanes: %v", consumer, session, err)
	}
	t.Cleanup(func() { _ = client.JS().DeleteConsumer(bus.Stream, consumer) })
	return consumer
}

// laneEdgeLimit is the max payload of the run's edge connections, past which the run's copies for
// the edge are stored.
const laneEdgeLimit = 16 << 10

// A listener built at the head applies a message on the broker's lane or the notice lane only under
// its writer's id, on each path that hands one to a session or wakes one for it, on a server whose
// users each hold their grant and whose stream captures both lanes: the relay to a local host, the
// durable path's wake and hand-off, an edge's notice path, and the successor hand-over of a
// session's record moved to another. Each subtest is one case on one path (laneCases):
//
//   - relay: the session's host gets each (1) once, and none of (2) to (4), each acknowledged
//     undelivered and counted by reason under path="relay"; (5) a pull of the daemon's aimed at the
//     lane that replays (1) stores nothing, and the host still gets (1) once;
//   - durable: each (1) reports the wake of the stopped Legion agent it is for, as an envoy message
//     is never handed to a daemon, and each of (2) to (4) is acknowledged with no hold, no wake and
//     no hand-off, counted under path="durable";
//   - edge: each (1), stored past the edge's max payload, reaches the session's socket as the relay's
//     notice, which the socket verifies by the stored message (noticeVerdict); the owner's relay
//     refuses each of (2) to (4) before it builds any notice, counted under path="relay"; and a
//     notice of (2) another publisher puts on the session's relay subject is withheld by the
//     socket, answered done and counted under path="socket_notice", not on the edge's counter;
//   - successor (6): with the session's record moved to a successor, the hand-over copies each (1)
//     to the successor once and none of (2) to (4), each counted under path="handover";
//   - repeat (7): on a server of its own, a (1) carrying no dedupe key that names its event, sent
//     again by the relay's probe after a lost receipt, on the same consumer and with no rewind of
//     cause edge_withheld, and a writer's repeat of it that a stream whose duplicate window the
//     subtest cut stores again, each reach the session's host under (1)'s event id; and with the
//     record moved to a successor, a (1) and its repeat stored after the move reach the successor
//     under (1)'s event id, by which a host shows them once (createDeliveryDedupe).
func TestTheListenerAppliesALaneMessageOnlyUnderItsWritersID(t *testing.T) {
	t.Parallel()
	for _, c := range laneCases() {
		t.Run("relay_"+c.name, func(t *testing.T) {
			srv := startLaneServer(t)
			rig := laneRelayRig(t, srv)
			session := "ses_lane_relay_" + c.name
			standIn := startSessionStandIn(t, rig.url, session, answerDone)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			stored := c.store(t, &laneStorer{srv: srv, client: rig.harness.client}, session)
			requireOwnFrames(t, standIn, session, writers(stored))
			marker := rig.noneThroughMarker(t, standIn, session)
			awaitAcked(t, rig.consumers, session, marker.seq)
			requireLaneRefusals(t, rig.harness.metrics, laneRefusedRelay, stored, false)
		})

		t.Run("durable_"+c.name, func(t *testing.T) {
			srv := startLaneServer(t)
			client := relayRigClient(t, srv.admin)
			harness := newListenerDeliveryHarnessOn(t, client)
			captureLaneSubjects(t, client.JS())
			session := "ses-lane-durable-" + c.name
			agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
			if err != nil {
				t.Fatalf("open the Legion agent registry: %v", err)
			}
			ctx := testwait.Context(t)
			if _, err := agents.Put(ctx, legionagents.Entry{
				SessionID: session, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
				RoleToken: "legion-infra-infra-204-implementer", Title: "Legion implementer · INFRA-204",
				Harness: "omp", StartedAt: "2026-11-08T18:35:44Z",
			}); err != nil {
				t.Fatalf("record the stopped agent: %v", err)
			}
			if _, err := agents.PutProject(ctx, "infra", legionagents.Project{Answering: true, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
				t.Fatalf("state that the project answers: %v", err)
			}
			cfg := harness.config
			cfg.clock = heldToTheGiveUp(t)
			cfg.handoff = &legionHandoff{client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
				agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs)}
			if _, err := harness.registry.Upsert(store.Interest{SessionID: session, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204"}, nil); err != nil {
				t.Fatalf("record the interest row the stopped agent left: %v", err)
			}
			acks := watchAcks(t, srv.admin)
			wakes := agentWakeProbe(t, harness)
			consumer := laneDurable(t, client, jetStreamDeliveryHandler(cfg), session)
			stored := c.store(t, &laneStorer{srv: srv, client: client}, session)
			// A lane copy's source is envoy, which the durable path never hands to a daemon
			// (legionHandoff.mayHandOff): it reports the stopped agent's wake instead.
			own, woken := len(writers(stored)), 0
			testwait.Until(t, fmt.Sprintf("a wake report naming %s for each of its %d writer's messages", session, own), func() (int, bool) {
				for {
					msg, err := wakes.NextMsg(0)
					if err != nil {
						break
					}
					if wakeNamed(wakeReportIn(t, msg), wakeKindAgent, session) {
						woken++
					}
				}
				return woken, woken >= own
			})
			for _, message := range stored {
				if answer := acks.answer(t, consumer, message.stored.Sequence, 1); !answer.acknowledged() {
					t.Errorf("the durable path sent %s to %s, want it acknowledged", answer, message.what)
				}
			}
			if count, last := handoffs(t, client, session); count != 0 {
				t.Fatalf("the stream holds %d hand-offs for %s, want none; the last: %s", count, session, last)
			}
			if woken != own {
				t.Fatalf("%d wake reports named %s, want %d, one for each writer's message", woken, session, own)
			}
			requireNoWake(t, newWakeReporter(t.Context(), client), wakes, wakeKindAgent, session)
			requireLaneRefusals(t, harness.metrics, laneRefusedDurable, stored, false)
		})

		t.Run("edge_"+c.name, func(t *testing.T) {
			srv := startLaneServer(t)
			rig := newNoticeIsolationRig(t, srv.admin, laneEdgeLimit, false)
			rig.socket.sockets.laneRefused = newLaneRefusedCounter(rig.met)
			session := "ses_lane_edge_" + c.name
			agent := contracts.LegacyAgentSubject(session)
			client := rig.open(t, session, laneProject)
			rig.register(t, session)
			storer := &laneStorer{srv: srv, client: rig.owner.harness.client, pad: laneEdgeLimit + 1024}
			var stored []laneStored
			if c.name != "1" {
				stored = c.store(t, storer, session)
			} else {
				for _, own := range []struct {
					lane, topic string
					form        func(string) (string, error)
				}{
					{brokerWakeOf(t, session), agent, native.BrokerWakeMessageID},
					{noticeLaneOf(t, laneProject, session), agent, native.NoticeKeptMessageID},
					{noticeLaneOf(t, contracts.NoProject, session), contracts.AgentSubject(contracts.NoProject, session), native.NoticeCatchupMessageID},
				} {
					item, data, seq := rig.store(t, own.lane, agent, listenerTestEnvelope(own.topic, "lane-rule-"+id.New()), own.form)
					frame := client.next(listenerWaitBound(t))
					rig.requireNotice(t, frame, agent, item, data, seq, "")
					client.pub(frame.Reply, relayReplyReceived)
					client.pub(frame.Reply, relayReplyDone)
				}
			}
			markerSeq := rig.requireMarkerNext(t, client, session)
			for _, message := range stored {
				requireSettledBefore(t, rig.owner.consumers, session, message.stored.Sequence, markerSeq)
			}
			requireLaneRefusals(t, rig.owner.harness.metrics, laneRefusedRelay, stored, false)
			if series := laneRefusals(t, rig.met); len(series) != 0 {
				t.Errorf("the socket counted %q, want nothing: the relay refuses every lane message before it builds a notice", series)
			}
		})

		t.Run("successor_"+c.name, func(t *testing.T) {
			srv := startLaneServer(t)
			rig := newCopiesRigOn(t, srv.admin)
			captureLaneSubjects(t, rig.harness.client.JS())
			const role = "lane-successor"
			previous, successor := "ses_lane_replaced_"+c.name, "ses_lane_successor_"+c.name
			old := rig.startHolder(t, previous)
			rig.claim(t, previous, role, false)
			rig.crash(t, previous, old)
			storer := &laneStorer{srv: srv, client: rig.harness.client}
			wake, agent := brokerWakeOf(t, previous), contracts.LegacyAgentSubject(previous)
			// A writer's wake before the case, which the replaced session's consumer holds unread,
			// keeps its floor below the case's messages, and one after them is the last message the
			// hand-over copies.
			stored := []laneStored{storer.underID(t, "the broker's wake before the case", wake, "", agent, writersID(t, native.BrokerWakeMessageID))}
			stored = append(stored, c.store(t, storer, previous)...)
			stored = append(stored, storer.underID(t, "the broker's wake after the case", wake, "", agent, writersID(t, native.BrokerWakeMessageID)))
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			taker := rig.startTaker(t, successor)
			rig.claimReplacing(t, successor, role, previous, "")
			var want []string
			for _, own := range writers(stored) {
				want = append(want, own.eventID)
			}
			received := rig.watch(t, taker, successor, role, want...)
			for _, message := range stored {
				if got, wanted := received[message.eventID], message.reason == ""; message.eventID != "" && (got == 1) != wanted {
					t.Errorf("%s received %s %d times, want %d", successor, message.what, got, map[bool]int{true: 1, false: 0}[wanted])
				}
			}
			if len(received) != len(want) {
				t.Errorf("%s received %v, want each of %v once and nothing else", successor, received, want)
			}
			requireLaneRefusals(t, rig.harness.metrics, laneRefusedHandover, stored, true)
		})
	}

	t.Run("relay_5", func(t *testing.T) {
		srv := startLaneServer(t)
		rig := laneRelayRig(t, srv)
		session := "ses_lane_relay_5"
		standIn := startSessionStandIn(t, rig.url, session, answerDone)
		rig.subscribe(t, consumerRegistration(session, "epoch-1"))
		wake := brokerWakeOf(t, session)
		storer := &laneStorer{srv: srv, client: rig.harness.client}
		own := storer.underID(t, "the broker's wake under its id", wake, "", contracts.LegacyAgentSubject(session), writersID(t, native.BrokerWakeMessageID))
		requireOwnFrames(t, standIn, session, []laneStored{own})

		const replay = "lane-replay"
		if _, err := srv.daemonJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: replay, AckPolicy: natsgo.AckNonePolicy, DeliverPolicy: natsgo.DeliverAllPolicy, FilterSubject: wake}); err != nil {
			t.Fatalf("the daemon's user makes a consumer over %s: %v", wake, err)
		}
		storer.request(t, srv.daemon, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+replay, wake, []byte(`{"batch":1}`))
		select {
		case err := <-srv.refused:
			t.Fatalf("the server refused a call the daemon's grant holds: %v", err)
		default:
		}
		testwait.Until(t, "the daemon's pull aimed at "+wake+" to be delivered", func() (uint64, bool) {
			info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, replay, testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("read the daemon's consumer: %v", err)
			}
			return info.Delivered.Consumer, info.Delivered.Consumer == 1
		})
		marker := rig.noneThroughMarker(t, standIn, session)
		info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: wake}, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the stream's count of %s: %v", wake, err)
		}
		if held := info.State.Subjects[wake]; held != 1 {
			t.Fatalf("the stream holds %d messages on %s after the replay, want the writer's one: the replay stored a copy", held, wake)
		}
		awaitAcked(t, rig.consumers, session, marker.seq)
	})

	t.Run("edge_socket_notice_2", func(t *testing.T) {
		srv := startLaneServer(t)
		rig := newNoticeIsolationRig(t, srv.admin, laneEdgeLimit, false)
		rig.socket.sockets.laneRefused = newLaneRefusedCounter(rig.met)
		session := "ses_lane_edge_socket_notice"
		agent := contracts.LegacyAgentSubject(session)
		client := rig.open(t, session, laneProject)
		rig.register(t, session)
		storer := &laneStorer{srv: srv, client: rig.owner.harness.client, pad: laneEdgeLimit + 1024}
		answer := storer.directGetAnswer(t, noticeLaneOf(t, laneProject, session), agent, native.NoticeKeptMessageID)
		rig.requireMarkerNext(t, client, session)

		streamID := rig.owner.streamID(t)
		header := bus.RelayFrameHeader(agent, answer.stored.Sequence, streamID, 1, answer.stored.Time, false, bus.RelayGapRetention)
		headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
		notice, _, err := relayTooLargeNotice(bus.SessionMessage{StreamSeq: answer.stored.Sequence, Subject: agent, Data: answer.stored.Data}, streamID,
			int64(len(answer.stored.Data))+headerBytes, laneEdgeLimit, laneEdgeLimit-headerBytes, relayNoticeTestIssuedAt)
		if err != nil {
			t.Fatalf("build the notice of %s: %v", answer.what, err)
		}
		publisher := testnats.Connect(t, srv.admin)
		reply := relayFrameReceipt(session)
		answers, err := publisher.SubscribeSync(reply)
		if err != nil {
			t.Fatalf("watch the notice's receipt: %v", err)
		}
		if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the receipt's watch: %v", err)
		}
		if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: notice}); err != nil {
			t.Fatalf("publish the notice of %s on %s's relay subject: %v", answer.what, session, err)
		}
		withheld, err := answers.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the socket's answer to the notice: %v", err)
		}
		if string(withheld.Data) != relayReplyDone || withheld.Header.Get(relayHeaderWithheld) != "true" {
			t.Fatalf("the socket answered the notice of %s %q with %s %q, want done, withheld", answer.what, withheld.Data, relayHeaderWithheld, withheld.Header.Get(relayHeaderWithheld))
		}
		recorder := httptest.NewRecorder()
		rig.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if got := counterValue(t, recorder.Body.String(), laneRefusedSeries(bus.LaneRefusedDirectGet, laneRefusedSocketNotice)); got != 1 {
			t.Errorf("%s = %d, want 1", laneRefusedSeries(bus.LaneRefusedDirectGet, laneRefusedSocketNotice), got)
		}
		if got := withheldOn(t, rig.met, bus.LaneRefusedDirectGet); got != -1 {
			t.Errorf("the edge's withheld counter counted the notice %d times under %s, want no series: a lane refusal counts on the lane counter alone", got, bus.LaneRefusedDirectGet)
		}
		lines := edgeSessionLogLines(rig.socket.logs.String(), "INFO", "listener: the relay socket withheld a frame from its session", session)
		if len(lines) != 1 || lines[0]["subject"] != answer.lane || lines[0]["reason"] != bus.LaneRefusedDirectGet {
			t.Errorf("the socket logged %v, want one INFO line naming %s, the subject the answer is stored under, and %s", lines, answer.lane, bus.LaneRefusedDirectGet)
		}
	})

	t.Run("repeat_7", func(t *testing.T) {
		rig, fake := newRelayRigOnFakeClockWith(t, bus.WithKeepInterval(backgroundReadsHeld))
		js := rig.harness.client.JS()
		captureLaneSubjects(t, js)
		const session = "ses_lane_repeat"
		agent := contracts.LegacyAgentSubject(session)
		standIn := startSessionStandIn(t, rig.url, session, answerDone)
		rig.subscribe(t, consumerRegistration(session, "epoch-1"))
		e0, e0Seq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), e0)
		awaitAcked(t, rig.consumers, session, e0Seq)

		// The writer's message carries no dedupe key, so a host can drop a repeat of it only by its
		// event id.
		item := listenerTestEnvelope(agent, "")
		item.Source = "envoy"
		wake := natsgo.NewMsg(brokerWakeOf(t, session))
		wake.Header.Set(natsgo.MsgIdHdr, writersID(t, native.BrokerWakeMessageID))
		wake.Data = marshalListenerEnvelope(t, item)
		standIn.silent.Store(true)
		first, err := js.PublishMsg(wake)
		if err != nil {
			t.Fatalf("store the writer's wake: %v", err)
		}
		frames := standIn.receive(t, 1)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, session)
		before := rig.sessionConsumer(t, session)
		expireReceiptWait(t, fake)
		backoff := fake.Now().Add(relayPauseFirst)
		fake.AwaitArmedAt(t, "the first pause backoff", backoff)
		fake.Set(backoff)
		probe := standIn.receive(t, 1)[0]
		frames = append(frames, probe)
		if probe.seq != first.Sequence {
			t.Fatalf("the probe sent the frame at %d, want the writer's wake at %d again", probe.seq, first.Sequence)
		}
		requireSameConsumer(t, "the probe's resend of the writer's wake", before, rig.sessionConsumer(t, session))
		for _, line := range edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayRewindPrefix, session) {
			if line["cause"] == relayRewindEdgeWithheld.String() {
				t.Fatalf("the relay rewound its probe of the writer's wake for %s: %v", relayRewindEdgeWithheld, line)
			}
		}
		standIn.silent.Store(false)
		standIn.reply(probe, relayReplyReceived)
		standIn.reply(probe, relayReplyDone)

		info, err := js.StreamInfo(bus.Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if err := cutTheDuplicateWindow(js, info.Config, forgottenIdWindow); err != nil {
			t.Fatal(err)
		}
		var repeat *natsgo.PubAck
		if !testwait.Holds(listenerWaitBound(t), testwait.Poll, func() bool {
			repeat, err = js.PublishMsg(wake)
			return err == nil && !repeat.Duplicate
		}) {
			t.Fatalf("the writer's repeat was not stored again once the duplicate window was cut to %s: %+v, %v", forgottenIdWindow, repeat, err)
		}
		for frames[len(frames)-1].seq != repeat.Sequence {
			frames = append(frames, standIn.receive(t, 1)...)
		}
		for _, frame := range frames {
			if frame.item.EventID != item.EventID {
				t.Errorf("%s's frame at %d carries event %s, want the writer's wake's %s, by which a host shows it once", session, frame.seq, frame.item.EventID, item.EventID)
			}
		}
	})

	t.Run("repeat_7_successor", func(t *testing.T) {
		rig := newCopiesRigOn(t, testnats.URL(t), bus.WithKeepInterval(backgroundReadsHeld))
		js := rig.harness.client.JS()
		captureLaneSubjects(t, js)
		const role, previous, successor = "lane-repeat", "ses_lane_repeat_replaced", "ses_lane_repeat_successor"
		old := rig.startHolder(t, previous)
		rig.claim(t, previous, role, false)
		rig.crash(t, previous, old)
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "")
		item.Source = "envoy"
		wake := natsgo.NewMsg(brokerWakeOf(t, previous))
		wake.Header.Set(natsgo.MsgIdHdr, writersID(t, native.BrokerWakeMessageID))
		wake.Data = marshalListenerEnvelope(t, item)
		if _, err := js.PublishMsg(wake); err != nil {
			t.Fatalf("store the writer's wake: %v", err)
		}
		info, err := js.StreamInfo(bus.Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if err := cutTheDuplicateWindow(js, info.Config, forgottenIdWindow); err != nil {
			t.Fatal(err)
		}
		var repeat *natsgo.PubAck
		if !testwait.Holds(listenerWaitBound(t), testwait.Poll, func() bool {
			repeat, err = js.PublishMsg(wake)
			return err == nil && !repeat.Duplicate
		}) {
			t.Fatalf("the writer's repeat was not stored again once the duplicate window was cut to %s: %+v, %v", forgottenIdWindow, repeat, err)
		}
		rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
		taker := rig.startTaker(t, successor)
		rig.claimReplacing(t, successor, role, previous, "")
		received := rig.watch(t, taker, successor, role, item.EventID)
		if len(received) != 1 {
			t.Errorf("%s received %v, want only the writer's wake's event %s, by which a host shows it once", successor, received, item.EventID)
		}
		for _, copied := range rig.stored(t, contracts.LegacyAgentSubject(successor)) {
			if copied.item.Source == "envoy" && copied.item.EventID != item.EventID {
				t.Errorf("%s's subject holds a hand-over copy of event %s, want the writer's wake's %s", successor, copied.item.EventID, item.EventID)
			}
		}
	})
}

// rawHeaderPublish publishes data under block, a header block of the caller's own bytes, on subject
// as uri's user, over a plain TCP connection that speaks the NATS protocol itself: nats.go encodes a
// message's header from its own map, so no client of it writes a block of the caller's choosing.
// The server takes HPUB only from a client whose CONNECT asks for headers, and answers the closing
// PING once it has processed the publish before it.
func rawHeaderPublish(t *testing.T, uri, subject string, block, data []byte) {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %s: %v", uri, err)
	}
	conn, err := net.Dial("tcp", server.Host)
	if err != nil {
		t.Fatalf("dial %s: %v", server.Host, err)
	}
	defer conn.Close()
	if deadline, ok := testwait.Context(t).Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	reader := bufio.NewReader(conn)
	if line, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("read the server's INFO: %q, %v", line, err)
	}
	password, _ := server.User.Password()
	connect, err := json.Marshal(map[string]any{"verbose": false, "pedantic": false, "headers": true, "protocol": 1,
		"user": server.User.Username(), "pass": password, "name": "lane-forger"})
	if err != nil {
		t.Fatal(err)
	}
	frame := fmt.Sprintf("CONNECT %s\r\nHPUB %s %d %d\r\n%s%s\r\nPING\r\n", connect, subject, len(block), len(block)+len(data), block, data)
	if _, err := conn.Write([]byte(frame)); err != nil {
		t.Fatalf("write the raw publish on %s: %v", subject, err)
	}
	for {
		line, err := reader.ReadString('\n')
		switch {
		case err != nil:
			t.Fatalf("read the server's answer to the raw publish on %s: %v", subject, err)
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("the server refused the raw publish on %s: %s", subject, strings.TrimSpace(line))
		case line == "PING\r\n":
			if _, err := conn.Write([]byte("PONG\r\n")); err != nil {
				t.Fatalf("answer the server's PING: %v", err)
			}
		case line == "PONG\r\n":
			return
		}
	}
}
