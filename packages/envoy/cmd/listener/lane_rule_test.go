package main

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
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func laneRefusedSeries(reason, path string) string {
	return `envoy_lane_messages_refused_total{reason="` + reason + `",path="` + path + `"}`
}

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

func laneSubject(t *testing.T, build func() (string, error)) string {
	t.Helper()
	subject, err := build()
	if err != nil {
		t.Fatalf("build a lane subject: %v", err)
	}
	return subject
}

func brokerWakeOf(t *testing.T, session string) string {
	t.Helper()
	return laneSubject(t, func() (string, error) { return native.BrokerWakeSubject(session) })
}

func noticeLaneOf(t *testing.T, project, session string) string {
	t.Helper()
	return laneSubject(t, func() (string, error) { return native.NoticeSubject(project, session) })
}

func writersID(t *testing.T, build func(nonce string) (string, error)) string {
	t.Helper()
	msgID, err := build(id.New())
	if err != nil {
		t.Fatalf("build a writer's message id: %v", err)
	}
	return msgID
}

func writersBlock(msgID string) []byte {
	return []byte("NATS/1.0\r\n" + natsgo.MsgIdHdr + ": " + msgID + "\r\n\r\n")
}

type laneReReadStandIn struct {
	answer func(subject string, seq uint64) (bus.StoredMessage, error)
	reads  atomic.Int32
}

func (r *laneReReadStandIn) StoredMessageAt(_ context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	r.reads.Add(1)
	return r.answer(subject, seq)
}

