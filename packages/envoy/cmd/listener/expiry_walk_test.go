package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const walkedAge = 49 * time.Hour

const expirySession = "ses_expiry"

type lossKey struct {
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
}

type expiryRig struct {
	*relayRig
	sessionID string
	resume    uint64
	send      func(t *testing.T, body string) *httptest.ResponseRecorder
}

type expiryReturn struct {
	epoch     string
	topics    []string
	resume    *uint64
	confirms  bool
	confirmed *lossKey
}

type expiryAnswer struct {
	raw   string
	gap   bool
	key   *lossKey
	start uint64
}

func expiryRelay(t *testing.T, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	return newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax,
		append([]bus.ConnectOption{bus.WithKeepInterval(backgroundReadsHeld)}, options...)...)
}

func expiryRigOn(t *testing.T, relay *relayRig, options ...session.KnownSessionsOption) *expiryRig {
	t.Helper()
	rig := &expiryRig{relayRig: relay, send: func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		relay.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		return recorder
	}}
	known := relay.deps.known
	if known == nil {
		known = openKnownSessionsOn(t, relay.harness.client.Conn, time.Now, options...)
	}
	rig.serve(known)
	rig.pass(t, 0)
	return rig
}

func newExpiryRig(t *testing.T, topics ...string) *expiryRig {
	t.Helper()
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expirySession, topics...)
	return rig
}

func (r *expiryRig) serve(known *session.KnownSessions) {
	r.deps.known, r.deps.delivery.known, r.relays.cfg.known = known, known, known
}

func (r *expiryRig) pass(t *testing.T, ahead time.Duration) {
	t.Helper()
	fake := clocktest.New(time.Now().Add(ahead))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := startPresenceObserver(ctx, r.relays, streamPresenceReads{consumers: r.deps.consumers.consumers, client: r.harness.client},
		fake, presenceInterval, logging.New("test"))
	due := fake.Now().Add(presenceInterval)
	fake.AwaitArmedAt(t, "the listener's stream pass", due)
	fake.Set(due)
	fake.AwaitArmedAt(t, "the end of the listener's stream pass", due.Add(presenceInterval))
	stop()
	testwait.Receive(t, "the listener's stream passes to stop", done)
}

func (r *expiryRig) inbox() string { return contracts.LegacyAgentSubject(r.sessionID) }

func (r *expiryRig) storeBeside(t *testing.T) uint64 {
	t.Helper()
	return r.store(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
}

func (r *expiryRig) storeRaw(t *testing.T, subject string, data []byte) uint64 {
	t.Helper()
	ack, err := r.harness.client.JS().Publish(subject, data)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *expiryRig) storeProjectMail(t *testing.T, project string) uint64 {
	t.Helper()
	return r.storeRaw(t, r.inbox(), routed(t, issueEvent(project, "comment.created", comment(project+"-1", "a comment")), r.inbox(), ""))
}

func (r *expiryRig) ageOut(t *testing.T, through uint64) {
	t.Helper()
	if err := r.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		t.Fatalf("remove the messages through %d from the stream: %v", through, err)
	}
}

func (r *expiryRig) leave(t *testing.T) {
	t.Helper()
	awaitSessionConsumerStored(t, r.harness.client.Conn, r.sessionID)
	r.deregister(t, r.sessionID, "")
	r.awaitNoConsumer(t, r.sessionID)
}

func (r *expiryRig) attach(t *testing.T, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	standIn := startSessionStandIn(t, r.url, r.sessionID, answer)
	r.relays.setOwned(true)
	return standIn
}

func (r *expiryRig) finish(t *testing.T, standIn *sessionStandIn) uint64 {
	t.Helper()
	frame := standIn.receive(t, 1)[0]
	awaitAcked(t, r.consumers, r.sessionID, frame.seq)
	return frame.seq
}

func (r *expiryRig) registration(t *testing.T, back expiryReturn) string {
	t.Helper()
	delivery := map[string]any{"consumer": true, "epoch": cmp.Or(back.epoch, "epoch-1")}
	if back.resume != nil {
		delivery["resume"] = map[string]any{"stream_id": r.streamID(t), "seq": *back.resume}
	}
	if back.confirms {
		delivery["confirms_gap"] = true
	}
	if back.confirmed != nil {
		delivery["confirmed_gap"] = back.confirmed
	}
	return string(mustJSON(t, map[string]any{
		"session_id": r.sessionID, "self_subscribed": true, "topics": append([]string{}, back.topics...), "delivery": delivery,
	}))
}

