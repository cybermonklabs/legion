//go:build testhooks

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const walkedAge = 49 * time.Hour

const expirySession = "ses_expiry"

type lossKey struct {
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
}

// aheadClock is the real clock, ahead by as much as a rig's last walk was.
type aheadClock struct {
	clock.Clock
	ahead atomic.Int64
}

// newAheadClock is for a rig whose relays run before expiryRigOn gets it: they read their clock from then on.
func newAheadClock() *aheadClock { return &aheadClock{Clock: clock.Real()} }

func (c *aheadClock) set(now time.Time) { c.ahead.Store(int64(time.Until(now))) }

func (c *aheadClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *aheadClock) real(at time.Time) time.Time { return at.Add(-time.Duration(c.ahead.Load())) }

func (c *aheadClock) NewTimerAt(at time.Time) clock.Timer { return c.Clock.NewTimerAt(c.real(at)) }

func (c *aheadClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.Clock.WithDeadline(ctx, c.real(at))
}

func (c *aheadClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return c.Clock.WithDeadlineCause(ctx, c.real(at), cause)
}

type expiryRig struct {
	*relayRig
	elsewhere *sessionRelays
	ahead     *aheadClock
	times     *randomTime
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
	return expiryRelayOn(t, expiryURL(t), options...)
}

func expiryRelayOn(t *testing.T, url string, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	client := relayRigClient(t, url, append([]bus.ConnectOption{bus.WithKeepInterval(backgroundReadsHeld)}, options...)...)
	return newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
}

// activeElsewhere is an active listener on another machine. It leads the walk while the rig's own listener stands by, and
// it relays and reconciles none of the rig's sessions.
func activeElsewhere(standby *sessionRelays) *sessionRelays {
	elsewhere := &sessionRelays{machineID: "expiry-elsewhere", sessions: standby.sessions, logger: standby.logger}
	elsewhere.setOwned(endlessTerm())
	return elsewhere
}

func expiryRigOn(t *testing.T, relay *relayRig, options ...session.KnownSessionsOption) *expiryRig {
	t.Helper()
	rig := unwalkedExpiryRigOn(t, relay, options...)
	rig.pass(t, 0)
	return rig
}

func unwalkedExpiryRigOn(t *testing.T, relay *relayRig, options ...session.KnownSessionsOption) *expiryRig {
	t.Helper()
	rig := &expiryRig{relayRig: relay, elsewhere: activeElsewhere(relay.relays), send: func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		relay.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		return recorder
	}}
	if times, known := serverTimes.Load(relay.url); known {
		rig.times = times.(*randomTime)
	}
	switch held := relay.relays.clock.(type) {
	case nil:
		rig.ahead = newAheadClock()
		relay.relays.clock = rig.ahead
	case *aheadClock:
		rig.ahead = held
	}
	rig.setClock(rig.now())
	known := relay.deps.known
	if known == nil {
		known = openKnownSessionsOn(t, relay.harness.client.Conn, time.Now, options...)
	}
	rig.serve(known)
	return rig
}

func newExpiryRig(t *testing.T, topics ...string) *expiryRig {
	t.Helper()
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expirySession, topics...)
	return rig
}

// setClock moves the listener's clock to now, and the times that its server tells. A server's time never goes back, so
// it stays where another rig of the test has moved it further.
func (r *expiryRig) setClock(now time.Time) {
	if r.times != nil {
		r.times.reach(now)
		now = r.reached(now)
	}
	if r.ahead != nil {
		r.ahead.set(now)
	}
	if r.times == nil {
		return
	}
	// Records hold milliseconds, so a clock between two of them would give an age that is off by the rest.
	if fake, held := r.relays.clock.(*clocktest.Fake); held && now.Truncate(time.Millisecond).After(fake.Now()) {
		fake.Set(now.Truncate(time.Millisecond))
	}
}

// leader is the active listener whose walk moves the place now.
func (r *expiryRig) leader() *sessionRelays {
	leader := r.relays
	if !leader.owned.Load() {
		leader = r.elsewhere
		leader.cfg, leader.clock = r.relays.cfg, r.relays.clock
	}
	r.deps.consumers.outcomes.follow(leader)
	return leader
}

// led lets either listener lead the next walk with no wait for the end of the place's lease. It also gives both the
// stream's last sequence, which a listener in production notes in a cycle of its own: a second cycle here would add its
// reads to those that a test counts or holds.
func (r *expiryRig) led(leader *sessionRelays) {
	for _, relays := range []*sessionRelays{r.relays, r.elsewhere} {
		relays.expiry.revision = leader.expiry.revision
		relays.expiry.maxAge.Store(leader.expiry.maxAge.Load())
		relays.expiry.marks.Store(leader.expiry.marks.Load())
	}
}

func (r *expiryRig) walkAt(ctx context.Context, now time.Time) error {
	r.setClock(now)
	leader := r.leader()
	defer r.led(leader)
	return leader.walkExpiry(ctx, r.reached(now))
}

func (r *expiryRig) movePlace(ctx context.Context, now time.Time) (session.ExpiryWalk, error) {
	leader := r.leader()
	defer r.led(leader)
	return leader.moveExpiryPlace(ctx, leader.newExpiryCycle(now))
}

// reached is now, or the server's time where that has been moved on beyond it.
func (r *expiryRig) reached(now time.Time) time.Time {
	if held := r.now(); held.Sub(now) > time.Minute {
		return held.Truncate(time.Millisecond)
	}
	return now
}

func (r *expiryRig) now() time.Time {
	if r.times != nil {
		return r.times.now()
	}
	if r.ahead != nil {
		return r.ahead.Now()
	}
	return time.Now()
}

// aged is the time at which the newest message of the stream is age old, and the server's present time for an age of 0.
func (r *expiryRig) aged(t *testing.T, age time.Duration) time.Time {
	t.Helper()
	if r.times == nil {
		t.Fatal("UNKNOWN: the test cannot move the time of this rig's server on; the rig has to dial the address of expiryURL or timedURL")
	}
	if age == 0 {
		return r.now()
	}
	info, err := r.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's newest message: %v", err)
	}
	if info.State.LastSeq == 0 {
		return r.now().Add(age)
	}
	return info.State.LastTime.Add(age)
}

// pass is one cycle of the active listener's stream pass when the newest message of the stream is ahead old, and then of
// the rig's own where that one stands by.
func (r *expiryRig) pass(t *testing.T, ahead time.Duration) {
	t.Helper()
	r.awaitAnswersJudged(t)
	leader := r.leader()
	r.observe(t, leader, ahead)
	r.led(leader)
	if leader != r.relays {
		r.observe(t, r.relays, ahead)
	}
}

func (r *expiryRig) observe(t *testing.T, relays *sessionRelays, ahead time.Duration) {
	t.Helper()
	now := r.aged(t, ahead)
	r.setClock(now)
	fake := clocktest.New(r.reached(now))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := startPresenceObserver(ctx, relays, streamPresenceReads{consumers: r.deps.consumers.consumers, client: r.harness.client},
		fake, presenceInterval, logging.New("test"))
	due := fake.Now().Add(presenceInterval)
	fake.AwaitArmedAt(t, "the listener's stream pass", due)
	fake.Set(due)
	fake.AwaitArmedAt(t, "the end of the listener's stream pass", due.Add(presenceInterval))
	stop()
	testwait.Receive(t, "the listener's stream passes to stop", done)
}

func (r *expiryRig) answered(t *testing.T, sequence uint64) {
	t.Helper()
	r.writeAnswer(t, session.ExpiryKey{StreamID: r.streamID(t), Sequence: sequence})
}

func (r *expiryRig) writeAnswer(t testing.TB, key session.ExpiryKey) {
	t.Helper()
	r.relays.framesMu.Lock()
	write := r.relays.writeAnswerLocked(r.sessionID, key, nil)
	r.relays.framesMu.Unlock()
	testwait.Receive(t, "the write of the answer to end", write.ended)
}

// takes lets the session take a message. Until it does, or comes back after a stop, it hears of no further loss.
func (r *expiryRig) takes(t *testing.T) {
	t.Helper()
	r.answered(t, r.resume)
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
	return r.storeRaw(t, r.inbox(), dispatchComment(t, project, "a comment", r.inbox(), ""))
}

func (r *expiryRig) storedAt(t *testing.T, sequence uint64) time.Time {
	t.Helper()
	stored, err := r.harness.client.JS().GetMsg(bus.Stream, sequence)
	if err != nil {
		t.Fatalf("read when the message at %d was stored: %v", sequence, err)
	}
	return stored.Time
}

// awaitAnswersJudged waits until no judgement after an answer is running. One that reads after the clock's jump finds the
// answered mail gone from the stream, and tells a possible loss that is none.
func (r *expiryRig) awaitAnswersJudged(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the judgement after the last answer to end", func() bool {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		return len(r.relays.judgingAnswers) == 0
	})
}

// ageOut lets the messages through the one at through reach their age, and removes them as the server does then.
func (r *expiryRig) ageOut(t *testing.T, through uint64) {
	t.Helper()
	r.awaitAnswersJudged(t)
	info, err := r.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's age limit: %v", err)
	}
	// A message that was deleted, or that has aged out before, has no time any more: the last one before it gives the time.
	for sequence := through; sequence >= max(info.State.FirstSeq, 1); sequence-- {
		stored, err := r.harness.client.JS().GetMsg(bus.Stream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read when the message at %d was stored: %v", sequence, err)
		}
		r.setClock(stored.Time.Add(info.Config.MaxAge + time.Millisecond).Truncate(time.Millisecond))
		break
	}
	if err := r.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		t.Fatalf("remove the messages through %d from the stream: %v", through, err)
	}
}