func atDelivery(handler durableHandler, delivered uint64) durableHandler {
	return func(ctx context.Context, msg *natsgo.Msg) {
		reply := strings.Split(msg.Reply, ".")
		reply[4] = strconv.FormatUint(delivered, 10)
		msg.Reply = strings.Join(reply, ".")
		handler(ctx, msg)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALaneMessageThatIsNeverReadAgainIsWrittenAsGivenUp(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "lane-given-up", time.Hour)
	const session = "ses_lane_given_up"
	wake, harness := brokerWakeOf(t, session), unplaceableHarness(t)
	addStreamSubject(t, harness.client.JS(), native.BrokerWakePrefix+">")
	acks := watchHarnessAcks(t)
	cfg := harness.config
	cfg.storedReader = &laneReReadStandIn{answer: func(string, uint64) (bus.StoredMessage, error) {
		return bus.StoredMessage{}, errors.New("the stream did not answer the read")
	}}
	cfg.undecided.begin(0, 0, cfg.now().Add(-undecidedDelayMax))
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "lane-given-up-"+id.New())
	item.Source = "envoy"
	run := startStoredDeliveryThrough(t, harness, atDelivery(jetStreamDeliveryHandler(cfg), consumerMaxDeliver), session, wake, item,
		natsgo.Header{natsgo.MsgIdHdr: []string{writersID(t, native.BrokerWakeMessageID)}})
	if answer := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver); !answer.acknowledged() {
		t.Fatalf("the durable path sent %s to a lane message it could not read again on its last try, want an acknowledgement", answer)
	}
	outcomes := testwait.Until(t, "the line of the last try's outcome", func() ([]string, bool) {
		got := durableOutcomesOf(t, lines, bus.ListenerDurable("test-machine"), run.seq, consumerMaxDeliver)
		return got, len(got) > 0
	})
	if !slices.Equal(outcomes, []string{"give_up"}) {
		t.Fatalf("the last try's outcome lines say %v, want one give_up", outcomes)
	}
}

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
		"a re-read that answers a message on another subject": func(_ string, seq uint64) (bus.StoredMessage, error) {
			return bus.StoredMessage{Sequence: seq, Subject: brokerWakeOf(t, other), Data: data, HeaderBlock: writersBlock(msgID)}, nil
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
			verdict, taken := m.judgeCheckedFrame(ctx, session, "", frame, checkedStoredFrame(t, frame.Subject, frame.Data), m.laneVerdict(ctx, session, frame), nil)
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
			if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != 1 {
				t.Fatalf("%s = %d, want 1 for the failed lane re-read", nakedCounter, got)
			}
			if series := laneRefusals(t, harness.metrics); len(series) != 0 {
				t.Fatalf("the durable path counted a lane message whose re-read failed as refused: %q", series)
			}
		})

		for _, delivered := range []uint64{consumerMaxDeliver, 201} {
			t.Run(fmt.Sprintf("the durable path ends %s at delivery %d of an old term", name, delivered), func(t *testing.T) {
				t.Parallel()
				harness := unplaceableHarness(t)
				addStreamSubject(t, harness.client.JS(), native.BrokerWakePrefix+">")
				acks := watchHarnessAcks(t)
				cfg := harness.config
				cfg.storedReader = &laneReReadStandIn{answer: answer}
				cfg.undecided.begin(0, 0, cfg.now().Add(-undecidedDelayMax))
				run := startStoredDeliveryThrough(t, harness, atDelivery(jetStreamDeliveryHandler(cfg), delivered), session, wake, item, natsgo.Header{natsgo.MsgIdHdr: []string{msgID}})
				if answer := acks.answer(t, run.consumer, run.seq, delivered); !answer.acknowledged() {
					t.Fatalf("the durable path sent %s to a lane message whose re-read failed on its last try, want an acknowledgement", answer)
				}
				if ended := linesIn(harness.logs.String(), laneReadGivenUpLine, map[string]any{"level": "WARN", "stream_seq": float64(run.seq)}); len(ended) != 1 {
					t.Fatalf("the durable path logged %v for the lane message it ended, want one WARN %q:\n%s", ended, laneReadGivenUpLine, harness.logs.String())
				}
				if again := linesIn(harness.logs.String(), lastTryFailedLine, nil); len(again) != 0 {
					t.Fatalf("the durable path named the end of one lane message twice: %v", again)
				}
			})
		}

		for _, delivered := range []uint64{consumerMaxDeliver, 201} {
			t.Run(fmt.Sprintf("the durable path in a new term, %s at delivery %d", name, delivered), func(t *testing.T) {
				t.Parallel()
				harness := unplaceableHarness(t)
				addStreamSubject(t, harness.client.JS(), native.BrokerWakePrefix+">")
				acks := watchHarnessAcks(t)
				cfg := harness.config
				cfg.storedReader = &laneReReadStandIn{answer: answer}
				cfg.undecided.begin(0, 0, cfg.now())
				run := startStoredDeliveryThrough(t, harness, atDelivery(jetStreamDeliveryHandler(cfg), delivered), session, wake, item, natsgo.Header{natsgo.MsgIdHdr: []string{msgID}})
				got := acks.answer(t, run.consumer, run.seq, delivered)
				ended := len(linesIn(harness.logs.String(), lastTryFailedLine, map[string]any{"level": "WARN"}))
				givenUp := len(linesIn(harness.logs.String(), laneReadGivenUpLine, map[string]any{"level": "WARN"}))
				if !got.waited(durableRetryDelay) || ended != 0 || givenUp != 0 {
					t.Fatalf("the durable path sent %s and logged %d ends and %d lane give-ups, want the message sent back for %s and neither line", got, ended, givenUp, durableRetryDelay)
				}
			})
		}
	}

	t.Run("control: a re-read that answers the writer's message at its sequence passes", func(t *testing.T) {
		t.Parallel()
		reader := &laneReReadStandIn{answer: writers}
		m := &sessionRelays{cfg: listenerDeliveryHandlerConfig{storedReader: reader}, logger: logging.New("test")}
		ctx := testwait.Context(t)
		if verdict, taken := m.judgeCheckedFrame(ctx, session, "", frame, checkedStoredFrame(t, frame.Subject, frame.Data), m.laneVerdict(ctx, session, frame), nil); taken.handled || verdict.action != framePass {
			t.Fatalf("the relay's verdict on the writer's message = {action %d, reason %q}, handled %t; want it passed", verdict.action, verdict.reason, taken.handled)
		}
	})

	t.Run("the relay re-reads its own session's lane frame and no other frame", func(t *testing.T) {
		t.Parallel()
		reader := &laneReReadStandIn{answer: writers}
		m := &sessionRelays{cfg: listenerDeliveryHandlerConfig{storedReader: reader}, logger: logging.New("test")}
		ctx := testwait.Context(t)
		m.laneVerdict(ctx, session, frame)
		if reads := reader.reads.Load(); reads != 1 {
			t.Fatalf("the relay re-read its own session's lane frame %d times, want once", reads)
		}
		for _, subject := range []string{brokerWakeOf(t, other), noticeLaneOf(t, "INFRA", other), contracts.LegacyAgentSubject(session), formSubject(t, "INFRA", session)} {
			m.laneVerdict(ctx, session, bus.SessionMessage{Subject: subject, StreamSeq: 8, Data: data})
		}
		if reads := reader.reads.Load(); reads != 1 {
			t.Fatalf("the relay made %d re-reads after its own lane frame's, of frames on another session's lanes and off the lanes; want none", reads-1)
		}
	})
}