func expiryAnswerOf(t *testing.T, recorder *httptest.ResponseRecorder) expiryAnswer {
	t.Helper()
	requireStatus(t, recorder, http.StatusOK, "the registration")
	answer := expiryAnswer{raw: recorder.Body.String()}
	var body struct {
		Delivery struct {
			Gap           bool            `json:"gap"`
			GapKey        json.RawMessage `json:"gap_key"`
			ConsumerStart uint64          `json:"consumer_start"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(answer.raw), &body); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", answer.raw, err)
	}
	answer.gap, answer.start = body.Delivery.Gap, body.Delivery.ConsumerStart
	if len(body.Delivery.GapKey) == 0 {
		return answer
	}
	decoder := json.NewDecoder(bytes.NewReader(body.Delivery.GapKey))
	decoder.DisallowUnknownFields()
	answer.key = &lossKey{}
	if err := decoder.Decode(answer.key); err != nil {
		t.Fatalf("the answer's gap key %s says more of the lost message than its stream and sequence: %v", body.Delivery.GapKey, err)
	}
	return answer
}

func (r *expiryRig) comeBack(t *testing.T, back expiryReturn) expiryAnswer {
	t.Helper()
	return expiryAnswerOf(t, r.send(t, r.registration(t, back)))
}

func (r *expiryRig) join(t *testing.T, sessionID string, topics ...string) {
	t.Helper()
	r.sessionID = sessionID
	answer := r.comeBack(t, expiryReturn{topics: topics})
	if answer.start == 0 {
		t.Fatalf("the first registration's answer names no consumer start: %s", answer.raw)
	}
	r.resume = answer.start - 1
}

func (r *expiryRig) requireGaps(t *testing.T, when string, back expiryReturn, want ...bool) {
	t.Helper()
	told := make([]bool, 0, len(want))
	for range want {
		told = append(told, r.comeBack(t, back).gap)
	}
	if !slices.Equal(told, want) {
		t.Fatalf("%s: %d registrations in a row tell gaps %v, want %v", when, len(want), told, want)
	}
}

func (r *expiryRig) requireNoLoss(t *testing.T, when string, back expiryReturn) {
	t.Helper()
	back.confirms = true
	if answer := r.comeBack(t, back); answer.gap || answer.key != nil {
		t.Fatalf("%s: the answer tells a gap, want none: %s", when, answer.raw)
	}
}

func (r *expiryRig) requireLoss(t *testing.T, when string, back expiryReturn, lost uint64) *lossKey {
	t.Helper()
	back.confirms = true
	want := lossKey{StreamID: r.streamID(t), Sequence: lost}
	answer := r.comeBack(t, back)
	if !answer.gap || answer.key == nil || *answer.key != want {
		t.Fatalf("%s: the answer tells no gap named %+v: %s", when, want, answer.raw)
	}
	return answer.key
}

func (r *expiryRig) requireUntold(t *testing.T, when string, back expiryReturn) {
	t.Helper()
	back.confirms = true
	recorder := r.send(t, r.registration(t, back))
	if recorder.Code == http.StatusServiceUnavailable {
		return
	}
	if answer := expiryAnswerOf(t, recorder); answer.gap || answer.key != nil {
		t.Fatalf("%s: the answer tells a gap, want none: %s", when, answer.raw)
	}
}

func (back expiryReturn) confirming(told *lossKey) expiryReturn {
	back.confirmed = told
	return back
}

func requireFrameLoss(t *testing.T, frame relayedFrame, want lossKey) {
	t.Helper()
	header := frame.msg.Header
	sequence, err := strconv.ParseUint(header.Get("Envoy-Gap-Stream-Seq"), 10, 64)
	got := lossKey{StreamID: header.Get("Envoy-Gap-Stream-Id"), Sequence: sequence}
	if header.Get(bus.RelayHeaderGap) != "true" || err != nil || got != want {
		t.Fatalf("the frame of stream sequence %d carries the headers %v, want the gap named %+v", frame.seq, header, want)
	}
}

func TestASecondLossAfterAToldOneIsTold(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	for _, loss := range []string{"after the first loss", "after a second loss with the same resume point"} {
		lost := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		rig.requireGaps(t, loss, expiryReturn{resume: &rig.resume}, true, false, false)
	}
}

func TestASessionIsToldOnceOfTheMailItLostAndOfNoOther(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.expiry-watch"
	for _, row := range []struct {
		name    string
		lose    func(t *testing.T, rig *expiryRig) expiryReturn
		want    []bool
		pending uint64
	}{
		{name: "mail stored while the session was stopped", want: []bool{true, false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.leave(t)
				lost := rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				return expiryReturn{}
			}},
		{name: "mail still stored at 71 hours", want: []bool{false, false}, pending: 1,
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.leave(t)
				other := rig.storeBeside(t)
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.pass(t, 71*time.Hour)
				rig.ageOut(t, other)
				return expiryReturn{resume: &rig.resume}
			}},
		{name: "four days with no mail of its own", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				other := rig.storeBeside(t)
				rig.pass(t, walkedAge)
				rig.ageOut(t, other)
				rig.pass(t, 96*time.Hour)
				return expiryReturn{resume: &rig.resume}
			}},
		{name: "mail on a topic it followed only later", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				earlier := rig.store(t, topic)
				rig.comeBack(t, expiryReturn{topics: []string{topic}})
				rig.pass(t, walkedAge)
				rig.ageOut(t, earlier)
				return expiryReturn{topics: []string{topic}, resume: &rig.resume}
			}},
		{name: "mail the purge moved its floor past", want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				lost := rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				awaitAcked(t, rig.consumers, rig.sessionID, lost)
				rig.pass(t, walkedAge+time.Hour)
				return expiryReturn{}
			}},
		{name: "mail it finished, read again while stored", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				done := rig.finish(t, rig.attach(t, answerDone))
				rig.pass(t, walkedAge+time.Hour)
				rig.ageOut(t, rig.storeBeside(t))
				return expiryReturn{resume: &done}
			}},
		{name: "mail it finished just before it expired", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.store(t, rig.inbox())
				beside := rig.storeBeside(t)
				rig.pass(t, walkedAge)
				done := rig.finish(t, rig.attach(t, answerDone))
				rig.ageOut(t, beside)
				rig.pass(t, walkedAge+time.Hour)
				return expiryReturn{resume: &done}
			}},
		{name: "mail of a role it no longer holds, copied to the role's lane", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				moved := rig.storeRaw(t, rig.inbox(), marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleTopicPrefix+"expiry-moved", "expiry-moved")))
				rig.pass(t, walkedAge)
				rig.attach(t, answerDone)
				awaitAcked(t, rig.consumers, rig.sessionID, moved)
				rig.ageOut(t, moved)
				return expiryReturn{}
			}},
		{name: "mail whose done reply was lost", want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				standIn := rig.attach(t, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
				lost := rig.store(t, rig.inbox())
				standIn.receive(t, 1)
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				rig.pass(t, walkedAge+time.Hour)
				return expiryReturn{}
			}},
		{name: "its own mail after an admin removed its interests", want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.comeBack(t, expiryReturn{topics: []string{topic}})
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+rig.sessionID, nil))
				requireStatus(t, recorder, http.StatusNoContent, "the admin's removal of the session's interests")
				lost := rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				return expiryReturn{}
			}},
		{name: "mail to a consumer the server removed with no floor read", want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, rig.sessionID)); err != nil {
					t.Fatalf("remove the session's consumer: %v", err)
				}
				lost := rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				return expiryReturn{}
			}},
		{name: "mail finished before a stop whose resume record is gone", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.store(t, rig.inbox())
				done := rig.finish(t, rig.attach(t, answerDone))
				rig.leave(t)
				if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: bus.SessionResumeSubject(rig.sessionID)}); err != nil {
					t.Fatalf("remove the session's resume record: %v", err)
				}
				rig.pass(t, walkedAge)
				rig.ageOut(t, rig.storeBeside(t))
				return expiryReturn{resume: &done}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			back := row.lose(t, rig)
			rig.requireGaps(t, "after "+row.name, back, row.want...)
			if row.pending > 0 {
				rig.awaitPending(t, rig.sessionID, row.pending)
			}
		})
	}
}

func TestALossIsNamedByItsOwnMessage(t *testing.T) {
	t.Parallel()
	t.Run("a later message still stored at the first return", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		first, second := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, first)
		told := rig.requireLoss(t, "with the later message still stored", back, first)
		rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		rig.ageOut(t, second)
		rig.requireLoss(t, "once the later message is lost too", back, second)
	})
	t.Run("an older message of a topic followed later", func(t *testing.T) {
		t.Parallel()
		const topic = "notifications.team.expiry-later"
		rig := newExpiryRig(t)
		rig.store(t, topic)
		back := expiryReturn{topics: []string{topic}, resume: &rig.resume}
		rig.requireNoLoss(t, "at the follow", back)
		lost := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		rig.requireLoss(t, "once the direct message is lost beside it", back, lost)
	})
	t.Run("a loss after a notice nobody confirmed", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		first := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, first)
		rig.requireLoss(t, "after the first loss", back, first)
		second := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, second)
		told := rig.requireLoss(t, "with the first notice unconfirmed", back, first)
		told = rig.requireLoss(t, "at the first notice's confirmation", back.confirming(told), second)
		rig.requireNoLoss(t, "at the second notice's confirmation", back.confirming(told))
	})
}

func TestALossIsToldAgainUntilTheClientConfirmsIt(t *testing.T) {
	t.Parallel()
	lose := func(t *testing.T, rig *expiryRig) uint64 {
		t.Helper()
		lost := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		return lost
	}
	t.Run("by an answer, a frame and the answer after a restart", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		told := rig.requireLoss(t, "after the loss", back, lose(t, rig))
		standIn := rig.attach(t, answerDone)
		next := rig.store(t, rig.inbox())
		requireFrameLoss(t, standIn.receive(t, 1)[0], *told)
		awaitAcked(t, rig.consumers, rig.sessionID, next)
		back.epoch = "epoch-2"
		rig.requireLoss(t, "after the client restarted", back, told.Sequence)
		rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		rig.requireNoLoss(t, "at the next registration", back)
		standIn.close()
		rig.requireLoss(t, "after a second loss with the same resume point", back, lose(t, rig))
	})
	t.Run("by a frame before any answer", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		rig.requireNoLoss(t, "at the client's first registration", back)
		lost := lose(t, rig)
		standIn := rig.attach(t, answerDone)
		rig.store(t, rig.inbox())
		requireFrameLoss(t, standIn.receive(t, 1)[0], lossKey{StreamID: rig.streamID(t), Sequence: lost})
		rig.requireLoss(t, "after the frame told it", back, lost)
	})
	t.Run("but once where an older client replaces it", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		rig.requireLoss(t, "after the loss", back, lose(t, rig))
		rig.requireGaps(t, "after the older client registered", back, true, false, false)
	})
}

var errClientGone = errors.New("the client closed its connection")

type unreachedClient struct {
	*httptest.ResponseRecorder
	write, flush error
	leave        func()
}

func (w *unreachedClient) Write(body []byte) (int, error) {
	if w.write != nil {
		return 0, w.write
	}
	return w.ResponseRecorder.Write(body)
}

func (w *unreachedClient) FlushError() error {
	if w.leave != nil {
		w.leave()
	}
	return w.flush
}

func TestAnOlderClientIsToldAgainAfterAnAnswerThatDidNotReachIt(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name      string
		unchanged bool
	}{{"a full registration", false}, {"an unchanged heartbeat", true}} {
		for _, failure := range []struct {
			name   string
			client func(leave func()) *unreachedClient
		}{
			{"whose write failed", func(func()) *unreachedClient { return &unreachedClient{write: errClientGone} }},
			{"whose write failed past its buffer", func(func()) *unreachedClient { return &unreachedClient{flush: errClientGone} }},
			{"whose client left before it was sent", func(leave func()) *unreachedClient { return &unreachedClient{leave: leave} }},
		} {
			t.Run(path.name+" "+failure.name, func(t *testing.T) {
				t.Parallel()
				rig := newExpiryRig(t)
				var standIn *sessionStandIn
				if path.unchanged {
					standIn = rig.attach(t, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
					rig.comeBack(t, expiryReturn{})
				}
				lost := rig.store(t, rig.inbox())
				if standIn != nil {
					standIn.receive(t, 1)
				}
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				kept, generation := rig.deps.consumers.registrations.get(rig.sessionID)
				if (kept != nil) != path.unchanged {
					t.Fatalf("UNKNOWN: the listener keeps the last registration: %t, want %t for %s", kept != nil, path.unchanged, path.name)
				}
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				client := failure.client(leave)
				client.ResponseRecorder = httptest.NewRecorder()
				rig.mux.ServeHTTP(client, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
					strings.NewReader(rig.registration(t, expiryReturn{}))).WithContext(ctx))
				requireStatus(t, client.ResponseRecorder, http.StatusOK, "the registration whose answer did not reach the client")
				if _, after := rig.deps.consumers.registrations.get(rig.sessionID); path.unchanged && after != generation {
					t.Fatalf("UNKNOWN: the registration took the full path, want the unchanged one")
				}
				rig.requireGaps(t, "after the answer that did not reach the client", expiryReturn{}, true, false)
			})
		}
	}
}

var errWalkEnded = errors.New("the listener ended before this write")

func isWalkPlace(key string) bool {
	return strings.Contains(key, ".") && !kvchunk.IsChunkKey(key) && !strings.HasPrefix(key, session.CensusKeyPrefix)
}

func TestNoFaultOfTheWalkLosesALoss(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.expiry-raced"
	endAt := func(probe *bucketWriteProbe, ends func(key string) bool) *atomic.Bool {
		reached := &atomic.Bool{}
		probe.beforeSend = func(_, key string) error {
			if ends(key) && reached.CompareAndSwap(false, true) {
				return errWalkEnded
			}
			return nil
		}
		return reached
	}
	restart := func(t *testing.T, rig *expiryRig, probe *bucketWriteProbe) {
		t.Helper()
		probe.beforeSend = nil
		rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
		rig.pass(t, walkedAge)
	}
	for _, row := range []struct {
		name string
		walk func(t *testing.T, rig *expiryRig, probe *bucketWriteProbe) (reached bool)
	}{
		{"a crash after the message is recorded and before the walk's place moves", func(t *testing.T, rig *expiryRig, probe *bucketWriteProbe) bool {
			reached := endAt(probe, isWalkPlace)
			rig.pass(t, walkedAge)
			restart(t, rig, probe)
			return reached.Load()
		}},
		{"a crash before the message is recorded", func(t *testing.T, rig *expiryRig, probe *bucketWriteProbe) bool {
			reached := endAt(probe, func(key string) bool { return key == rig.sessionID })
			rig.pass(t, walkedAge)
			restart(t, rig, probe)
			return reached.Load()
		}},
		{"a registration between the walk's read of the record and its write", func(t *testing.T, rig *expiryRig, probe *bucketWriteProbe) bool {
			var reached atomic.Bool
			body := rig.registration(t, expiryReturn{topics: []string{topic}})
			probe.beforeUpdate = func(key string) {
				if key != rig.sessionID || !reached.CompareAndSwap(false, true) {
					return
				}
				if recorder := rig.send(t, body); recorder.Code != http.StatusOK {
					t.Errorf("the registration under the walk's write was answered %d: %s", recorder.Code, recorder.Body.String())
				}
			}
			rig.pass(t, walkedAge)
			probe.beforeUpdate = nil
			record, found, err := rig.deps.known.Read(testwait.Context(t), rig.sessionID)
			if err != nil || !found || (reached.Load() && !slices.Contains(record.Topics, topic)) {
				t.Fatalf("after the walk's write the record holds the topics %v (found %t, %v), want the registration's %s kept", record.Topics, found, err, topic)
			}
			return reached.Load()
		}},
		{"the walk's write between a registration's read of the record and its write", func(t *testing.T, rig *expiryRig, _ *bucketWriteProbe) bool {
			body := rig.registration(t, expiryReturn{topics: []string{topic}})
			rig.deps.consumers.beforeRegister = sync.OnceFunc(func() { rig.pass(t, walkedAge) })
			recorder := rig.send(t, body)
			rig.deps.consumers.beforeRegister = nil
			if recorder.Code == http.StatusServiceUnavailable {
				recorder = rig.send(t, body)
			}
			requireStatus(t, recorder, http.StatusOK, "the registration the walk wrote under")
			return true
		}},
		{"a known-session copy that has not completed its first read", func(t *testing.T, rig *expiryRig, _ *bucketWriteProbe) bool {
			release := make(chan struct{})
			complete := sync.OnceFunc(func() { close(release) })
			t.Cleanup(complete)
			replaceWatcher(t, rig.deps.known, "watcher", "known session store", func(kv jetstream.KeyValue) jetstream.KeyValue {
				return heldScanKV{KeyValue: kv, release: release}
			})
			held := !rig.deps.known.Opened()
			rig.pass(t, walkedAge)
			complete()
			testwait.Eventually(t, "the known-session copy to complete its first read", rig.deps.known.Opened)
			rig.pass(t, walkedAge)
			return held
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			lost := rig.store(t, rig.inbox())
			reached := row.walk(t, rig, probe)
			rig.ageOut(t, lost)
			rig.requireGaps(t, "after "+row.name, expiryReturn{}, true, false)
			if !reached {
				t.Fatalf("UNKNOWN: the walk never met %s", row.name)
			}
		})
	}
}

func TestALossIsToldWhereTheSessionsRecordIsStoredInChunks(t *testing.T) {
	t.Parallel()
	client, url := recordSizeBus(t, 0)
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax))
	wide := wideTopics(recordTestTopicCount, recordTestLongToken, "legion-controller")
	wide = wide[:len(wide)-1]
	rig.join(t, expirySession, wide...)
	kv, err := client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if head, err := kv.Get(rig.sessionID); err != nil || !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("UNKNOWN: the session's record is not stored in chunks (%v)", err)
	}
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	rig.requireGaps(t, "after the loss", expiryReturn{topics: wide}, true, false)
}

func expiryCIMail(t *testing.T) (contracts.Envelope, contracts.Envelope) {
	t.Helper()
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "d1", EventID: "copy", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("the fixture's delivery has no CI copy")
	}
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	return contracts.GitHubCICopyReference(copied, receipt), receipt
}

func TestALostCIMessageIsToldOnlyToASessionItWasFor(t *testing.T) {
	t.Parallel()
	const repository, ci = "notifications.github.acme.widgets.>", "notifications.github.acme.widgets.ci.>"
	reference, receipt := expiryCIMail(t)
	for _, row := range []struct {
		name  string
		topic string
		item  contracts.Envelope
		told  bool
	}{
		{"a full CI message and a repository's wildcard", repository, receipt, false},
		{"a CI copy's reference and the repository's CI topic", ci, reference, false},
		{"a full CI message and the repository's CI topic", ci, receipt, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, row.topic)
			lost := rig.storeRaw(t, row.item.Topic, marshalListenerEnvelope(t, row.item))
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			back := expiryReturn{topics: []string{row.topic}}
			if row.told {
				rig.requireGaps(t, "after the loss", back, true, false)
				return
			}
			back.resume = &rig.resume
			rig.requireGaps(t, "after the loss", back, false, false)
		})
	}
}

func TestTheWalkFollowsTheStreamsOwnSettings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		interest  bool
		configure func(config *natsgo.StreamConfig)
		lose      func(t *testing.T, rig *expiryRig)
		want      []bool
	}{
		{name: "an age limit lowered to a day", want: []bool{true, false},
			configure: func(config *natsgo.StreamConfig) { config.MaxAge, config.Duplicates = 24*time.Hour, 24*time.Hour },
			lose: func(t *testing.T, rig *expiryRig) {
				lost := rig.store(t, rig.inbox())
				rig.pass(t, 17*time.Hour)
				rig.ageOut(t, lost)
			}},
		{name: "no age limit", want: []bool{false, false},
			configure: func(config *natsgo.StreamConfig) { config.MaxAge = 0 },
			lose: func(t *testing.T, rig *expiryRig) {
				rig.store(t, rig.inbox())
				rig.pass(t, 240*time.Hour)
			}},
		{name: "interest retention with the durable that keeps each message to its age", interest: true, want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) {
				lost := rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
			}},
		{name: "interest retention without that durable", interest: true, want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) {
				deleteRetentionDurable(t, rig.harness.client.JS())
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
			}},
		{name: "a limit that keeps one message of each subject", want: []bool{true, false},
			configure: func(config *natsgo.StreamConfig) { config.MaxMsgsPerSubject = 1 },
			lose: func(t *testing.T, rig *expiryRig) {
				rig.store(t, rig.inbox())
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
			}},
		{name: "an outage longer than the age limit", want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) {
				rig.ageOut(t, rig.store(t, rig.inbox()))
				rig.pass(t, 73*time.Hour)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := expiryRelay(t, bus.WithInterestRetention(row.interest))
			if row.interest {
				relay.harness.client.HoldRetention()
			}
			rig := expiryRigOn(t, relay)
			rig.join(t, expirySession)
			js := rig.harness.client.JS()
			if row.configure != nil {
				info, err := js.StreamInfo(bus.Stream)
				if err != nil {
					t.Fatalf("read the stream's settings: %v", err)
				}
				row.configure(&info.Config)
				testnats.UpdateStream(t, js, info.Config)
			}
			row.lose(t, rig)
			rig.requireGaps(t, "after "+row.name, expiryReturn{}, row.want...)
			rig.pass(t, 74*time.Hour)
			rig.requireGaps(t, "after the next pass", expiryReturn{}, false)
		})
	}
}

func TestALossIsToldOnlyWhereTheSessionMayReadTheMessage(t *testing.T) {
	t.Parallel()
	const reader = "ses_priv_reader"
	for _, row := range []struct {
		name string
		run  func(t *testing.T, access *privateRig, clock *edgeClock, rig *expiryRig)
	}{
		{"one of two lost messages forbidden since the walk", func(t *testing.T, access *privateRig, _ *edgeClock, rig *expiryRig) {
			back := expiryReturn{resume: &rig.resume}
			rig.storeProjectMail(t, "PRIV")
			second := rig.storeProjectMail(t, "SEC")
			rig.pass(t, walkedAge)
			rig.ageOut(t, second)
			access.makePrivate(t, "PRIV")
			told := rig.requireLoss(t, "with PRIV forbidden", back, second)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		}},
		{"both forbidden, then one permitted again", func(t *testing.T, access *privateRig, _ *edgeClock, rig *expiryRig) {
			back := expiryReturn{resume: &rig.resume}
			role := contracts.RoleTopicPrefix + "PRIV.lead-reviewer"
			first := rig.storeRaw(t, rig.inbox(), marshalListenerEnvelope(t, listenerTestEnvelope(role, "expiry-role")))
			rig.pass(t, walkedAge)
			second := rig.storeProjectMail(t, "SEC")
			rig.pass(t, walkedAge)
			rig.ageOut(t, second)
			access.makePrivate(t, "PRIV")
			access.makePrivate(t, "SEC")
			rig.requireNoLoss(t, "with both forbidden", back)
			access.makePublic(t, "PRIV")
			told := rig.requireLoss(t, "once PRIV is permitted again", back, first)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		}},
		{"a lower sequence permitted after a higher one was told", func(t *testing.T, access *privateRig, _ *edgeClock, rig *expiryRig) {
			back := expiryReturn{resume: &rig.resume}
			first, second := rig.storeProjectMail(t, "PRIV"), rig.storeProjectMail(t, "SEC")
			rig.pass(t, walkedAge)
			rig.ageOut(t, second)
			access.makePrivate(t, "PRIV")
			told := rig.requireLoss(t, "with PRIV forbidden", back, second)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
			access.makePublic(t, "PRIV")
			rig.requireLoss(t, "once PRIV is permitted again", back, first)
		}},
		{"both permitted, then a third lost", func(t *testing.T, _ *privateRig, _ *edgeClock, rig *expiryRig) {
			back := expiryReturn{resume: &rig.resume}
			first, second := rig.storeProjectMail(t, "PRIV"), rig.storeProjectMail(t, "SEC")
			rig.pass(t, walkedAge)
			rig.ageOut(t, second)
			told := rig.requireLoss(t, "with both permitted", back, first)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
			third := rig.storeProjectMail(t, "INFRA")
			rig.pass(t, walkedAge)
			rig.ageOut(t, third)
			rig.requireLoss(t, "after the third loss", back, third)
		}},
		{"a message permitted between a notice and its confirmation", func(t *testing.T, access *privateRig, _ *edgeClock, rig *expiryRig) {
			back := expiryReturn{resume: &rig.resume}
			first, second := rig.storeProjectMail(t, "PRIV"), rig.storeProjectMail(t, "SEC")
			rig.pass(t, walkedAge)
			rig.ageOut(t, second)
			access.makePrivate(t, "PRIV")
			told := rig.requireLoss(t, "with PRIV forbidden", back, second)
			access.makePublic(t, "PRIV")
			told = rig.requireLoss(t, "at the confirmation of the other message", back.confirming(told), first)
			rig.requireNoLoss(t, "at its own confirmation", back.confirming(told))
		}},
		{"a wildcard follower that may not read it beside one that may", func(t *testing.T, access *privateRig, _ *edgeClock, rig *expiryRig) {
			rig.comeBack(t, expiryReturn{topics: []string{issueWild}})
			token := access.personToken(reader, "INFRA", "PRIV")
			permitted := &expiryRig{relayRig: rig.relayRig, send: func(t *testing.T, body string) *httptest.ResponseRecorder {
				t.Helper()
				return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
			}}
			permitted.join(t, reader, issueWild)
			access.makePrivate(t, "PRIV")
			lost := rig.store(t, privEvent)
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			rig.requireNoLoss(t, "to the session whose token does not name PRIV", expiryReturn{resume: &rig.resume})
			permitted.requireLoss(t, "to the session whose token names PRIV", expiryReturn{topics: []string{issueWild}, resume: &permitted.resume}, lost)
		}},
		{"a list of private projects that cannot be read", func(t *testing.T, access *privateRig, clock *edgeClock, rig *expiryRig) {
			back := expiryReturn{resume: &rig.resume}
			lost := rig.storeProjectMail(t, "PRIV")
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			clock.advance(privateProjectsStale + time.Second)
			rig.requireUntold(t, "with the list unread", back)
			access.read(t)
			rig.requireLoss(t, "once the list is read", back, lost)
		}},
		{"a message withheld from the session while it ran", func(t *testing.T, access *privateRig, _ *edgeClock, rig *expiryRig) {
			withheld := rig.storeProjectMail(t, "PRIV")
			rig.pass(t, walkedAge)
			access.makePrivate(t, "PRIV")
			rig.attach(t, answerDone)
			awaitAcked(t, rig.consumers, rig.sessionID, withheld)
			rig.ageOut(t, withheld)
			access.makePublic(t, "PRIV")
			rig.requireNoLoss(t, "once PRIV is permitted again", expiryReturn{resume: &rig.resume})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := &edgeClock{}
			access := newPrivateRigWith(t, privateRigOptions{now: clock.now})
			access.relays.setOwned(false)
			rig := expiryRigOn(t, access.relayRig)
			token := access.namedToken(privIntruder, "INFRA")
			rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
				t.Helper()
				return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
			}
			rig.join(t, privIntruder)
			row.run(t, access, clock, rig)
		})
	}
}

func TestALostGitHubMessageIsToldOnlyWhereTheProjectHoldsItsRepository(t *testing.T) {
	t.Parallel()
	const topic = "notifications.github.acme.two.>"
	for _, row := range []struct {
		name string
		run  func(t *testing.T, edge *edgeRig, rig *expiryRig, back expiryReturn, lost uint64)
	}{
		{"a repository the project holds", func(t *testing.T, _ *edgeRig, rig *expiryRig, back expiryReturn, lost uint64) {
			told := rig.requireLoss(t, "after the loss", back, lost)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		}},
		{"a repository that left the project and came back", func(t *testing.T, edge *edgeRig, rig *expiryRig, back expiryReturn, lost uint64) {
			edge.repositories.answer("PRIV", "acme/pub")
			edge.tick(t)
			rig.requireNoLoss(t, "with acme/two gone from the project", back)
			edge.repositories.answer("PRIV", "acme/pub", "acme/two")
			edge.tick(t)
			rig.requireLoss(t, "once acme/two is back", back, lost)
		}},
		{"a list of repositories that cannot be read", func(t *testing.T, edge *edgeRig, rig *expiryRig, back expiryReturn, lost uint64) {
			edge.repositories.failWith(http.StatusServiceUnavailable)
			edge.clock.advance(edgeRepositoryAnswerLife + time.Second)
			edge.tick(t)
			rig.requireUntold(t, "with the list unread", back)
			edge.repositories.failWith(0)
			edge.tick(t)
			rig.requireLoss(t, "once the list is read", back, lost)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			edge := newEdgeRig(t)
			edge.relays.setOwned(false)
			rig := expiryRigOn(t, edge.relayRig)
			token := edge.personToken(expirySession, "PRIV")
			rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
				t.Helper()
				return edge.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
			}
			rig.join(t, expirySession, topic)
			item := edge.storeGithubEvent(t, "acme/two", "pr.7")
			lost, err := edge.harness.client.LastStoredSequence(testwait.Context(t), item.Topic)
			if err != nil {
				t.Fatalf("read the sequence of the stored event: %v", err)
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			row.run(t, edge, rig, expiryReturn{resume: &rig.resume}, lost)
		})
	}
}