func (r *expiryRig) leave(t *testing.T) {
	t.Helper()
	awaitSessionConsumerStored(t, testnats.Connect(t, r.url), r.sessionID)
	r.deregister(t, r.sessionID, "")
	r.awaitNoConsumer(t, r.sessionID)
}

func (r *expiryRig) attach(t *testing.T, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	standIn := startSessionStandIn(t, r.url, r.sessionID, answer)
	r.relays.setOwned(endlessTerm())
	return standIn
}

// runSessions makes the rig's listener active, with a client for each session that takes its mail and finishes none.
func (r *expiryRig) runSessions(t *testing.T, sessionIDs ...string) []*sessionStandIn {
	t.Helper()
	standIns := make([]*sessionStandIn, len(sessionIDs))
	for i, sessionID := range sessionIDs {
		standIns[i] = startSessionStandIn(t, r.url, sessionID, answerReceived)
	}
	r.relays.setOwned(endlessTerm())
	return standIns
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
	r.joinAs(t, sessionID, expiryReturn{topics: topics})
}

func (r *expiryRig) joinAs(t *testing.T, sessionID string, first expiryReturn) {
	t.Helper()
	r.sessionID = sessionID
	answer := r.comeBack(t, first)
	requireNoLossIn(t, "at the first registration of "+sessionID, answer)
	if answer.start == 0 {
		t.Fatalf("the first registration's answer names no consumer start: %s", answer.raw)
	}
	r.resume = answer.start - 1
}

// awaitStartJudged waits until the judgement beside the start of the session's relay has ended, so that the next write of
// the record is not its write. The caller has a frame of that relay, which comes after the judgement began.
func (r *expiryRig) awaitStartJudged(t *testing.T) {
	t.Helper()
	r.awaitStartsJudged(t, 1)
}

func (r *expiryRig) awaitStartsJudged(t *testing.T, sessions int) {
	t.Helper()
	testwait.Eventually(t, "the judgement beside each relay's start to end", func() bool { return r.startsJudged(sessions) })
}

func (r *expiryRig) startsJudged(sessions int) bool {
	r.relays.runs.mu.Lock()
	defer r.relays.runs.mu.Unlock()
	return r.relays.runs.n == sessions
}

func (r *expiryRig) awaitRelayStarted(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the session's relay to have its consumer", func() bool {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		for record := range r.relays.records {
			if run := record.owner; run != nil && run.stands() {
				return true
			}
		}
		return false
	})
}

func (r *relayRun) stands() bool {
	r.standingMu.Lock()
	defer r.standingMu.Unlock()
	return r.standing != nil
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
	requireNoLossIn(t, when, r.comeBack(t, back))
}

func requireNoLossIn(t *testing.T, when string, answer expiryAnswer) {
	t.Helper()
	if answer.gap || answer.key != nil {
		t.Fatalf("%s: the answer tells a gap, want none: %s", when, answer.raw)
	}
}

func (r *expiryRig) requireLoss(t *testing.T, when string, back expiryReturn, lost uint64) *lossKey {
	t.Helper()
	back.confirms = true
	return r.requireLossIn(t, when, r.comeBack(t, back), lost)
}

func (r *expiryRig) requireLossIn(t *testing.T, when string, answer expiryAnswer, lost uint64) *lossKey {
	t.Helper()
	if !answer.gap || answer.key == nil {
		t.Fatalf("%s: the answer tells no gap with a key: %s", when, answer.raw)
	}
	r.requireReported(t, when, *answer.key, r.lossKeys(t, lost)...)
	return answer.key
}

func (r *expiryRig) lossKeys(t *testing.T, lost uint64) []session.ExpiryKey {
	t.Helper()
	streamID := r.streamID(t)
	return []session.ExpiryKey{{StreamID: streamID, Sequence: lost}, {StreamID: session.AfterKeyStream(streamID), Sequence: lost}}
}

func (r *expiryRig) frontKey(t *testing.T, gone uint64) session.ExpiryKey {
	t.Helper()
	return session.ExpiryKey{StreamID: session.FrontKeyStream(r.streamID(t)), Sequence: gone}
}

func (r *expiryRig) requireReported(t *testing.T, when string, key lossKey, want ...session.ExpiryKey) {
	t.Helper()
	var named []session.ExpiryKey
	testwait.Eventually(t, fmt.Sprintf("%s: the record to hold the notice %+v", when, key), func() bool {
		named = r.reported(t, r.sessionID, key)
		return named != nil
	})
	if !slices.ContainsFunc(want, func(want session.ExpiryKey) bool { return slices.Contains(named, want) }) {
		t.Fatalf("%s: the notice %+v names %+v, want one of %+v", when, key, named, want)
	}
}

func (r *expiryRig) reported(t *testing.T, sessionID string, key lossKey) []session.ExpiryKey {
	t.Helper()
	record, found, err := r.deps.known.Read(testwait.Context(t), sessionID)
	if err != nil || !found || record.Expiry == nil {
		return nil
	}
	for _, report := range record.Expiry.Reports {
		if report.Key == session.ExpiryKey(key) {
			return append(append([]session.ExpiryKey{}, report.Losses...), report.Notices...)
		}
	}
	return nil
}

func (r *expiryRig) requireFront(t *testing.T, when string, back expiryReturn, gone uint64) *lossKey {
	t.Helper()
	back.confirms = true
	answer := r.comeBack(t, back)
	if !answer.gap || answer.key == nil {
		t.Fatalf("%s: the answer tells no gap with a key: %s", when, answer.raw)
	}
	r.requireReported(t, when, *answer.key, r.frontKey(t, gone))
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

func (r *expiryRig) readPlace(t *testing.T) session.ExpiryWalk {
	t.Helper()
	walk, _, found, err := r.deps.known.ReadExpiryWalk(testwait.Context(t))
	if err != nil || !found {
		t.Fatalf("read the walk's place: found %t, %v", found, err)
	}
	return walk
}

func (r *expiryRig) readExpiry(t testing.TB, sessionID string) session.KnownExpiry {
	t.Helper()
	record, found, err := r.deps.known.Read(testwait.Context(t), sessionID)
	if err != nil || !found || record.Expiry == nil {
		t.Fatalf("read what %s is owed: found %t, recorded %t, %v", sessionID, found, record.Expiry != nil, err)
	}
	return *record.Expiry
}

func expirySequences(candidates []session.ExpiryCandidate) []uint64 {
	var sequences []uint64
	for _, candidate := range candidates {
		sequences = append(sequences, candidate.Sequence)
	}
	return sequences
}

func (r *expiryRig) requireFrameNames(t *testing.T, frame relayedFrame, want ...session.ExpiryKey) lossKey {
	t.Helper()
	header := frame.msg.Header
	sequence, err := strconv.ParseUint(header.Get("Envoy-Gap-Stream-Seq"), 10, 64)
	if header.Get(bus.RelayHeaderGap) != "true" || err != nil {
		t.Fatalf("the frame of stream sequence %d carries the headers %v, want a gap with a key", frame.seq, header)
	}
	key := lossKey{StreamID: header.Get("Envoy-Gap-Stream-Id"), Sequence: sequence}
	r.requireReported(t, fmt.Sprintf("by the frame of stream sequence %d", frame.seq), key, want...)
	return key
}

func TestTheWalkOwesNothingToASessionThatTheNewSideServes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		moves func(t *testing.T, rig *expiryRig, records *moveRecords)
		owed  bool
	}{
		{name: "its move has ended there", moves: func(t *testing.T, rig *expiryRig, records *moveRecords) {
			rig.leave(t)
			records.put(t, expirySession, moveEnded(native.SideNative, false))
			records.look(t)
		}},
		{name: "its open move permits the delete of the old consumer", moves: func(t *testing.T, rig *expiryRig, records *moveRecords) {
			records.put(t, expirySession, moveDeletes)
			records.look(t)
			rig.awaitNoConsumer(t, expirySession)
		}},
		{name: "its move has ended there, and the listener has not looked at the records yet", moves: func(t *testing.T, rig *expiryRig, records *moveRecords) {
			rig.leave(t)
			records.put(t, expirySession, moveEnded(native.SideNative, false))
		}},
		{name: "its open move can still go back", owed: true, moves: func(t *testing.T, _ *expiryRig, records *moveRecords) {
			records.put(t, expirySession, moveOpen)
			records.look(t)
		}},
		{name: "its program names the new side, and no record says so", owed: true, moves: func(t *testing.T, _ *expiryRig, records *moveRecords) {
			records.look(t)
			records.delivery.paths.Hear(expirySession, true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			records := followMoves(t, rig.sessionConsumerRig)
			rig.relays.setOwned(endlessTerm())
			row.moves(t, rig, records)
			mail := session.ExpiryKey{StreamID: rig.streamID(t), Sequence: rig.store(t, rig.inbox())}
			rig.pass(t, walkedAge)
			if through := rig.readPlace(t).Through; through < mail.Sequence {
				t.Fatalf("the walk stands at %d, want it past the session's mail at %d", through, mail.Sequence)
			}
			record, found, err := rig.deps.known.Read(testwait.Context(t), expirySession)
			if err != nil || !found {
				t.Fatalf("read the session's record: found %t, %v", found, err)
			}
			if owed := record.Expiry.Owes(mail); owed != row.owed {
				t.Errorf("the record owes the session its mail: %t, want %t", owed, row.owed)
			}
		})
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
		rig.takes(t)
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
				beside := rig.storeBeside(t)
				rig.pass(t, walkedAge+time.Hour)
				rig.ageOut(t, beside)
				return expiryReturn{resume: &done}
			}},
		{name: "mail it finished just before it expired", want: []bool{false, false},
			lose: func(t *testing.T, rig *expiryRig) expiryReturn {
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				done := rig.finish(t, rig.attach(t, answerDone))
				rig.ageOut(t, done)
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
				rig.removeConsumer(t)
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
				beside := rig.storeBeside(t)
				rig.pass(t, walkedAge)
				rig.ageOut(t, beside)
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
		rig.leave(t)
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
		rig.takes(t)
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
		lost := lose(t, rig)
		told := rig.requireLoss(t, "after the loss", back, lost)
		standIn := rig.attach(t, answerDone)
		frame := rig.awaitNoticeFrame(t, standIn)
		if again := rig.requireFrameNames(t, frame, rig.lossKeys(t, lost)...); again != *told {
			t.Fatalf("the frame tells the loss under %+v, want the answer's %+v", again, *told)
		}
		awaitAcked(t, rig.consumers, rig.sessionID, frame.seq)
		back.epoch = "epoch-2"
		if again := rig.requireLoss(t, "after the client restarted", back, lost); *again != *told {
			t.Fatalf("the answer after the restart tells the loss under %+v, want the first one's %+v", *again, *told)
		}
		rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		rig.requireNoLoss(t, "at the next registration", back)
		standIn.close()
		rig.takes(t)
		rig.requireLoss(t, "after a second loss with the same resume point", back, lose(t, rig))
	})
	t.Run("by the next registration after its relay's judgement was refused", func(t *testing.T) {
		t.Parallel()
		probe := &bucketWriteProbe{}
		rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
		rig.join(t, expirySession)
		back := expiryReturn{resume: &rig.resume}
		rig.requireNoLoss(t, "before the loss", back)
		lost := lose(t, rig)
		conflicts := probe.conflicts.Load()
		probe.set(func() {
			probe.beforeUpdate = func(key string) {
				if key == rig.sessionID {
					if err := putStoredAgain(probe.KeyValue, key); err != nil {
						t.Errorf("move the record under the start's judgement: %v", err)
					}
				}
			}
		})
		standIn := rig.attach(t, answerDone)
		testwait.Eventually(t, "the start's judgement to lose its record revision", func() bool {
			return strings.Contains(rig.harness.logs.String(), "session relay could not judge the session's expired mail")
		})
		probe.set(func() { probe.beforeUpdate = nil })
		if probe.conflicts.Load() <= conflicts {
			t.Fatal("UNKNOWN: the start's judgement met no conflicting write")
		}
		rig.requireOwed(t, "after the start's judgement was refused", lost)
		if reports := rig.readExpiry(t, rig.sessionID).Reports; len(reports) != 0 {
			t.Fatalf("the refused judgement left the reports %+v, want none", reports)
		}
		rig.store(t, rig.inbox())
		requireFrameWithoutGap(t, standIn.receive(t, 1)[0])
		rig.requireLoss(t, "at the registration after the refused judgement", back, lost)
	})
	t.Run("by a frame before any answer", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		rig.requireNoLoss(t, "at the client's first registration", back)
		lost := lose(t, rig)
		standIn := rig.attach(t, answerDone)
		rig.requireFrameNames(t, rig.awaitNoticeFrame(t, standIn), rig.lossKeys(t, lost)...)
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
					rig.requireGaps(t, "before any mail left", expiryReturn{}, false, false)
				}
				lost := rig.store(t, rig.inbox())
				if standIn != nil {
					standIn.receive(t, 1)
					rig.awaitStartJudged(t)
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
	return strings.Contains(key, ".") && !kvchunk.IsChunkKey(key)
}