func TestALaneFrameWhoseReReadFailsAsItsPullsTermEndsIsLeftUnanswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends bool
	}{
		{"control: in a live term the relay gives the frame back", false},
		{"once the term ended the relay leaves the frame unanswered", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			srv := startLaneServer(t)
			rig := newRelayRigUnownedOn(t, relayRigClient(t, srv.admin), srv.admin, relayPauseFirst, relayPauseMax)
			captureLaneSubjects(t, rig.harness.client.JS())
			watcher := testnats.Connect(t, srv.admin)
			answers, err := watcher.SubscribeSync("$JS.ACK.>")
			if err != nil {
				t.Fatalf("read the consumers' answers: %v", err)
			}
			if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the answer reader: %v", err)
			}
			term, end := context.WithCancel(context.Background())
			t.Cleanup(end)
			read, pastTerm := make(chan struct{}, 1), make(chan struct{}, 1)
			rig.relays.pastTermBegins = func(string) {
				select {
				case pastTerm <- struct{}{}:
				default:
				}
			}
			rig.relays.cfg.storedReader = &laneReReadStandIn{answer: func(string, uint64) (bus.StoredMessage, error) {
				if row.ends {
					end()
				}
				select {
				case read <- struct{}{}:
				default:
				}
				return bus.StoredMessage{}, errors.New("the stream did not answer the read")
			}}
			const session = "ses_lane_reread_term"
			rig.relays.setOwned(&relayTerm{ctx: term})
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			storer := &laneStorer{srv: srv, client: rig.harness.client}
			wake := storer.underID(t, "a broker wake", brokerWakeOf(t, session), "", contracts.LegacyAgentSubject(session), writersID(t, native.BrokerWakeMessageID))
			testwait.Receive(t, "the relay's re-read of the broker wake", read)
			consumer, seq, delay := fixedConsumerName(t, session), wake.stored.Sequence, relayNakDelayFor(rig.relays.nakDelay, 1)
			answered := func(msg *natsgo.Msg) (ackRecord, bool) {
				answer, ok := readAck(msg)
				return answer, ok && answer.consumer == consumer && answer.seq == seq
			}
			if !row.ends {
				for {
					msg, err := answers.NextMsgWithContext(testwait.Context(t))
					if err != nil {
						t.Fatalf("read the relay's answer to the broker wake at %d in a live term: %v", seq, err)
					}
					if answer, ours := answered(msg); ours {
						if !answer.waited(delay) {
							t.Fatalf("the relay sent %s in a live term, want a NAK asking the server to wait %s", answer, delay)
						}
						return
					}
				}
			}
			testwait.Receive(t, "the relay to find its pull's term over", pastTerm)
			if left := rig.relays.pullBound(); left > 0 {
				t.Fatalf("the relays' term has %s left, want it over", left)
			}
			if err := rig.relays.delivery.consumers.Flush(testwait.Context(t)); err != nil {
				t.Fatalf("flush the relay's connection: %v", err)
			}
			if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the answer reader: %v", err)
			}
			for {
				msg, err := answers.NextMsg(0)
				if errors.Is(err, natsgo.ErrTimeout) {
					return
				}
				if err != nil {
					t.Fatalf("read the consumers' answers: %v", err)
				}
				if answer, ours := answered(msg); ours {
					t.Fatalf("the relay sent %s after the term its pull was held to ended, want the message left unanswered for the next relay", answer)
				}
			}
		})
	}
}

const laneProject = "PRIV"

type laneServer struct {
	admin    string
	host     *natsgo.Conn
	hostJS   natsgo.JetStreamContext
	daemon   *natsgo.Conn
	daemonJS natsgo.JetStreamContext
	refused  chan error
	writer   natsgo.JetStreamContext
}