func TestNoFaultOfTheWalkLosesALoss(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.expiry-raced"
	endAt := func(probe *bucketWriteProbe, ends func(key string) bool) *atomic.Bool {
		reached := &atomic.Bool{}
		probe.set(func() {
			probe.beforeSend = func(_, key string) error {
				if ends(key) && reached.CompareAndSwap(false, true) {
					return errWalkEnded
				}
				return nil
			}
		})
		return reached
	}
	restart := func(t *testing.T, rig *expiryRig, probe *bucketWriteProbe) {
		t.Helper()
		probe.set(func() { probe.beforeSend = nil })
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
			probe.set(func() {
				probe.beforeUpdate = func(key string) {
					if key != rig.sessionID || !reached.CompareAndSwap(false, true) {
						return
					}
					if recorder := rig.send(t, body); recorder.Code != http.StatusOK {
						t.Errorf("the registration under the walk's write was answered %d: %s", recorder.Code, recorder.Body.String())
					}
				}
			})
			rig.pass(t, walkedAge)
			probe.set(func() { probe.beforeUpdate = nil })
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

func TestTheWalksPlaceMovesEachCycleWhereABatchOutlastsTheBudget(t *testing.T) {
	t.Parallel()
	const (
		knownSessions = 7_000
		running       = 10
		topics        = 250
		batch         = 256
		cycles        = 3
		recordCost    = 200 * time.Millisecond
	)
	sessionID := func(i int) string { return fmt.Sprintf("ses_expiry_scale_%05d", i) }
	topic := func(i int) string { return fmt.Sprintf("notifications.team.expiry-scale-%03d", i%topics) }
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	probe := &bucketWriteProbe{}
	relay := expiryRelay(t)
	relay.relays.clock = fake
	rig := expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
	for i := range running {
		rig.join(t, sessionID(i), topic(i))
	}
	var stopped storedRecords
	for i := running; i < knownSessions; i++ {
		stopped.follows(sessionID(i), []string{topic(i)}, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), stopped)
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("UNKNOWN: the listener's copy of the known-session records did not catch up: %+v, %v", observed, err)
	}
	held := 0
	for i := range knownSessions {
		if _, known := rig.deps.known.Get(sessionID(i)); known {
			held++
		}
	}
	if held != knownSessions {
		t.Fatalf("UNKNOWN: the listener's copy holds %d known-session records, want %d", held, knownSessions)
	}
	messages := make([]uint64, batch)
	for i := range messages {
		messages[i] = rig.store(t, topic(i))
	}

	probe.set(func() { probe.after = func(observedBucketWrite) { fake.Advance(recordCost) } })
	place := rig.readPlace(t).Through
	for cycle := 1; cycle <= cycles; cycle++ {
		written, began, now := probe.writes.Load(), time.Now(), time.Now().Add(walkedAge+time.Duration(cycle)*presenceInterval)
		rig.setClock(now)
		budget, cancel := fake.WithTimeout(ctx, expiryWalkBudget)
		walkErr := rig.walkAt(budget, now)
		cancel()
		took, next := time.Since(began), rig.readPlace(t).Through
		written = probe.writes.Load() - written
		t.Logf("cycle %d took %s, wrote the known-session bucket %d times and moved the walk's place from %d to %d (%v)", cycle, took, written, place, next, walkErr)
		if next <= place {
			t.Fatalf("cycle %d wrote the known-session bucket %d times and left the walk's place at %d, want it moved through each message whose recipients are all recorded (the walk's answer: %v)", cycle, written, place, walkErr)
		}
		if next >= messages[batch-1] {
			t.Fatalf("UNKNOWN: cycle %d walked the whole batch, so its budget cut nothing short", cycle)
		}
		place = next
	}

	streamID := rig.streamID(t)
	for i, sequence := range messages {
		if sequence > place {
			break
		}
		for recipient := i % topics; recipient < knownSessions; recipient += topics {
			record, found, err := rig.deps.known.Read(ctx, sessionID(recipient))
			if err != nil || !found {
				t.Fatalf("read the record of %s: found %t, %v", sessionID(recipient), found, err)
			}
			if record.Expiry == nil || !slices.ContainsFunc(record.Expiry.Owed, func(owed session.ExpiryCandidate) bool {
				return owed.StreamID == streamID && owed.Sequence <= sequence
			}) {
				t.Fatalf("the walk's place is %d, past the message at %d, and the record of %s holds nothing owed at or before that message", place, sequence, sessionID(recipient))
			}
		}
	}
}

// waitingClock is a clock on which each wait takes at least a second.
type waitingClock struct{ *clocktest.Fake }

func (c waitingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(max(d, time.Second))
	return ctx.Err()
}

func TestAWalkComesToTheNextSessionPastARecordThatOthersKeepWriting(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.expiry-beaten"
	sessions := []string{"ses_expiry_beaten_1", "ses_expiry_beaten_2"}
	fake, probe := clocktest.New(time.Now()), &bucketWriteProbe{}
	relay := expiryRelay(t)
	relay.relays.clock = fake
	rig := expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
	for _, sessionID := range sessions {
		rig.join(t, sessionID, topic)
	}
	broad := rig.store(t, topic)
	rig.setClock(rig.aged(t, walkedAge))
	other := openKnownBucket(t, rig.url)
	var beaten atomic.Pointer[string]
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if !slices.Contains(sessions, key) {
				return nil
			}
			beaten.CompareAndSwap(nil, &key)
			if key != *beaten.Load() {
				return nil
			}
			return putStoredAgain(other, key)
		}
	})
	owed := func(sessionID string) []uint64 {
		t.Helper()
		record, _, err := rig.deps.known.Read(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the record of %s: %v", sessionID, err)
		}
		if record.Expiry == nil {
			return nil
		}
		return expirySequences(record.Expiry.Owed)
	}
	rig.relays.clock = waitingClock{fake}
	began := fake.Now()
	place, err := rig.movePlace(testwait.Context(t), began)
	took := fake.Now().Sub(began)
	rig.relays.clock = fake
	if beaten.Load() == nil {
		t.Fatalf("UNKNOWN: the walk wrote no session's record (%v)", err)
	}
	busy, next := *beaten.Load(), sessions[0]
	if next == busy {
		next = sessions[1]
	}
	if got := owed(next); !slices.Equal(got, []uint64{broad}) {
		t.Errorf("after a cycle of %s in which others kept writing the record of %s (%v), %s is owed %v, want the message at %d", took, busy, err, next, got, broad)
	}
	if !errors.Is(err, session.ErrRecordWrittenSince) || place.Through >= broad {
		t.Errorf("the walk stands at %d with the error %v, want it before the message at %d, which %s is not recorded for", place.Through, err, broad, busy)
	}

	probe.set(func() { probe.beforeSend = nil })
	if place, err = rig.movePlace(testwait.Context(t), fake.Now()); err != nil || place.Through < broad {
		t.Fatalf("with no other writer the walk stands at %d (%v), want it past the message at %d", place.Through, err, broad)
	}
	for _, sessionID := range sessions {
		if got := owed(sessionID); !slices.Equal(got, []uint64{broad}) {
			t.Errorf("after the next cycle %s is owed %v, want the message at %d once", sessionID, got, broad)
		}
	}
}