func startLaneServer(t *testing.T) *laneServer {
	t.Helper()
	grants := []natsgrant.Permissions{natsgrant.Host("lane-box"), natsgrant.Daemon(), natsgrant.Listener("lane-writer", storeWords)}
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

func captureLaneSubjects(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	addStreamSubject(t, js, native.NoticePrefix+">")
}

type laneStored struct {
	what, lane, reason, eventID string
	stored                      bus.StoredMessage
}

type laneStorer struct {
	srv    *laneServer
	client *bus.Client
	pad    int
	forger string
}

func (s *laneStorer) envelope(t *testing.T, topic string) (contracts.Envelope, []byte) {
	t.Helper()
	item := listenerTestEnvelope(topic, "lane-rule-"+id.New())
	item.Source = "envoy"
	if s.pad > 0 {
		item.PayloadSummary = strings.Repeat("s", s.pad)
	}
	return item, marshalListenerEnvelope(t, item)
}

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

func (s *laneStorer) request(t *testing.T, conn *natsgo.Conn, subject, reply string, body []byte) {
	t.Helper()
	if err := conn.PublishRequest(subject, reply, body); err != nil {
		t.Fatalf("send %s with its reply on %s: %v", subject, reply, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s: %v", subject, err)
	}
}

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

func (s *laneStorer) directGetAnswer(t *testing.T, lane, topic string, form func(string) (string, error)) laneStored {
	t.Helper()
	key, eventID := s.hostKey(t, topic, writersID(t, form))
	return s.store(t, "the answer of a direct get aimed at the lane", lane, copyrules.LaneRefusedDirectGet, eventID, func() {
		s.request(t, s.srv.host, "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+key, lane, nil)
	})
}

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
	subject := "$KV." + s.forger + "." + key
	rawHeaderPublish(t, s.srv.admin, subject, block, data)
	testwait.Until(t, "the stream of the bucket "+s.forger+" to hold "+subject, func() (uint64, bool) {
		info, err := s.client.JS().StreamInfo("KV_"+s.forger, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read the stream of the bucket %s: %v", s.forger, err)
		}
		return info.State.Subjects[subject], info.State.Subjects[subject] > 0
	})
	return s.store(t, "the answer of a direct get of a planted header block aimed at the lane", lane, copyrules.LaneRefusedHeaderBlock, item.EventID, func() {
		s.request(t, s.client.Conn, "$JS.API.DIRECT.GET.KV_"+s.forger+"."+subject, lane, nil)
	})
}

func (s *laneStorer) unidentifiedAnswers(t *testing.T, lane, topic string, form func(string) (string, error)) []laneStored {
	t.Helper()
	key, eventID := s.hostKey(t, topic, writersID(t, form))
	noHeader := s.store(t, "the answer of a direct get sent with no_hdr", lane, copyrules.LaneRefusedMessageID, eventID, func() {
		s.request(t, s.srv.host, "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+key, lane, []byte(`{"no_hdr":true}`))
	})
	messageGet := s.store(t, "the answer of a STREAM.MSG.GET", lane, copyrules.LaneRefusedMessageID, "", func() {
		s.request(t, s.srv.host, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket, lane, []byte(`{"last_by_subj":"`+key+`"}`))
	})
	return []laneStored{noHeader, messageGet}
}

type laneCase struct {
	name  string
	store func(t *testing.T, s *laneStorer, session string) []laneStored
}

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
				s.underID(t, "the role service's notice under its id", kept, "", agent, writersID(t, native.NoticeRoleMessageID)),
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
				s.underID(t, "the listener's notice id on the broker's lane", wake, copyrules.LaneRefusedMessageID, agent, writersID(t, native.NoticeKeptMessageID)),
				s.underID(t, "the broker's wake id on the notice lane", kept, copyrules.LaneRefusedMessageID, agent, writersID(t, native.BrokerWakeMessageID)),
				s.underID(t, "a wake id of a 31-digit nonce", wake, copyrules.LaneRefusedMessageID, agent, "brokerwake."+id.New()[:31]),
			}
		}},
	}
}