func TestAWalkStoppedInsideAMessageReadsNoRecipientOfItAgain(t *testing.T) {
	t.Parallel()
	const topic, reader = "notifications.team.expiry-broad", "ses_expiry_reader"
	owing := []string{"ses_expiry_broad_1", "ses_expiry_broad_2", "ses_expiry_broad_3", "ses_expiry_broad_4", "ses_expiry_broad_5"}
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	probe := &bucketWriteProbe{}
	relay := expiryRelay(t)
	relay.relays.clock = fake
	rig := expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
	var stopped storedRecords
	for _, sessionID := range append(slices.Clone(owing), reader) {
		stopped.follows(sessionID, []string{topic}, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), stopped)
	broad := rig.store(t, topic)
	startAt := func(sessionID string, start uint64) {
		t.Helper()
		if _, err := rig.consumers.Ensure(ctx, sessionID, sessionConsumerFilter(sessionID, []string{topic}), start); err != nil {
			t.Fatalf("make the consumer of %s: %v", sessionID, err)
		}
	}
	for _, sessionID := range owing {
		startAt(sessionID, broad)
	}
	startAt(reader, broad+1)
	wire := watchCauseWire(t, rig.url, "$JS.API.CONSUMER.INFO.>", "$JS.API.STREAM.MSG.GET.>")
	probe.set(func() { probe.after = func(observedBucketWrite) { fake.Advance(expiryWalkTime / 2) } })
	start := time.Now().Add(walkedAge)
	walk := func(cycle int) session.ExpiryWalk {
		t.Helper()
		if err := rig.walkAt(ctx, start.Add(time.Duration(cycle)*presenceInterval)); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		return rig.readPlace(t)
	}

	before := rig.readPlace(t)
	for cycle := 1; cycle <= 2; cycle++ {
		if place := walk(cycle); place.Through != before.Through || place.StoredAt != before.StoredAt {
			t.Fatalf("cycle %d, which its budget ended after two of the message's five records, saved the place %+v, want %+v left as it was", cycle, place, before)
		}
	}
	if place := walk(3); place.Through < broad {
		t.Fatalf("the cycle that recorded the message's last recipient left the place at %d, want it past the message at %d", place.Through, broad)
	}
	later := rig.store(t, topic)
	start = rig.aged(t, walkedAge)
	probe.set(func() { probe.after = nil })
	if place := walk(4); place.Through != later {
		t.Fatalf("the cycle after the next message left the place at %d, want %d", place.Through, later)
	}

	wire.syncRig(t, rig.sessionConsumerRig)
	requests, _ := heartbeatRequests(t, wire, 0, "")
	written := map[string]int{}
	probe.mu.Lock()
	for _, attempt := range probe.attempts {
		written[attempt.write.key]++
	}
	probe.mu.Unlock()
	floorReads := 0
	for _, sessionID := range owing {
		floorReads += requests[causeInfoSubject(fixedConsumerName(t, sessionID))]
		reads := requests["leader read "+testnats.KVSubject(bus.KnownSessionBucket, sessionID)]
		if reads != 2 || written[sessionID] != 2 {
			t.Errorf("four cycles over two messages owed to %s read its record %d times and wrote it %d times, want each once for each message", sessionID, reads, written[sessionID])
		}
	}
	if again := floorReads - len(owing); again != 7 && again != 8 {
		t.Errorf("the cycles that recorded two, two and one of the five recipients read their floors %d times, and the next message once more each, want 7 or 8: each cycle reads four floors at once, one of them the reader's in the first or the second", again)
	}
	if floors := requests[causeInfoSubject(fixedConsumerName(t, reader))]; floors != 2 {
		t.Errorf("four cycles read the floor of %s %d times, want once for the message it had read, whichever cycle met it, and once for the next", reader, floors)
	}
}

func TestAMessageWithManyFollowersIsRecordedForMoreOfThemEachCycle(t *testing.T) {
	t.Parallel()
	const topic, followers = "notifications.team.expiry-popular", 3 * expiryPositionReadsAtOnce
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	var mu sync.Mutex
	read := map[string]bool{}
	url := expiryURL(t)
	floors := testnats.StartPublishRewriteRelayOn(t, url, storedReads, func(request []byte) ([]byte, error) {
		var asked struct {
			Last string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(request, &asked); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(asked.Last, bus.SessionResumeSubjectPrefix) && !read[asked.Last] {
			read[asked.Last] = true
			fake.Advance((expiryWalkTime/2 + time.Second) / expiryPositionReadsAtOnce)
		}
		return request, nil
	})
	relay := newRelayRigUnownedOn(t, relayRigClient(t, floors.URL(), bus.WithKeepInterval(backgroundReadsHeld)), url, relayPauseFirst, relayPauseMax)
	relay.relays.clock = fake
	rig := expiryRigOn(t, relay)
	name := func(i int) string { return fmt.Sprintf("ses_expiry_follower_%03d", i) }
	var stopped storedRecords
	for i := range followers {
		stopped.follows(name(i), []string{topic}, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), stopped)
	message := rig.store(t, topic)
	start := time.Now().Add(walkedAge)
	recorded := 0
	for cycle := 1; recorded < followers; cycle++ {
		clear(read)
		if err := rig.walkAt(ctx, start.Add(time.Duration(cycle)*presenceInterval)); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		before := recorded
		recorded = 0
		for i := range followers {
			if record, held := rig.deps.known.Get(name(i)); held && record.Expiry.Owes(session.ExpiryKey{StreamID: rig.streamID(t), Sequence: message}) {
				recorded++
			}
		}
		if place := rig.readPlace(t).Through; recorded < min(before+expiryPositionReadsAtOnce, followers) || (place >= message) != (recorded == followers) {
			t.Fatalf("cycle %d recorded the message at %d for %d of its %d followers, after %d in the cycle before, and stands at %d; want at least the %d whose floors it reads at once, and the place past the message once it is recorded for all",
				cycle, message, recorded, followers, before, place, expiryPositionReadsAtOnce)
		}
	}
}

func TestASettledMessageLeavesTheNextOfItsSetOwed(t *testing.T) {
	t.Parallel()
	t.Run("settled while the walk passes the next one", func(t *testing.T) {
		t.Parallel()
		probe := &bucketWriteProbe{}
		rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
		rig.join(t, expirySession)
		settled := session.ExpiryKey{StreamID: rig.streamID(t), Sequence: rig.store(t, rig.inbox())}
		rig.pass(t, walkedAge)
		lost := rig.store(t, rig.inbox())
		var reached atomic.Bool
		probe.set(func() {
			probe.beforeSend = func(_, key string) error {
				if isWalkPlace(key) && reached.CompareAndSwap(false, true) {
					return callbackStep(t, func(t testing.TB) { rig.writeAnswer(t, settled) })
				}
				return nil
			}
		})
		rig.pass(t, walkedAge)
		if !reached.Load() {
			t.Fatal("UNKNOWN: the walk saved no place past the second message")
		}
		rig.ageOut(t, lost)
		rig.leave(t)
		rig.requireLoss(t, "after the second message is lost", expiryReturn{resume: &rig.resume}, lost)
	})
	t.Run("settled only by the position saved at a stop", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name      string
			settle    bool
			firstLost bool
			stop      func(*testing.T, *expiryStopCase)
		}{
			{"the relay ends before capture", true, false, func(t *testing.T, stop *expiryStopCase) {
				stop.begin(t)
				stop.endRelay(t)
				stop.requirePosition(t)
				stop.before.release()
				stop.finish(t)
			}},
			{"the relay ends after capture before evidence", true, false, func(t *testing.T, stop *expiryStopCase) {
				stop.begin(t)
				position := stop.asking(t)
				stop.endRelay(t)
				stop.requirePosition(t)
				position.release()
				stop.finish(t)
			}},
			{"the relay lives through the read", true, false, func(t *testing.T, stop *expiryStopCase) {
				stop.begin(t)
				stop.before.release()
				stop.finish(t)
				stop.endRelay(t)
			}},
			{"unread mail stays owed when the relay ends after capture", false, true, func(t *testing.T, stop *expiryStopCase) {
				stop.begin(t)
				position := stop.asking(t)
				stop.endRelay(t)
				stop.requirePosition(t)
				position.release()
				stop.finish(t)
			}},
			{"a replacement consumer settles no earlier unread mail", false, true, func(t *testing.T, stop *expiryStopCase) {
				stop.begin(t)
				position := stop.asking(t)
				stop.endRelay(t)
				stop.replaceConsumer(t)
				stop.requirePosition(t)
				position.release()
				stop.finish(t)
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				probe := &bucketWriteProbe{}
				rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
				rig.join(t, expirySession)
				first, lost := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				stop := newExpiryStopCase(t, rig)
				standIn := rig.attach(t, answerReceived)
				frames := standIn.receive(t, 2)
				rig.awaitStartJudged(t)
				var refused atomic.Bool
				if row.settle {
					probe.set(func() {
						probe.beforeSend = func(_, key string) error {
							if key == rig.sessionID && refused.CompareAndSwap(false, true) {
								return errWalkEnded
							}
							return nil
						}
					})
					for _, frame := range frames {
						if frame.seq == first {
							standIn.reply(frame, bus.RelayReplyDone)
						}
					}
					awaitAckState(t, rig.consumers, rig.sessionID, 1, first)
					if !refused.Load() {
						t.Fatal("UNKNOWN: the first message was acknowledged without refusing its settlement write")
					}
				} else {
					awaitAckState(t, rig.consumers, rig.sessionID, 2, 0)
				}
				if owed := expirySequences(rig.readExpiry(t, rig.sessionID).Owed); !slices.Equal(owed, []uint64{first}) {
					t.Fatalf("UNKNOWN: before the stop the record owes %v, want only the first message at %d", owed, first)
				}
				for _, frame := range frames {
					if frame.seq == lost {
						stop.run = rig.runOf(t, frame)
					}
				}
				if stop.run == nil {
					t.Fatal("UNKNOWN: the relay sent no frame of the second message")
				}
				var err error
				stop.position, err = rig.consumers.Position(testwait.Context(t), rig.streamID(t), rig.sessionID)
				if err != nil {
					t.Fatalf("read the position before stopping: %v", err)
				}
				row.stop(t, stop)
				rig.ageOut(t, lost)
				if row.firstLost {
					lost = first
				}
				rig.requireLoss(t, "after the unread message is lost", expiryReturn{}, lost)
			})
		}
	})
	t.Run("settled on a record that still names it owed", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		settled := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.leave(t)
		position := session.ExpirySettled{StreamID: rig.streamID(t), FirstSequence: settled, Sequence: settled}
		if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
			record.Expiry.KeepSettled(position)
			return nil
		}); err != nil {
			t.Fatalf("save the position of %s: %v", rig.sessionID, err)
		}
		lost := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		rig.requireGaps(t, "after the second message is lost", expiryReturn{}, true, false)
	})
}

type expiryStopCase struct {
	rig              *expiryRig
	run              *relayRun
	before, handover *causePause
	position         bus.SessionPosition
}

func newExpiryStopCase(t *testing.T, rig *expiryRig) *expiryStopCase {
	t.Helper()
	stop := &expiryStopCase{rig: rig, before: newCausePause(t, rig.sessionID), handover: newCausePause(t, rig.sessionID)}
	rig.deps.consumers.beforeConsumerDelete = stop.before.hold
	rig.relays.handOverBegins = func(sessionID string, reason relayCancelReason) {
		if reason == relayCancelSessionGone {
			stop.handover.hold(sessionID)
		}
	}
	return stop
}

func (s *expiryStopCase) begin(t *testing.T) {
	t.Helper()
	awaitSessionConsumerStored(t, testnats.Connect(t, s.rig.url), s.rig.sessionID)
	s.rig.deregisterWithoutWaiting(t, s.rig.sessionID, "")
	testwait.Receive(t, "the stop before its expiry observation", s.before.reached)
	testwait.Receive(t, "the cancelled relay before it releases its frames", s.handover.reached)
}

func (s *expiryStopCase) asking(t *testing.T) *causePause {
	t.Helper()
	position := newCausePause(t, fixedConsumerName(t, s.rig.sessionID))
	s.rig.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
		position.hold(consumer)
		return nil
	})
	t.Cleanup(func() { s.rig.deps.consumers.consumers.SetInfoFault(nil) })
	s.before.release()
	testwait.Receive(t, "the stop's position read after capturing the live relay", position.reached)
	return position
}

func (s *expiryStopCase) endRelay(t *testing.T) {
	t.Helper()
	s.rig.relays.framesMu.Lock()
	relay := s.run.relay
	s.rig.relays.framesMu.Unlock()
	s.handover.release()
	awaitEnded(t, s.run)
	s.rig.relays.framesMu.Lock()
	_, retained := s.rig.relays.records[relay]
	ended, done := relay.ended, len(relay.done)
	s.rig.relays.framesMu.Unlock()
	if !ended || retained || done != 0 {
		t.Fatalf("the returned relay is ended %t, retained %t, with %d answered streams, want its record and answers removed", ended, retained, done)
	}
}

func (s *expiryStopCase) requirePosition(t *testing.T) {
	t.Helper()
	position, err := s.rig.consumers.Position(testwait.Context(t), s.position.StreamID, s.rig.sessionID)
	if err != nil || !position.Created.Equal(s.position.Created) || position.Start != s.position.Start ||
		position.Floor != s.position.Floor || position.Consumer != s.position.Consumer || position.Stream != s.position.Stream {
		t.Fatalf("the position before the stop's real request is %+v (%v), want the same consumer and bounds as %+v", position, err, s.position)
	}
}

func (s *expiryStopCase) replaceConsumer(t *testing.T) {
	t.Helper()
	js := s.rig.harness.client.JS()
	name := fixedConsumerName(t, s.rig.sessionID)
	info, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer to replace: %v", err)
	}
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the old consumer: %v", err)
	}
	replacement, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: name, DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: s.position.Stream + 1,
		AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: info.Config.FilterSubject, FilterSubjects: info.Config.FilterSubjects,
	})
	if err != nil {
		t.Fatalf("make the consumer again: %v", err)
	}
	position, err := s.rig.consumers.Position(testwait.Context(t), s.position.StreamID, s.rig.sessionID)
	if err != nil || replacement.Created.Equal(s.position.Created) || position.Start != s.position.Stream+1 ||
		position.Floor != s.position.Stream {
		t.Fatalf("the replacement position is %+v (%v), want a new consumer beginning after %d", position, err, s.position.Stream)
	}
	s.position = position
}

func (s *expiryStopCase) finish(t *testing.T) {
	t.Helper()
	awaitConsumerDeletes(t, s.rig.deps.consumers, "the stop's expiry observation to finish")
	s.rig.awaitNoConsumer(t, s.rig.sessionID)
	if expiry := s.rig.readExpiry(t, s.rig.sessionID); !expiry.Stopped {
		t.Fatal("UNKNOWN: the stop saved no expiry judgement from an answered position request")
	}
}

func TestOneListenerWalksUntilItsPlaceStopsMoving(t *testing.T) {
	t.Parallel()
	const other = "ses_expiry_other"
	ctx := testwait.Context(t)
	probe := &bucketWriteProbe{}
	owner := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	owner.join(t, other)
	owner.join(t, expirySession)
	follower := expiryRigOn(t, expiryRelay(t))
	began := time.Now()
	// The lease is judged by the server's time, which goes on while a walk asks for it.
	const margin = 10 * time.Second
	taken := expiryWalkLease + margin
	storeAt := func(after time.Duration, subject string) uint64 {
		t.Helper()
		owner.setClock(began.Add(after))
		return owner.store(t, subject)
	}
	first := storeAt(0, owner.inbox())
	second := storeAt(time.Second, owner.inbox())
	third := storeAt(taken+5*time.Second, owner.inbox())
	stuck := storeAt(taken+20*time.Second, contracts.LegacyAgentSubject(other))
	fourth := storeAt(4*taken, owner.inbox())
	fifth := storeAt(24*time.Hour+expiryWalkLease/2, owner.inbox())
	// The walk passes a message at 48 hours: at start the first one, and each later one between two of the walks below.
	start := owner.storedAt(t, first).Add(48 * time.Hour)
	walk := func(rig *expiryRig, after time.Duration) error { return rig.walkAt(ctx, start.Add(after)) }
	requireWalk := func(when string, rig *expiryRig, after time.Duration) {
		t.Helper()
		if err := walk(rig, after); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
	}
	requirePlace := func(when string, through uint64, saved time.Duration) {
		t.Helper()
		if place := owner.readPlace(t); place.Through != through || time.UnixMilli(place.StoredAt).Sub(start.Add(saved)).Abs() >= margin {
			t.Fatalf("%s: the place is %+v, want it through %d and saved %s after the first walk", when, place, through, saved)
		}
	}

	requireWalk("the owner's walk", owner, 0)
	requirePlace("after the owner's walk", first, 0)
	follower.runSessions(t, expirySession, other)[0].receive(t, 1)
	follower.awaitStartsJudged(t, 2)

	requireWalk("the follower's walk under the owner's lease", follower, expiryWalkLease-margin)
	requirePlace("under the owner's lease", first, 0)
	requireWalk("the follower's walk after the lease's end", follower, taken)
	requirePlace("after the lease's end", second, taken)

	requireWalk("the first owner's walk under the new lease", owner, taken+margin)
	requirePlace("under the new lease", second, taken)

	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == other {
				return errWalkEnded
			}
			return nil
		}
	})
	for cycle := range 2 {
		if walk(owner, 2*taken+time.Duration(cycle)*presenceInterval) == nil {
			t.Fatalf("UNKNOWN: walk %d of the owner that cannot write a record met no refusal", cycle+1)
		}
		requirePlace("behind a record its owner cannot write", third, 2*taken)
	}
	requireWalk("the follower's walk past the stuck owner", follower, 3*taken)
	requirePlace("past the stuck owner", stuck, 3*taken)
	if owed := expirySequences(owner.readExpiry(t, other).Owed); !slices.Equal(owed, []uint64{stuck}) {
		t.Fatalf("the follower passed the message at %d with %v owed to its recipient, want that message", stuck, owed)
	}

	owner.ageOut(t, first)
	testwait.Eventually(t, "the follower's copies to hold the running session and what it is owed", func() bool {
		_, state := follower.relays.sessions.Lookup(expirySession)
		return state == session.Live && slices.Contains(follower.deps.known.UnsettledSessions(), expirySession)
	})
	if _, err := owner.movePlace(ctx, owner.now()); err != nil {
		t.Fatalf("the owner's walk once the first message has expired: %v", err)
	}
	requirePlace("once the first message has expired", fourth, 24*time.Hour)
	saved := owner.readPlace(t).StoredAt
	if err := follower.walkAt(ctx, time.UnixMilli(saved).Add(expiryWalkLease-margin)); err != nil {
		t.Fatalf("the follower's walk under the owner's last lease: %v", err)
	}
	if place := owner.readPlace(t); place.Through != fourth || place.StoredAt != saved {
		t.Fatalf("under the owner's last lease the follower saved the place %+v", place)
	}
	if lost := expirySequences(owner.readExpiry(t, expirySession).Lost); !slices.Equal(lost, []uint64{first}) {
		t.Fatalf("a listener that left the walk to another recorded the losses %v of a session it runs, want %d", lost, first)
	}
	requireWalk("the follower's walk after the owner's last lease", follower, 24*time.Hour+taken)
	requirePlace("after the owner's last lease", fifth, 24*time.Hour+taken)
}