func writers(stored []laneStored) []laneStored {
	var own []laneStored
	for _, message := range stored {
		if message.reason == "" {
			own = append(own, message)
		}
	}
	return own
}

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
	for _, reason := range []string{copyrules.LaneRefusedHeaderBlock, copyrules.LaneRefusedDirectGet, copyrules.LaneRefusedMessageID} {
		got := max(counterValue(t, recorder.Body.String(), laneRefusedSeries(reason, path)), 0)
		if perPass && want[reason] > 0 && got >= want[reason] && got%want[reason] == 0 {
			continue
		}
		if got != want[reason] {
			t.Errorf("%s = %d, want %d", laneRefusedSeries(reason, path), got, want[reason])
		}
	}
}

func requireOwnFrames(t *testing.T, standIn *sessionStandIn, session string, own []laneStored) {
	t.Helper()
	for i, frame := range standIn.receive(t, len(own)) {
		if frame.item.EventID != own[i].eventID || frame.seq != own[i].stored.Sequence {
			t.Fatalf("%s's frame %d is event %s at %d, want %s, %s at %d", session, i, frame.item.EventID, frame.seq, own[i].what, own[i].eventID, own[i].stored.Sequence)
		}
	}
}

func laneRelayRig(t *testing.T, srv *laneServer) *relayRig {
	t.Helper()
	rig := newRelayRigUnownedOn(t, relayRigClient(t, srv.admin), srv.admin, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = math.MaxInt64
	rig.relays.setOwned(endlessTerm())
	captureLaneSubjects(t, rig.harness.client.JS())
	return rig
}

func laneDurable(t *testing.T, client *bus.Client, handler natsgo.MsgHandler, session string) string {
	t.Helper()
	inbox := natsgo.NewInbox()
	subscription, err := client.Conn.Subscribe(inbox, handler)
	if err != nil {
		t.Fatalf("subscribe the delivery handler on %s: %v", inbox, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the delivery subscription: %v", err)
	}
	consumer := "listener-lanes-" + strings.ReplaceAll(session, "_", "-")
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config)
	config.FilterSubject, config.FilterSubjects = "", []string{brokerWakeOf(t, session), native.NoticePrefix + "*." + session}
	config.AckWait = time.Hour
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s over %s's lanes: %v", consumer, session, err)
	}
	t.Cleanup(func() { _ = client.JS().DeleteConsumer(bus.Stream, consumer) })
	return consumer
}

const laneEdgeLimit = 16 << 10