func TestAListenerThatLosesItsClaimFollowsTheWinner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		noPlace bool
	}{{"a place whose lease ended", false}, {"no place yet", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			winner := expiryRigOn(t, expiryRelay(t))
			winner.join(t, expirySession)
			probe := &bucketWriteProbe{}
			loser := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			if row.noPlace {
				if err := openKnownBucket(t, winner.url).Delete(session.ExpiryWalkKey); err != nil {
					t.Fatalf("remove the walk's place: %v", err)
				}
			}
			owed, now := winner.store(t, winner.inbox()), time.Now().Add(walkedAge)
			var raced atomic.Bool
			probe.set(func() {
				probe.beforeSend = func(_, key string) error {
					if isWalkPlace(key) && raced.CompareAndSwap(false, true) {
						if err := winner.walkAt(ctx, now); err != nil {
							t.Errorf("the walk of the listener that claims first: %v", err)
						}
					}
					return nil
				}
			})
			if err := loser.walkAt(ctx, now); err != nil {
				t.Fatalf("the walk of the listener that claims second: %v", err)
			}
			if writes, conflicts := probe.writes.Load(), probe.conflicts.Load(); writes != 1 || conflicts != 1 {
				t.Fatalf("the listener that claims second made %d writes, %d of them refused, want its refused claim alone", writes, conflicts)
			}
			if place := winner.readPlace(t); place.Through != owed {
				t.Fatalf("the place is %d, want %d, where the first claim's walk left it", place.Through, owed)
			}
		})
	}
}

func TestAWalkThatStopsEarlyStillReconcilesTheSessionsItRuns(t *testing.T) {
	t.Parallel()
	const other = "ses_expiry_other"
	for _, row := range []struct {
		name    string
		refuses func(key string) bool
	}{
		{"at a record it cannot write", func(key string) bool { return key == other }},
		{"at a place it cannot save", isWalkPlace},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, other)
			rig.join(t, expirySession)
			lost := rig.store(t, rig.inbox())
			rig.runSessions(t, expirySession, other)[0].receive(t, 1)
			rig.awaitStartsJudged(t, 2)
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			rig.store(t, contracts.LegacyAgentSubject(other))
			probe.set(func() {
				probe.beforeSend = func(_, key string) error {
					if row.refuses(key) {
						return errWalkEnded
					}
					return nil
				}
			})
			if rig.walkAt(testwait.Context(t), rig.aged(t, walkedAge)) == nil {
				t.Fatal("UNKNOWN: the walk met no refused write")
			}
			if recorded := expirySequences(rig.readExpiry(t, expirySession).Lost); !slices.Equal(recorded, []uint64{lost}) {
				t.Fatalf("a walk that stopped %s recorded the losses %v of a session its listener runs, want %d", row.name, recorded, lost)
			}
		})
	}
}

func TestASessionThatCannotBeReconciledHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	sessions := []string{"ses_expiry_reconciled_one", "ses_expiry_reconciled_two", "ses_expiry_reconciled_three"}
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	lost := map[string]uint64{}
	for _, sessionID := range sessions {
		rig.join(t, sessionID)
		lost[sessionID] = rig.store(t, rig.inbox())
	}
	for _, standIn := range rig.runSessions(t, sessions...) {
		standIn.receive(t, 1)
	}
	rig.awaitStartsJudged(t, len(sessions))
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost[sessions[2]])
	refused := ""
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if _, owed := lost[key]; owed && (refused == "" || refused == key) {
				refused = key
				return errWalkEnded
			}
			return nil
		}
	})
	if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge+time.Minute)); !errors.Is(err, errWalkEnded) {
		t.Fatalf("the cycle whose first session could not be written ended %v, want that refusal named", err)
	}
	probe.set(func() { probe.beforeSend = nil })
	for _, sessionID := range sessions {
		recorded := expirySequences(rig.readExpiry(t, sessionID).Lost)
		if want := []uint64{lost[sessionID]}; sessionID != refused && !slices.Equal(recorded, want) {
			t.Errorf("after %s could not be written, the same cycle recorded the losses %v of %s, want %v", refused, recorded, sessionID, want)
		}
		rig.sessionID = sessionID
		rig.requireLoss(t, "at the registration after the cycle", expiryReturn{}, lost[sessionID])
	}
}

func TestTheWalksAgeIsThatOfTheOldestMessageItHasNotPassed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	probe := &bucketWriteProbe{}
	relay := expiryRelay(t)
	relay.relays.clock = fake
	met := countOutcomes(relay)
	rig := expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	storeAt := func() time.Time {
		t.Helper()
		stored, err := rig.harness.client.NextStoredMessage(ctx, rig.inbox(), rig.store(t, rig.inbox()))
		if err != nil {
			t.Fatalf("read the stored message's time: %v", err)
		}
		return stored.Time
	}
	stored := storeAt()
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				return errWalkEnded
			}
			return nil
		}
	})
	for _, row := range []struct {
		age    time.Duration
		warned int
	}{{49 * time.Hour, 0}, {60*time.Hour - time.Second, 0}, {60 * time.Hour, 1}, {61 * time.Hour, 1}} {
		fake.Set(stored.Add(row.age))
		if rig.walkAt(ctx, fake.Now()) == nil {
			t.Fatalf("UNKNOWN: the walk at %s passed a message whose record it cannot write", row.age)
		}
		requireCounts(t, met, outcomeCounts{expiryPlaceAgeMetric: row.age.Seconds()})
		if lines := linesIn(rig.harness.logs.String(), expiryWalkBehindLine, nil); len(lines) != row.warned {
			t.Fatalf("with the message %s old the walk has logged %d lines that it is behind, want %d", row.age, len(lines), row.warned)
		}
	}
	fake.Advance(time.Hour)
	requireCounts(t, met, outcomeCounts{expiryPlaceAgeMetric: (62 * time.Hour).Seconds()})

	probe.set(func() { probe.beforeSend = nil })
	if err := rig.walkAt(ctx, fake.Now()); err != nil {
		t.Fatalf("the walk once the record can be written: %v", err)
	}
	requireCounts(t, met, outcomeCounts{expiryPlaceAgeMetric: 0})
	fake.Set(storeAt().Add(time.Hour))
	if err := rig.walkAt(ctx, fake.Now()); err != nil {
		t.Fatalf("the walk with a message too young to pass: %v", err)
	}
	requireCounts(t, met, outcomeCounts{expiryPlaceAgeMetric: time.Hour.Seconds()})
}

func TestALossIsToldWhereTheSessionsRecordIsStoredInChunks(t *testing.T) {
	t.Parallel()
	_, url := recordSizeBus(t, 0)
	rig := expiryRigOn(t, expiryRelayOn(t, timedURL(t, url)))
	wide := wideTopics(recordTestTopicCount, recordTestLongToken, "legion-controller")
	wide = wide[:len(wide)-1]
	rig.join(t, expirySession, wide...)
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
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

type unreadChunksKey struct{}

type unreadChunksKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
}

func (kv unreadChunksKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if ctx.Value(unreadChunksKey{}) != nil && kvchunk.IsChunkKey(key) {
		return nil, &natsgo.APIError{Code: 500, ErrorCode: 10051, Description: "the message block does not open"}
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func TestTheWalkGoesPastASessionWhoseStoredChunkTheServerCannotRead(t *testing.T) {
	t.Parallel()
	const other = "ses_expiry_other"
	_, url := recordSizeBus(t, 0)
	rig := expiryRigOn(t, expiryRelayOn(t, timedURL(t, url)),
		session.WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(unreadChunksKV{KeyValue: kv.Legacy(), leader: kv}, kv.WatchHandle(), kv.Streams())
		}))
	rig.join(t, other)
	wide := wideTopics(recordTestTopicCount, recordTestLongToken, "legion-controller")
	rig.join(t, expirySession, wide[:len(wide)-1]...)
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if head, err := kv.Get(expirySession); err != nil || !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("UNKNOWN: the session's record is not stored in chunks (%v)", err)
	}
	skipped := rig.store(t, rig.inbox())
	owed := rig.store(t, contracts.LegacyAgentSubject(other))
	if err := rig.walkAt(context.WithValue(testwait.Context(t), unreadChunksKey{}, true), time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("the walk ended at the message at %d, whose session has a chunk that the server cannot read: %v", skipped, err)
	}
	if place := rig.readPlace(t); place.Through != owed {
		t.Fatalf("the walk stands at %+v, want it through the other session's message at %d", place, owed)
	}
	if recorded := expirySequences(rig.readExpiry(t, other).Owed); !slices.Equal(recorded, []uint64{owed}) {
		t.Fatalf("the walk recorded that the other session is owed %v, want %d", recorded, owed)
	}
	where := map[string]any{"level": "WARN", "session_id": expirySession}
	if lines := linesIn(rig.harness.logs.String(), "the expiry walk skipped a known-session record it cannot read", where); len(lines) != 1 {
		t.Fatalf("the walk logged %d lines for the session that it skipped, want 1: %v", len(lines), lines)
	}
}