const laneDuplicateWindowBound = 10 * time.Second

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

		t.Run("durable_wakes_with_no_handoff_"+c.name, func(t *testing.T) {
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
			consumer := laneDurable(t, client, uncancelled(jetStreamDeliveryHandler(cfg)), session)
			stored := c.store(t, &laneStorer{srv: srv, client: client}, session)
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
			requireNoWake(t, newTestWakeReporter(t, client), wakes, wakeKindAgent, session)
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
					{noticeLaneOf(t, laneProject, session), agent, native.NoticeRoleMessageID},
				} {
					item, data, seq := rig.store(t, own.lane, agent, listenerTestEnvelope(own.topic, "lane-rule-"+id.New()), own.form)
					frame := client.next(listenerWaitBound(t))
					rig.requireNotice(t, frame, agent, item, data, seq, "")
					client.pub(frame.Reply, bus.RelayReplyReceived)
					client.pub(frame.Reply, bus.RelayReplyDone)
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
		js := rig.harness.client.JS()
		before, err := js.StreamInfo(bus.Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the stream before probing its writer id: %v", err)
		}
		window := before.Config.Duplicates
		forgets := window < laneDuplicateWindowBound
		if forgets {
			timer := time.NewTimer(max(0, window-time.Since(own.stored.Time)))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-testwait.Context(t).Done():
				t.Fatalf("the stream's duplicate window of %s did not pass since the writer's message before the test ended", window)
			}
		}
		decoded, err := natsgo.DecodeHeadersMsg(own.stored.HeaderBlock)
		if err != nil {
			t.Fatal(err)
		}
		probe := natsgo.NewMsg(wake)
		probe.Header.Set(natsgo.MsgIdHdr, decoded.Get(natsgo.MsgIdHdr))
		probe.Data = own.stored.Data
		var retained bool
		testwait.Until(t, "the stream's duplicate-id state to match its stated window", func() (bool, bool) {
			ack, err := js.PublishMsg(probe, natsgo.ExpectLastMsgId("never-published-"+session))
			switch {
			case err == nil && ack.Duplicate && ack.Sequence == own.stored.Sequence:
				retained = true
			case err != nil:
				var api *natsgo.APIError
				if !errors.As(err, &api) || api.ErrorCode != 10070 {
					t.Fatalf("probe the writer id without storing a copy: %v", err)
				}
				retained = false
			default:
				t.Fatalf("the writer-id probe stored a copy: %+v, %v", ack, err)
			}
			return retained, retained != forgets
		})
		after, err := js.StreamInfo(bus.Stream, testnats.MaxWait(t))
		if err != nil || after.State.LastSeq != before.State.LastSeq || after.State.Msgs != before.State.Msgs {
			t.Fatalf("the writer-id probe changed the stream: before %+v, after %+v (%v)", before.State, after, err)
		}
		t.Logf("writer id retained=%t at replay age %s with duplicate window %s; probe stored nothing", retained, time.Since(own.stored.Time), window)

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
		if !retained {
			testwait.Until(t, "the replay of the forgotten id to reach the stream", func() (bus.StoredMessage, bool) {
				replayed, err := rig.harness.client.NextStoredMessage(testwait.Context(t), wake, own.stored.Sequence+1)
				return replayed, err == nil
			})
		}
		info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: wake}, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the stream's count of %s: %v", wake, err)
		}
		if held := info.State.Subjects[wake]; held != 1 {
			t.Fatalf("the stream holds %d messages on %s after the replay, want the writer's one: the replay stored a copy", held, wake)
		}
		marker := rig.noneThroughMarker(t, standIn, session)
		awaitAcked(t, rig.consumers, session, marker.seq)
	})

	for _, c := range []struct {
		name  string
		store func(*testing.T, *laneStorer, string) laneStored
	}{
		{"direct_get", func(t *testing.T, s *laneStorer, session string) laneStored {
			return s.directGetAnswer(t, noticeLaneOf(t, laneProject, session), contracts.LegacyAgentSubject(session), native.NoticeKeptMessageID)
		}},
		{"header_block", func(t *testing.T, s *laneStorer, session string) laneStored {
			return s.plantedAnswer(t, noticeLaneOf(t, laneProject, session), contracts.LegacyAgentSubject(session), native.NoticeKeptMessageID)
		}},
		{"message_id", func(t *testing.T, s *laneStorer, session string) laneStored {
			return s.underID(t, "a wake id on the notice lane", noticeLaneOf(t, laneProject, session), copyrules.LaneRefusedMessageID, contracts.LegacyAgentSubject(session), writersID(t, native.BrokerWakeMessageID))
		}},
		{"bare_lf", func(t *testing.T, s *laneStorer, session string) laneStored {
			lane := noticeLaneOf(t, laneProject, session)
			item, data := s.envelope(t, contracts.LegacyAgentSubject(session))
			block := []byte("NATS/1.0\r\nX: a\nNats-Msg-Id: " + writersID(t, native.NoticeKeptMessageID) + "\r\n\r\n")
			return s.store(t, "a writer id hidden behind a bare LF", lane, copyrules.LaneRefusedHeaderBlock, item.EventID, func() {
				rawHeaderPublish(t, s.srv.admin, lane, block, data)
			})
		}},
	} {
		for _, gap := range []bool{false, true} {
			t.Run(fmt.Sprintf("edge_socket_notice_%s_gap_%t", c.name, gap), func(t *testing.T) {
				srv := startLaneServer(t)
				rig := newNoticeIsolationRig(t, srv.admin, laneEdgeLimit, false)
				rig.socket.sockets.laneRefused = newLaneRefusedCounter(rig.met)
				session := "ses_lane_edge_socket_notice"
				agent := contracts.LegacyAgentSubject(session)
				client := rig.open(t, session, laneProject)
				rig.register(t, session)
				storer := &laneStorer{srv: srv, client: rig.owner.harness.client, pad: laneEdgeLimit + 1024}
				answer := c.store(t, storer, session)
				rig.requireMarkerNext(t, client, session)

				streamID := rig.owner.streamID(t)
				header := bus.RelayFrameHeader(agent, answer.stored.Sequence, streamID, 1, answer.stored.Time, gap, bus.RelayGapRetention)
				bus.MarkRelayScope(header, answer.lane)
				headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
				notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: answer.stored.Sequence, Subject: agent, Data: answer.stored.Data}, streamID,
					int64(len(answer.stored.Data))+headerBytes, laneEdgeLimit, relayNoticeTestIssuedAt).fitting(laneEdgeLimit - headerBytes)
				if err != nil {
					t.Fatalf("build the notice of %s: %v", answer.what, err)
				}
				publisher := testnats.Connect(t, srv.admin)
				reply := relayFrameReceipt(session)
				answers := make(chan *natsgo.Msg, 1)
				_, err = publisher.ChanSubscribe(reply, answers)
				if err != nil {
					t.Fatalf("watch the notice's receipt: %v", err)
				}
				if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("flush the receipt's watch: %v", err)
				}
				if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: notice}); err != nil {
					t.Fatalf("publish the notice of %s on %s's relay subject: %v", answer.what, session, err)
				}
				var withheld *natsgo.Msg
				select {
				case withheld = <-answers:
				case frame := <-client.frames:
					t.Fatalf("the socket delivered the refused lane notice to its session: %s", frame.raw)
				case err := <-client.closed:
					t.Fatalf("the socket closed before refusing the lane notice: %v", err)
				case <-time.After(listenerWaitBound(t)):
					t.Fatal("the socket neither refused the lane notice nor delivered a frame")
				}
				if string(withheld.Data) != bus.RelayReplyDone || withheld.Header.Get(relayHeaderWithheld) != "true" {
					t.Fatalf("the socket answered the notice of %s %q with %s %q, want done, withheld", answer.what, withheld.Data, relayHeaderWithheld, withheld.Header.Get(relayHeaderWithheld))
				}
				recorder := httptest.NewRecorder()
				rig.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				if got := counterValue(t, recorder.Body.String(), laneRefusedSeries(answer.reason, laneRefusedSocketNotice)); got != 1 {
					t.Errorf("%s = %d, want 1", laneRefusedSeries(answer.reason, laneRefusedSocketNotice), got)
				}
				if got := withheldOn(t, rig.met, answer.reason); got != -1 {
					t.Errorf("the edge's withheld counter counted the notice %d times under %s, want no series: a lane refusal counts on the lane counter alone", got, answer.reason)
				}
				lines := edgeSessionLogLines(rig.socket.logs.String(), "INFO", "listener: the relay socket withheld a frame from its session", session)
				if len(lines) != 1 || lines[0]["subject"] != answer.lane || lines[0]["reason"] != answer.reason {
					t.Errorf("the socket logged %v, want one INFO line naming %s, the subject the answer is stored under, and %s", lines, answer.lane, answer.reason)
				}
				marker, markerSeq := rig.owner.storeEvent(t, agent)
				next := client.next(listenerWaitBound(t))
				var nextItem contracts.Envelope
				if next.Op != "msg" || json.Unmarshal(next.data(t), &nextItem) != nil || nextItem.EventID != marker.EventID {
					t.Fatalf("the next deliverable frame = %s, want marker %s", next.raw, marker.EventID)
				}
				if got := natsgo.Header(next.Headers).Get(bus.RelayHeaderGap); (got == "true") != gap {
					t.Fatalf("the next deliverable frame carries %s %q, want gap %t", bus.RelayHeaderGap, got, gap)
				}
				client.pub(next.Reply, bus.RelayReplyDone)
				awaitAcked(t, rig.owner.consumers, session, markerSeq)
				last, _ := rig.owner.storeEvent(t, agent)
				final := client.next(listenerWaitBound(t))
				var finalItem contracts.Envelope
				if final.Op != "msg" || json.Unmarshal(final.data(t), &finalItem) != nil || finalItem.EventID != last.EventID {
					t.Fatalf("the frame after the gap = %s, want marker %s", final.raw, last.EventID)
				}
				if got := natsgo.Header(final.Headers).Get(bus.RelayHeaderGap); got == "true" {
					t.Fatal("the socket carried the refused notice's gap more than once")
				}
				client.pub(final.Reply, bus.RelayReplyDone)
			})
		}
	}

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
		backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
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
		standIn.reply(probe, bus.RelayReplyReceived)
		standIn.reply(probe, bus.RelayReplyDone)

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