func TestALostCIMessageIsToldOnlyToASessionItWasFor(t *testing.T) {
	t.Parallel()
	const repository, ci = "notifications.github.acme.widgets.>", "notifications.github.acme.widgets.ci.>"
	reference, receipt := expiryCIMail(t)
	formerCopy, formerInput := ciDeliveryOf(t, "d1", strings.Replace(ciCopyBody, "acme/widgets", "acme/old-widgets", 1))
	former := ciReference(t, formerCopy, ciReceipt(t, formerInput, 1, 1), 0)
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name  string
		topic string
		item  contracts.Envelope
		told  bool
	}{
		{"a full CI message and a repository's wildcard", repository, receipt, false},
		{"a CI copy's reference and a repository's wildcard", repository, reference, false},
		{"a CI copy's reference and the repository's CI topic", ci, reference, false},
		{"a CI copy's reference from before the repository got its present name", ciFormerLane, former, false},
		{"a full CI message and the repository's CI topic", ci, receipt, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, row.topic)
			rig.relays.cfg.repositoryRenames = renames
			rig.storeBeside(t)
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

func TestAnExpiredCIDeliveryIsToldOnceToEachKindOfFollow(t *testing.T) {
	t.Parallel()
	reference, receipt := expiryCIMail(t)
	for _, follow := range ciFollows[:3] {
		t.Run(follow.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, follow.topics...)
			lost := rig.storeRaw(t, receipt.Topic, marshalListenerEnvelope(t, receipt))
			last := rig.storeRaw(t, reference.Topic, marshalListenerEnvelope(t, reference))
			if !follow.receipt {
				lost = last
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, last)
			back := expiryReturn{topics: follow.topics, resume: &rig.resume}
			told := rig.requireLoss(t, "after the loss", back, lost)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		})
	}
}

func TestARelayThatCannotReadACICopyIsOwedWhatTheWalkWouldOwe(t *testing.T) {
	t.Parallel()
	reference, receipt := expiryCIMail(t)
	for _, follow := range ciFollows[:3] {
		t.Run(follow.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, follow.topics...)
			before := rig.storeRaw(t, receipt.Topic, marshalListenerEnvelope(t, receipt))
			held := rig.storeRaw(t, reference.Topic, marshalListenerEnvelope(t, reference))
			last := rig.store(t, rig.inbox())
			sent, owed := []uint64{last}, []uint64{held}
			if follow.receipt {
				sent, owed = []uint64{before, last}, nil
			}
			standIn := rig.attach(t, answerDone)
			for _, want := range sent {
				if frame := standIn.receive(t, 1)[0]; frame.seq != want {
					t.Fatalf("with no stream of copies the session was sent the message at %d, want %d, since a copy that cannot be read can still be there", frame.seq, want)
				}
			}
			testwait.Eventually(t, "the consumer to wait for the reference alone", func() bool {
				info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
				return err == nil && info.NumAckPending == 1
			})
			rig.pass(t, walkedAge)
			if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
				t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
			}
			rig.requireOwed(t, "with the reference given back", owed...)
		})
	}
}

func TestAFollowOfTheReceiptStandsForACICopyOnlyFromItsPlace(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("the reference expired: %t", expired), func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, ciCopyTopic)
			js := rig.harness.client.JS()
			addCICopies(t, js, 12*time.Hour)
			copied, reference, _ := storeCIDelivery(t, js, "d1")
			dropCICopies(t, js)
			back := expiryReturn{topics: []string{ciCopyTopic, ciLaneTopic}}
			rig.comeBack(t, back)
			if !expired {
				// The consumer began before both, so it sends the older receipt too.
				requireCICopyWithoutBody(t, rig.sessionID, rig.attach(t, answerDone).receive(t, 2)[1].item, copied)
				return
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, reference)
			rig.requireLoss(t, "after the loss", back, reference)
		})
	}
}

// A session whose follows of both begin once the receipt is stored is never sent that receipt. The webhook can store the
// reference later than the receipt, in a second try, when GitHub sends a delivery again whose reference was refused.
func TestAFollowThatBeginsBetweenAReceiptAndItsReferenceIsOwedTheReference(t *testing.T) {
	t.Parallel()
	both := []string{ciCopyTopic, ciReceiptTopic}
	for _, row := range []struct {
		name            string
		closed, expired bool
	}{
		{name: "the body is gone"},
		{name: "the body is gone and the records are not open", closed: true},
		{name: "the reference expired", expired: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := expiryRigOn(t, expiryRelay(t))
			js := rig.harness.client.JS()
			addCICopies(t, js, 12*time.Hour)
			copied, input := ciDelivery(t, "d1")
			item := ciReceipt(t, input, storeCIBody(t, js, copied), testCopyEpoch(t, js))
			place := storeCIEnvelope(t, js, item)
			rig.join(t, expirySession, both...)
			rig.storeBeside(t)
			reference := storeCIEnvelope(t, js, ciReference(t, copied, item, place))
			dropCICopies(t, js)
			if row.closed {
				closeRecords(t, rig.deps.known)
			}
			if !row.expired {
				rig.store(t, rig.inbox())
				frames := rig.attach(t, answerDone).receive(t, 1)
				requireSequences(t, frames, reference)
				requireCICopyWithoutBody(t, rig.sessionID, frames[0].item, copied)
				return
			}
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", reference)
			rig.ageOut(t, reference)
			rig.requireLoss(t, "after the reference left the stream", expiryReturn{topics: both}, reference)
		})
	}
}

func TestAReceiptStandsForACICopyWhereTheConsumerSendsIt(t *testing.T) {
	t.Parallel()
	both := []string{ciCopyTopic, ciReceiptTopic}
	for _, row := range []struct {
		name   string
		began  []string
		takes  []string
		forget func(t *testing.T, rig *expiryRig)
		sent   bool
	}{
		{"the receipt's follow was there when the relay's run began", both, both, nil, false},
		{"the receipt's follow came after the relay's run began", []string{ciCopyTopic}, both, nil, false},
		{"only the session's record has the receipt's follow", []string{ciCopyTopic}, []string{ciCopyTopic}, nil, true},
		{"the session has no record", both, both, func(t *testing.T, rig *expiryRig) {
			t.Helper()
			if err := openKnownBucket(t, rig.url).Delete(rig.sessionID); err != nil {
				t.Fatalf("delete the record of %s: %v", rig.sessionID, err)
			}
			testwait.Eventually(t, "the listener to hold no record of the session", func() bool {
				_, held := rig.deps.known.Get(rig.sessionID)
				return !held
			})
		}, true},
		{"the records are not open", both, both, func(t *testing.T, rig *expiryRig) {
			t.Helper()
			closeRecords(t, rig.deps.known)
		}, true},
		{"the listener has no store of records", both, both, func(_ *testing.T, rig *expiryRig) { rig.serve(nil) }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, both...)
			js := rig.harness.client.JS()
			addCICopies(t, js, 12*time.Hour)
			copied, reference, _ := storeCIDelivery(t, js, "d1")
			dropCICopies(t, js)
			held, err := js.GetMsg(bus.Stream, reference)
			if err != nil {
				t.Fatalf("read the copy's reference: %v", err)
			}
			info, err := js.ConsumerInfo(bus.Stream, fixedConsumerName(t, rig.sessionID))
			if err != nil {
				t.Fatalf("read the session's consumer: %v", err)
			}
			info.Config.FilterSubject, info.Config.FilterSubjects = "", append(bus.SessionOwnSubjects(rig.sessionID), row.takes...)
			if _, err := js.UpdateConsumer(bus.Stream, &info.Config); err != nil {
				t.Fatalf("set what the session's consumer takes: %v", err)
			}
			if row.forget != nil {
				row.forget(t, rig)
			}
			run := &relayRun{sessionID: rig.sessionID, filter: row.began}
			msg, verdict, err := rig.relays.resolveCICopy(testwait.Context(t), run, rig.streamID(t),
				bus.SessionMessage{Subject: held.Subject, Data: held.Data, StreamSeq: held.Sequence, StoredAt: held.Time})
			sent := verdict.action == framePass
			if err != nil || sent != row.sent {
				t.Fatalf("the relay sends the copy without its body: %t (%v), want %t", sent, err, row.sent)
			}
			if sent {
				var got contracts.Envelope
				if err := json.Unmarshal(msg.Data, &got); err != nil {
					t.Fatal(err)
				}
				requireCICopyWithoutBody(t, rig.sessionID, got, copied)
			}
		})
	}
}

// publishRenamedCIDelivery publishes the receipt and the reference of the copy at place as the listener does for a
// repository with a former name. It answers the copy and its reference under that name, and the receipt.
func publishRenamedCIDelivery(t *testing.T, client *bus.Client, renames ghrename.Renames, place uint64, epoch int64) (copied contracts.Envelope, reference, receipt uint64) {
	t.Helper()
	copied, input := ciDelivery(t, "d1")
	item := ciReceipt(t, input, place, epoch)
	publisher := ghrename.Publishing(client, renames, logging.New("test"))
	publish := func(stored contracts.Envelope) uint64 {
		t.Helper()
		sequence, err := publisher.PublishStoredEachWithin(testwait.Context(t), stored, bus.Stream, stored.EventID, nil)
		if err != nil {
			t.Fatalf("publish a message on %s: %v", stored.Topic, err)
		}
		return sequence
	}
	receipt = publish(item)
	publish(ciReference(t, copied, item, receipt))
	held, err := client.JS().GetLastMsg(bus.Stream, ciFormerCopy)
	if err != nil {
		t.Fatalf("read the reference under the repository's former name: %v", err)
	}
	copied.Topic = ciFormerCopy
	return copied, held.Sequence, receipt
}

func TestACICopyUnderAFormerNameReachesEachKindOfFollowOnce(t *testing.T) {
	t.Parallel()
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, follow := range []struct {
		name    string
		topics  []string
		receipt bool
	}{
		{"the whole lane under the former name", []string{ciFormerLane}, false},
		{"the copy's subject under the former name and the receipt's", []string{ciFormerCopy, ciReceiptTopic}, true},
	} {
		renamed := func(t *testing.T) *expiryRig {
			t.Helper()
			rig := newExpiryRig(t, follow.topics...)
			rig.relays.cfg.repositoryRenames = renames
			return rig
		}
		t.Run(follow.name+", once the body is gone", func(t *testing.T) {
			t.Parallel()
			rig := renamed(t)
			js := rig.harness.client.JS()
			addCICopies(t, js, 12*time.Hour)
			body, _ := ciDelivery(t, "d1")
			copied, want, receipt := publishRenamedCIDelivery(t, rig.harness.client, renames, storeCIBody(t, js, body), testCopyEpoch(t, js))
			dropCICopies(t, js)
			if follow.receipt {
				want = receipt
			}
			last := rig.store(t, rig.inbox())
			standIn := rig.attach(t, answerDone)
			frame := standIn.receive(t, 1)[0]
			if frame.seq != want {
				t.Fatalf("the session was sent the message at %d on %s first, want the one at %d", frame.seq, frame.item.Topic, want)
			}
			if !follow.receipt {
				requireCICopyWithoutBody(t, rig.sessionID, frame.item, copied)
			}
			if next := standIn.receive(t, 1)[0]; next.seq != last {
				t.Fatalf("the session was sent the message at %d on %s as well, want only the one at %d", next.seq, next.item.Topic, want)
			}
		})
		t.Run(follow.name+", while the copies cannot be read", func(t *testing.T) {
			t.Parallel()
			rig := renamed(t)
			_, reference, receipt := publishRenamedCIDelivery(t, rig.harness.client, renames, 1, 1)
			last := rig.store(t, rig.inbox())
			sent, owed := []uint64{last}, []uint64{reference}
			if follow.receipt {
				sent, owed = []uint64{receipt, last}, nil
			}
			standIn := rig.attach(t, answerDone)
			for _, want := range sent {
				if frame := standIn.receive(t, 1)[0]; frame.seq != want {
					t.Fatalf("the session was sent the message at %d on %s, want the one at %d", frame.seq, frame.item.Topic, want)
				}
			}
			testwait.Eventually(t, "the consumer to wait for the reference alone", func() bool {
				info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
				return err == nil && info.NumAckPending == 1
			})
			rig.pass(t, walkedAge)
			if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
				t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
			}
			rig.requireOwed(t, "with the reference given back", owed...)
		})
		t.Run(follow.name+", once it expired", func(t *testing.T) {
			t.Parallel()
			rig := renamed(t)
			_, lost, receipt := publishRenamedCIDelivery(t, rig.harness.client, renames, 1, 1)
			if follow.receipt {
				lost = receipt
			}
			last := rig.storeBeside(t)
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", lost)
			rig.ageOut(t, last)
			back := expiryReturn{topics: follow.topics, resume: &rig.resume}
			told := rig.requireLoss(t, "after the loss", back, lost)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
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
		resumes   bool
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
		{name: "interest retention without that durable", interest: true, resumes: true, want: []bool{true, false},
			lose: func(t *testing.T, rig *expiryRig) {
				deleteRetentionDurable(t, rig.harness.client.JS())
				rig.leave(t)
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
			}},
		{name: "a limit that keeps one message of each subject", resumes: true, want: []bool{true, false},
			configure: func(config *natsgo.StreamConfig) { config.MaxMsgsPerSubject = 1 },
			lose: func(t *testing.T, rig *expiryRig) {
				beside := rig.storeBeside(t)
				rig.store(t, rig.inbox())
				rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.ageOut(t, beside)
			}},
		{name: "an outage longer than the age limit", resumes: true, want: []bool{true, false},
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
			back := expiryReturn{}
			if row.resumes {
				back.resume = &rig.resume
			}
			rig.requireGaps(t, "after "+row.name, back, row.want...)
			rig.pass(t, 74*time.Hour)
			rig.requireGaps(t, "after the next pass", back, false)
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
			rig.takes(t)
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
			rig.requireNoLoss(t, "after the third loss, before the session takes a message", back)
			rig.takes(t)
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
			rig.requireNoLoss(t, "at the confirmation of the other message", back.confirming(told))
			rig.takes(t)
			told = rig.requireLoss(t, "once the session has taken a message", back, first)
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
			access := newPrivateRigWith(t, privateRigOptions{now: clock.now, url: expiryURL(t), clock: newAheadClock()})
			access.relays.clearOwned(nil)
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
			url := expiryURL(t)
			relay := newRelayRigUnownedOn(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax)
			edge := newEdgeRigServingOn(t, edgeTestProjects(t), relay, func(relays *sessionRelays) { relays.clock = newAheadClock() })
			edge.relays.clearOwned(nil)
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

func TestAStopKeepsUnreadMailAcrossConsumerReplacement(t *testing.T) {
	t.Parallel()
	for _, timing := range []string{"same_consumer_control", "consumer_replaced_before_the_deletes_read", "consumer_replaced_before_first_answer"} {
		t.Run(timing, func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			first, last := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			var placeRefused atomic.Bool
			probe.set(func() {
				probe.beforeSend = func(_, key string) error {
					if isWalkPlace(key) {
						placeRefused.Store(true)
						return errWalkEnded
					}
					return nil
				}
			})
			rig.pass(t, walkedAge)
			probe.set(func() { probe.beforeSend = nil })
			cached, cachedPlaced := rig.deps.known.CachedExpiryWalk()
			if !placeRefused.Load() || rig.readPlace(t).Through != 0 || !cachedPlaced || cached.Through != 0 {
				t.Fatalf("fixture cursor after refused place write: stored %d, cached %+v placed %t; want both zero", rig.readPlace(t).Through, cached, cachedPlaced)
			}
			stop := newExpiryStopCase(t, rig)
			standIn := rig.attach(t, answerReceived)
			frames := standIn.receive(t, 2)
			rig.awaitStartJudged(t)
			for _, frame := range frames {
				if frame.seq == last {
					stop.run = rig.runOf(t, frame)
				}
			}
			if stop.run == nil {
				t.Fatal("fixture saw no live relay for the second unread message")
			}
			awaitAckState(t, rig.consumers, rig.sessionID, 2, 0)
			ctx := testwait.Context(t)
			var err error
			stop.position, err = rig.consumers.Position(ctx, rig.streamID(t), rig.sessionID)
			if err != nil || stop.position.Floor != 0 {
				t.Fatalf("original unread consumer: %+v, %v", stop.position, err)
			}
			if owed := expirySequences(rig.readExpiry(t, rig.sessionID).Owed); !slices.Equal(owed, []uint64{first}) {
				t.Fatalf("fixture owes %v, want unread representative %d", owed, first)
			}
			stop.begin(t)
			consumerName := fixedConsumerName(t, rig.sessionID)
			positionRead, deleteRead := newCausePause(t, consumerName), newCausePause(t, consumerName)
			var calls atomic.Int32
			rig.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
				if consumer != consumerName {
					return nil
				}
				switch calls.Add(1) {
				case 1:
					positionRead.hold(consumer)
				case 2:
					deleteRead.hold(consumer)
				}
				return nil
			})
			t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
			stop.before.release()
			testwait.Receive(t, "the stop's position read after original relay capture", positionRead.reached)
			stop.endRelay(t)
			js := rig.harness.client.JS()
			original, err := js.ConsumerInfo(bus.Stream, consumerName)
			if err != nil || !original.Created.Equal(stop.position.Created) || original.AckFloor.Stream != 0 {
				t.Fatalf("first position did not belong to original unread consumer: %+v, %v", original, err)
			}
			replace := func() {
				if err := js.DeleteConsumer(bus.Stream, consumerName); err != nil {
					t.Fatal(err)
				}
				replacement, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
					Durable: consumerName, DeliverPolicy: natsgo.DeliverByStartSequencePolicy,
					OptStartSeq: last + 1, AckPolicy: natsgo.AckExplicitPolicy,
					FilterSubject: original.Config.FilterSubject, FilterSubjects: original.Config.FilterSubjects,
				})
				if err != nil || replacement.Created.Equal(original.Created) {
					t.Fatalf("replacement does not have a distinct incarnation: %+v, %v", replacement, err)
				}
				position, err := rig.consumers.Position(ctx, stop.position.StreamID, rig.sessionID)
				if err != nil || !position.Created.Equal(replacement.Created) || position.Start != last+1 || position.Floor != last {
					t.Fatalf("replacement position is %+v, %v; want Created %s, start %d and floor %d", position, err, replacement.Created, last+1, last)
				}
				t.Logf("original Created=%s floor=0; replacement Created=%s start=%d floor=%d; walk Through=%d owed=%v", original.Created, position.Created, position.Start, position.Floor, rig.readPlace(t).Through, expirySequences(rig.readExpiry(t, rig.sessionID).Owed))
			}
			if timing == "consumer_replaced_before_first_answer" {
				replace()
			}
			positionRead.release()
			testwait.Receive(t, "the delete's own INFO after the stop's position read", deleteRead.reached)
			if timing == "consumer_replaced_before_the_deletes_read" {
				replace()
			}
			deleteRead.release()
			stop.finish(t)
			rig.deps.consumers.consumers.SetInfoFault(nil)
			after := rig.readExpiry(t, rig.sessionID)
			if !slices.Contains(expirySequences(after.Owed), first) {
				t.Errorf("a stop over an unread consumer lost its original owed message %d with %s: Owed=%v Settled=%+v Open=%+v", first, timing, expirySequences(after.Owed), after.Settled, after.Open)
			}
			rig.ageOut(t, last)
			rig.requireLoss(t, "after original unread mail leaves following the stop observations", expiryReturn{}, first)
		})
	}
}
