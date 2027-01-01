//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func expiryReadAheadRig(t *testing.T, options ...session.KnownSessionsOption) (*expiryRig, *testnats.Proxy) {
	t.Helper()
	url := expiryURL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	relay := newRelayRigUnownedOn(t, client, before(t, url, proxy.URL()), relayPauseFirst, relayPauseMax)
	return expiryRigOn(t, relay, options...), proxy
}

// countedReads stands in for the server at the listener's reads of the stream. It passes each one on, those by number
// after roundTrip, and counts how many of these are open.
type countedReads struct {
	roundTrip time.Duration
	pass      func(request []byte) ([]byte, error)

	mu       sync.Mutex
	open     int
	most     int
	sent     int
	answers  int
	held     []*natsgo.Msg
	searches []string
	places   int
	noPlaces bool
}

func countedReadsRig(t *testing.T, roundTrip time.Duration, options ...bus.ConnectOption) (*expiryRig, *countedReads) {
	t.Helper()
	const standIn = "test.expiry.counted-reads"
	ctx, url := testwait.Context(t), expiryURL(t)
	conn := testnats.Connect(t, testnats.URL(t)) // the relay before the server moves the times of what this one passes on
	reads := &countedReads{roundTrip: roundTrip, answers: -1, pass: func(request []byte) ([]byte, error) {
		reply, err := conn.RequestWithContext(ctx, storedReads, request)
		if err != nil {
			return nil, err
		}
		return reply.Data, nil
	}}
	if _, err := conn.Subscribe(standIn, func(msg *natsgo.Msg) { go reads.serve(msg) }); err != nil {
		t.Fatalf("stand in for the server's reads: %v", err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, storedReads)
	relay.Misdirect(0, math.MaxInt, standIn)
	client := relayRigClient(t, relay.URL(), append([]bus.ConnectOption{bus.WithKeepInterval(backgroundReadsHeld)}, options...)...)
	return expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)), reads
}

func (r *countedReads) serve(msg *natsgo.Msg) {
	byNumber := !bytes.Contains(msg.Data, []byte("_by_subj"))
	if r.begin(msg, byNumber) {
		r.answer(msg, byNumber)
	}
}

func (r *countedReads) begin(msg *natsgo.Msg, byNumber bool) (answers bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !byNumber {
		if bytes.Contains(msg.Data, []byte("next_by_subj")) {
			r.searches = append(r.searches, string(msg.Data))
		}
		if !bytes.Contains(msg.Data, []byte(bus.SessionResumeSubjectPrefix)) {
			return true
		}
		r.places++
		return !r.noPlaces
	}
	r.sent++
	r.open++
	r.most = max(r.most, r.open)
	if r.answers == 0 {
		r.held = append(r.held, msg)
		return false
	}
	if r.answers > 0 {
		r.answers--
	}
	return true
}

func (r *countedReads) answer(msg *natsgo.Msg, byNumber bool) {
	if byNumber {
		testwait.Pause(r.roundTrip)
	}
	answer, err := r.pass(msg.Data)
	if byNumber {
		r.mu.Lock()
		r.open--
		r.mu.Unlock()
	}
	if err == nil {
		_ = msg.Respond(answer)
	}
}

func (r *countedReads) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent, r.most, r.places, r.searches = 0, 0, 0, nil
}

// silenceAfter lets the server answer as many more reads by number, and every one where answers is below 0.
func (r *countedReads) silenceAfter(answers int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = answers
}

// silencePlaces keeps the server from answering for a stopped session's resume record.
func (r *countedReads) silencePlaces(silent bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noPlaces = silent
}

// answerHeld ends the silence and answers what the server left without an answer.
func (r *countedReads) answerHeld() {
	r.mu.Lock()
	held := r.held
	r.held, r.answers = nil, -1
	r.mu.Unlock()
	for _, msg := range held {
		go r.answer(msg, true)
	}
}

func (r *countedReads) counted() (sent, most int, searches []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent, r.most, slices.Clone(r.searches)
}

func (r *countedReads) placeReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.places
}

// loseMailOf lets one message of each of count sessions expire unread. It returns the registration of each.
func (r *expiryRig) loseMailOf(t *testing.T, count int) []string {
	t.Helper()
	registrations := make([]string, count)
	var lost uint64
	for i := range registrations {
		r.join(t, fmt.Sprintf("ses_expiry_lost_mail_%02d", i))
		lost = r.store(t, r.inbox())
		registrations[i] = r.registration(t, expiryReturn{confirms: true})
	}
	r.pass(t, walkedAge)
	r.ageOut(t, lost)
	return registrations
}

func storeExpiryReadAheadMail(t *testing.T, rig *expiryRig, subjects []string) []uint64 {
	t.Helper()
	js := rig.harness.client.JS()
	futures := make([]natsgo.PubAckFuture, len(subjects))
	for i, subject := range subjects {
		body := marshalListenerEnvelope(t, listenerTestEnvelope(subject, fmt.Sprintf("expiry-read-ahead-%d", i)))
		future, err := js.PublishAsync(subject, body, natsgo.StallWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("store message %d on %s: %v", i, subject, err)
		}
		futures[i] = future
	}
	acks := burstAcks(t, js, "the read-ahead fixture's stored messages", futures)
	sequences := make([]uint64, len(acks))
	for i, ack := range acks {
		sequences[i] = ack.Sequence
	}
	return sequences
}

// busyMinute is what production stores in a minute of its busiest hour, rounded down.
const (
	busyMinute    = 4_000
	readRoundTrip = 5 * time.Millisecond
	readsAtOnce   = 4
)

type roundTripClock struct {
	*clocktest.Fake
	started *atomic.Uint64

	mu   sync.Mutex
	seen uint64
	open []time.Time
	most int
	last time.Time
}

func (c *roundTripClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, started := c.Fake.Now(), c.started.Load()
	if started == c.seen {
		return now
	}
	c.last = now.Add(readRoundTrip)
	for ; c.seen < started; c.seen++ {
		c.open = append(c.open, c.last)
	}
	c.most = max(c.most, len(c.open))
	if oldest := c.open[0]; oldest.After(now) {
		c.Set(oldest)
	}
	c.open = c.open[1:]
	return c.Fake.Now()
}

type pacedWalk struct {
	reads, most, others int
	took                time.Duration
	err                 error
}

func (r *expiryRig) walkAtReadRoundTrips(t *testing.T, proxy *testnats.Proxy, now time.Time) pacedWalk {
	t.Helper()
	r.setClock(now)
	leader := r.leader()
	defer r.led(leader)
	began, started, sent := r.reached(now), &leader.expiry.order, len(proxy.Traffic().APIRequests)
	before := started.Load()
	paced := &roundTripClock{Fake: clocktest.New(began), started: started, seen: before, last: began}
	leader.clock = paced
	err := leader.walkExpiry(testwait.Context(t), began)
	reads := int(started.Load() - before)
	return pacedWalk{reads: reads, most: paced.most, others: len(proxy.Traffic().APIRequests) - sent - reads, took: paced.last.Sub(began), err: err}
}

func (w pacedWalk) open() float64 {
	return float64(w.reads) * float64(readRoundTrip) / float64(w.took)
}

func (w pacedWalk) requireReadsOpen(t *testing.T) {
	t.Helper()
	if w.most > bus.StoredReadsAtOnce {
		t.Fatalf("UNKNOWN: the walk had begun up to %d reads when it looked at its clock, more than the %d that the client sends at once, so its clock does not tell how many were open", w.most, bus.StoredReadsAtOnce)
	}
	if math.Round(w.open()) < readsAtOnce {
		t.Fatalf("the walk kept %.2f reads open at once and took %s for %d reads with %s round trips, want %d open at once", w.open(), w.took, w.reads, readRoundTrip, readsAtOnce)
	}
	if w.others >= busyMinute {
		t.Fatalf("the walk's listener sent %d requests beside the walk's %d reads, want fewer than one for each of the %d messages", w.others, w.reads, busyMinute)
	}
}

func TestTheExpiryWalkPassesABusyMinuteEachCycle(t *testing.T) {
	t.Parallel()
	const (
		coveredTopic   = "notifications.team.expiry-read-ahead-covered"
		unmatchedTopic = "notifications.team.expiry-read-ahead-unmatched"
		stoppedSession = "ses_expiry_read_ahead_stopped"
	)
	ctx := testwait.Context(t)
	rig, proxy := expiryReadAheadRig(t)
	var records storedRecords
	records.follows(stoppedSession, []string{coveredTopic}, time.Now())
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session copy did not catch up: %+v, %v", observed, err)
	}
	oldest := rig.store(t, coveredTopic)
	if err := rig.walkAt(ctx, rig.aged(t, walkedAge)); err != nil {
		t.Fatalf("record the stopped session's oldest owed message: %v", err)
	}
	if owed := expirySequences(rig.readExpiry(t, stoppedSession).Owed); !slices.Equal(owed, []uint64{oldest}) {
		t.Fatalf("the stopped session is owed %v, want its oldest message %d", owed, oldest)
	}
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session copy did not receive the oldest owed message: %+v, %v", observed, err)
	}
	subjects := make([]string, busyMinute)
	for i := range subjects {
		subjects[i] = coveredTopic
		if i%2 != 0 {
			subjects[i] = unmatchedTopic
		}
	}
	for cycle := 1; cycle <= 2; cycle++ {
		messages := storeExpiryReadAheadMail(t, rig, subjects)
		before, old := rig.readPlace(t).Through, rig.aged(t, walkedAge)
		walk := rig.walkAtReadRoundTrips(t, proxy, old)
		place := rig.readPlace(t).Through
		passed := 0
		for _, sequence := range messages {
			if sequence <= place {
				passed++
			}
		}
		t.Logf("cycle %d with %s read round trips took %s of the walk's time with %.2f reads open at once, passed %d stored messages and moved from %d to %d: %v", cycle, readRoundTrip, walk.took, walk.open(), passed, before, place, walk.err)
		if passed < busyMinute {
			t.Fatalf("cycle %d passed %d stored messages with %s read round trips, want at least %d; checkpoint %d, last message %d, walk error %v", cycle, passed, readRoundTrip, busyMinute, place, messages[len(messages)-1], walk.err)
		}
		if walk.err != nil {
			t.Fatalf("cycle %d: %v", cycle, walk.err)
		}
		walk.requireReadsOpen(t)
		if owed := expirySequences(rig.readExpiry(t, stoppedSession).Owed); !slices.Equal(owed, []uint64{oldest}) {
			t.Fatalf("cycle %d replaced the stopped session's oldest owed message %d with %v", cycle, oldest, owed)
		}
	}
}

func TestTheExpiryWalkPassesABusyMinuteOfMailItsSessionsHaveRead(t *testing.T) {
	t.Parallel()
	const (
		readers = 3 * expiryPositionReadsAtOnce
		topic   = "notifications.team.expiry-read-ahead-read"
	)
	ctx := testwait.Context(t)
	rig, proxy := expiryReadAheadRig(t)
	reader := func(i int) string { return fmt.Sprintf("ses_expiry_read_ahead_reader_%03d", i) }
	var records storedRecords
	for i := range readers {
		records.follows(reader(i), []string{topic}, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	messages := storeExpiryReadAheadMail(t, rig, slices.Repeat([]string{topic}, busyMinute))
	last := messages[len(messages)-1]
	resume := mustJSON(t, bus.SessionResumeRecord{Floor: last, StreamID: rig.streamID(t)})
	for i := range readers {
		rig.storeRaw(t, bus.SessionResumeSubject(reader(i)), resume)
	}
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session copy did not catch up: %+v, %v", observed, err)
	}
	walk := rig.walkAtReadRoundTrips(t, proxy, time.Now().Add(walkedAge))
	place := rig.readPlace(t).Through
	t.Logf("with %s round trips and %d sessions that had read each message, one cycle took %s of the walk's time with %.2f reads open at once and stood at %d of %d: %v", readRoundTrip, readers, walk.took, walk.open(), place, last, walk.err)
	if walk.err != nil || place < last {
		t.Fatalf("one cycle stood at %d (%v), want it past the last of the %d messages at %d", place, walk.err, busyMinute, last)
	}
	walk.requireReadsOpen(t)
	for i := range readers {
		if record, held := rig.deps.known.Get(reader(i)); !held || record.Expiry != nil {
			t.Fatalf("the walk recorded %+v for %s, which had read every message", record.Expiry, reader(i))
		}
	}
}

func TestTheExpiryWalkPassesStoredMessagesBeyondDeletedSequences(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0)
	const deleted = "notifications.team.expiry-read-ahead-deleted"
	sessions := []string{"ses_expiry_before_hole", "ses_expiry_inside_hole", "ses_expiry_after_hole"}
	var records storedRecords
	for _, sessionID := range sessions {
		records.follows(sessionID, nil, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	subjects := make([]string, 134)
	for i := range subjects {
		subjects[i] = deleted
	}
	for i, position := range []int{0, 2, 132} {
		subjects[position] = contracts.LegacyAgentSubject(sessions[i])
	}
	messages := storeExpiryReadAheadMail(t, rig, subjects)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: deleted}); err != nil {
		t.Fatalf("delete the messages inside and beyond one read-ahead window: %v", err)
	}
	reads.reset()
	if err := rig.walkAt(ctx, time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("walk across the deleted sequences: %v", err)
	}
	if sent, _, searches := reads.counted(); sent < len(messages) || len(searches) != 0 {
		t.Errorf("the walk over %d numbers sent %d reads by number and the searches %v, want a read of each number and no search", len(messages), sent, searches)
	}
	if place := rig.readPlace(t); place.Through != messages[133] || place.KnownFrom != 1 {
		t.Fatalf("the walk stands at %+v, want it past the deleted sequence %d, the stream's last, with nothing left unseen", place, messages[133])
	}
	for i, position := range []int{0, 2, 132} {
		if owed := expirySequences(rig.readExpiry(t, sessions[i]).Owed); !slices.Equal(owed, []uint64{messages[position]}) {
			t.Errorf("the walk passed the message at %d with %v owed to %s", messages[position], owed, sessions[i])
		}
	}
}

func TestTheWalksPlaceMovesEachCycleWhereDeletedNumbersOutlastTheBudget(t *testing.T) {
	t.Parallel()
	const (
		deleted = "notifications.team.expiry-slow-deleted"
		count   = 900
		perRead = 150 * time.Millisecond
		cycles  = 3
	)
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0)
	fake := clocktest.New(time.Now())
	rig.relays.clock = fake
	first := rig.store(t, "notifications.team.expiry-slow-kept")
	if err := rig.walkAt(ctx, time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("walk past the stream's first message: %v", err)
	}
	place := rig.readPlace(t).Through
	if place != first {
		t.Fatalf("UNKNOWN: the walk stands at %d, want it at the stream's first message %d", place, first)
	}
	messages := storeExpiryReadAheadMail(t, rig, slices.Repeat([]string{deleted}, count))
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: deleted, Keep: 1}); err != nil {
		t.Fatalf("delete the messages before the last one: %v", err)
	}
	pass := reads.pass
	reads.pass = func(request []byte) ([]byte, error) {
		if bytes.Contains(request, []byte(`"seq":`)) {
			fake.Advance(perRead)
		}
		return pass(request)
	}
	for cycle := 1; cycle <= cycles; cycle++ {
		reads.reset()
		walkErr := rig.walkAt(ctx, time.Now().Add(walkedAge+time.Duration(cycle)*presenceInterval))
		next := rig.readPlace(t).Through
		sent, _, _ := reads.counted()
		t.Logf("cycle %d sent %d reads by number and moved the walk's place from %d to %d (%v)", cycle, sent, place, next, walkErr)
		if next <= place {
			t.Fatalf("cycle %d sent %d reads of deleted numbers and left the walk's place at %d, want it moved over the numbers that are proved gone (the walk's answer: %v)", cycle, sent, place, walkErr)
		}
		if next >= messages[count-1] {
			t.Fatalf("UNKNOWN: cycle %d walked the whole run, so its time cut nothing short", cycle)
		}
		place = next
	}
}

func TestTheWalkAndRegistrationsShareOneLimitOfReadsByNumber(t *testing.T) {
	t.Parallel()
	const (
		registrations = 20
		deleted       = "notifications.team.expiry-shared-limit-deleted"
		stored        = "notifications.team.expiry-shared-limit-stored"
	)
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 20*time.Millisecond)
	bodies := rig.loseMailOf(t, registrations)
	messages := storeExpiryReadAheadMail(t, rig, slices.Concat(
		slices.Repeat([]string{stored}, 50), slices.Repeat([]string{deleted}, 200), slices.Repeat([]string{stored}, 50)))
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: deleted}); err != nil {
		t.Fatalf("delete the messages between the stored ones: %v", err)
	}
	old := rig.aged(t, walkedAge)
	reads.reset()
	var beside sync.WaitGroup
	answers := make([]*httptest.ResponseRecorder, registrations)
	for i, body := range bodies {
		beside.Go(func() { answers[i] = rig.send(t, body) })
	}
	if err := rig.walkAt(ctx, old); err != nil {
		t.Fatalf("the walk beside the registrations: %v", err)
	}
	beside.Wait()
	if place := rig.readPlace(t).Through; place != messages[len(messages)-1] {
		t.Fatalf("the walk stands at %d, want it through the last message at %d", place, messages[len(messages)-1])
	}
	for i, answer := range answers {
		if !expiryAnswerOf(t, answer).gap {
			t.Errorf("registration %d, whose session lost its message, tells no gap: %s", i, answer.Body)
		}
	}
	sent, most, _ := reads.counted()
	t.Logf("%d reads by number, at most %d at once", sent, most)
	if most > bus.StoredReadsAtOnce {
		t.Errorf("%d reads by number were open on the server at once, want at most %d", most, bus.StoredReadsAtOnce)
	}
	if sent < len(messages) || most < bus.StoredReadsAtOnce {
		t.Fatalf("UNKNOWN: %d reads by number, at most %d at once, do not fill the limit", sent, most)
	}
}

func TestASilentServerHoldsFourRequestsOfTheWalkAndNoneOfARegistration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0)
	rig.deps.clock, rig.deps.consumers.clock = rig.ahead, rig.ahead
	bodies := rig.loseMailOf(t, 2*bus.StoredReadsAtOnce)
	messages := storeExpiryReadAheadMail(t, rig, slices.Repeat([]string{"notifications.team.expiry-silent-server"}, 2*bus.StoredReadsAtOnce))
	const answered = 1
	reads.reset()
	reads.silenceAfter(answered)
	for i, body := range bodies {
		if answer := expiryAnswerOf(t, rig.send(t, body)); !answer.gap {
			t.Errorf("registration %d, whose session lost its message, tells no gap: %s", i, answer.raw)
		}
	}
	if sent, _, _ := reads.counted(); sent != 0 {
		t.Errorf("the registrations sent %d reads by number, want none", sent)
	}
	ended, old := make(chan error, 1), rig.aged(t, walkedAge)
	go func() { ended <- rig.walkAt(ctx, old) }()
	testwait.Eventually(t, "the walk to fill the limit of reads by number", func() bool {
		sent, _, _ := reads.counted()
		return sent >= answered+bus.StoredReadsAtOnce
	})
	testwait.Span(t, 5*time.Second,
		"the server stays silent, and no state says that no further request will follow; a read that is sent again after a second, and after two more, falls into the span twice")
	if sent, _, _ := reads.counted(); sent != answered+bus.StoredReadsAtOnce {
		t.Errorf("a server that was silent for 5 s after %d answer got %d requests of the walk, want %d more", answered, sent, bus.StoredReadsAtOnce)
	}
	reads.answerHeld()
	if err := testwait.Receive(t, "the walk to end once the server answers", ended); err != nil {
		t.Errorf("the walk over a server that was silent for 5 s: %v", err)
	}
	if place, last := rig.readPlace(t).Through, messages[len(messages)-1]; place != last {
		t.Errorf("the walk stands at %d, want it through %d", place, last)
	}
}

func TestAWalkWithoutAnAnswerReadsNoMoreUntilItsNextCycle(t *testing.T) {
	t.Parallel()
	const answered = 5
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0, bus.WithRequestWait(time.Second))
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	var last uint64
	for range 20 {
		last = rig.storeBeside(t)
	}
	reads.reset()
	reads.silenceAfter(answered)
	now := rig.aged(t, walkedAge)
	if err := rig.walkAt(ctx, now.Add(presenceInterval)); !errors.Is(err, bus.ErrStoredReadUnanswered) {
		t.Fatalf("the walk whose reads get no answer: %v, want %v", err, bus.ErrStoredReadUnanswered)
	}
	requireStatus(t, rig.send(t, rig.registration(t, expiryReturn{confirms: true})), http.StatusOK, "a registration while the reads by number are held")
	if sent, _, _ := reads.counted(); sent > answered+bus.StoredReadsAtOnce {
		t.Fatalf("%d reads by number reached a server that had stopped after %d answers, want at most %d more", sent, answered, bus.StoredReadsAtOnce)
	}
	if place := rig.readPlace(t).Through; place >= last {
		t.Fatalf("the walk passed %d with no answer for it", place)
	}
	reads.silenceAfter(-1)
	if err := rig.walkAt(ctx, now.Add(2*presenceInterval)); err != nil {
		t.Fatalf("the next cycle, once the server answers: %v", err)
	}
	if place := rig.readPlace(t).Through; place != last {
		t.Fatalf("the next cycle left the walk at %d, want it through %d", place, last)
	}
	rig.requireLoss(t, "once the server answers", expiryReturn{}, lost)
}

func TestAPositionThatGetsNoAnswerDoesNotCountAsNothingRead(t *testing.T) {
	t.Parallel()
	const stopped = "ses_expiry_stopped_reader"
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0, bus.WithRequestWait(time.Second))
	var records storedRecords
	records.follows(stopped, nil, time.Now())
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	read := rig.store(t, contracts.LegacyAgentSubject(stopped))
	rig.storeRaw(t, bus.SessionResumeSubject(stopped), mustJSON(t, bus.SessionResumeRecord{Floor: read, StreamID: rig.streamID(t)}))
	now := time.Now().Add(walkedAge)
	rig.setClock(now)
	reads.silencePlaces(true)
	if err := rig.walkAt(ctx, now.Add(presenceInterval)); !errors.Is(err, bus.ErrStoredReadUnanswered) {
		t.Fatalf("the walk whose read of a stopped session's position gets no answer: %v, want %v", err, bus.ErrStoredReadUnanswered)
	}
	if place := rig.readPlace(t).Through; place >= read {
		t.Fatalf("the walk passed the message at %d with no position of its one recipient", read)
	}
	reads.silencePlaces(false)
	if err := rig.walkAt(ctx, now.Add(2*presenceInterval)); err != nil {
		t.Fatalf("the next cycle, once the server answers: %v", err)
	}
	if place := rig.readPlace(t).Through; place < read {
		t.Fatalf("the next cycle left the walk at %d, want it past the message at %d", place, read)
	}
	record, found, err := rig.deps.known.Read(ctx, stopped)
	if err != nil || !found {
		t.Fatalf("read the record of %s: found %t, %v", stopped, found, err)
	}
	if record.Expiry != nil && len(record.Expiry.Owed) > 0 {
		t.Errorf("%s is owed %v after a cycle that could not read its position, and it had read the message at %d", stopped, expirySequences(record.Expiry.Owed), read)
	}
}

func TestARefusedReadOfAPositionLeavesTheWalkToAnotherListener(t *testing.T) {
	t.Parallel()
	const stopped = "ses_expiry_stopped_reader"
	ctx := testwait.Context(t)
	seed, public := testnats.User(t)
	url := testnats.StartNkeyDenied(t, public, "$JS.API.CONSUMER.INFO."+bus.Stream+".>")
	rig := expiryRigOn(t, expiryRelayOn(t, timedURL(t, url)))
	var records storedRecords
	records.follows(stopped, nil, time.Now())
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	read := rig.store(t, contracts.LegacyAgentSubject(stopped))
	rig.storeRaw(t, bus.SessionResumeSubject(stopped), mustJSON(t, bus.SessionResumeRecord{Floor: read, StreamID: rig.streamID(t)}))

	denied := bus.WithEnvironment(testnats.SeedOnly(seed))
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, rig.url, bus.WithKeepInterval(backgroundReadsHeld), denied), rig.url, rig.url, nil, []bus.ConnectOption{denied})
	refused := unwalkedExpiryRigOn(t, relayRigOver(t, consumers, rig.url, relayPauseFirst, relayPauseMax, nil))
	now := time.Now().Add(walkedAge)
	err := refused.walkAt(ctx, now.Add(expiryWalkLease+presenceInterval))
	if !errors.Is(err, errExpiryPlaceRefused) || !strings.Contains(err.Error(), fmt.Sprintf(": 1 for the message at %d", read)) {
		t.Fatalf("the walk that may not read a session's position ends with %v, want %v for one session", err, errExpiryPlaceRefused)
	}
	requireUnowed := func(when string) {
		t.Helper()
		record, found, err := rig.deps.known.Read(ctx, stopped)
		if err != nil || !found {
			t.Fatalf("read the record of %s: found %t, %v", stopped, found, err)
		}
		if record.Expiry != nil && len(record.Expiry.Owed) > 0 {
			t.Fatalf("%s %s is owed %v, and it had read the message at %d", when, stopped, expirySequences(record.Expiry.Owed), read)
		}
	}
	requireUnowed("after the refused walk")
	place := rig.readPlace(t)
	if place.Through >= read {
		t.Fatalf("the refused walk passed the message at %d", read)
	}
	if err := refused.walkAt(ctx, now.Add(expiryWalkLease+2*presenceInterval)); !errors.Is(err, errExpiryPlaceRefused) {
		t.Fatalf("the next refused walk ends with %v, want %v", err, errExpiryPlaceRefused)
	}
	if again := rig.readPlace(t); again.StoredAt != place.StoredAt {
		t.Fatalf("the refused walk renewed its lease from %d to %d", place.StoredAt, again.StoredAt)
	}
	if err := rig.walkAt(ctx, now.Add(2*expiryWalkLease+3*presenceInterval)); err != nil {
		t.Fatalf("the walk of a listener with the right, once the lease has ended: %v", err)
	}
	if through := rig.readPlace(t).Through; through < read {
		t.Fatalf("the listener with the right left the walk at %d, want it past the message at %d", through, read)
	}
	requireUnowed("after the walk of the listener with the right")
}

func TestTheWalkReadsAStoppedSessionsPlaceOnce(t *testing.T) {
	t.Parallel()
	const sessions, messages, topic = 20, expiryWalkReadAhead + 6, "notifications.team.expiry-stopped-followers"
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0)
	stopped := func(i int) string { return fmt.Sprintf("ses_expiry_stopped_%02d", i) }
	var records storedRecords
	for i := range sessions {
		records.follows(stopped(i), []string{topic}, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	floor := rig.storeBeside(t)
	for i := range sessions {
		rig.storeRaw(t, bus.SessionResumeSubject(stopped(i)), mustJSON(t, bus.SessionResumeRecord{Floor: floor, StreamID: rig.streamID(t)}))
	}
	storeForAll := func(i int) uint64 {
		project := fmt.Sprintf("P%c%c", 'A'+i/26, 'A'+i%26)
		return rig.storeRaw(t, topic, dispatchComment(t, project, "a comment", topic, ""))
	}
	var last uint64
	for i := range messages {
		last = storeForAll(i)
	}
	reads.reset()
	start := time.Now().Add(walkedAge)
	rig.setClock(start)
	rig.relays.clock = clocktest.New(start) // the walk's time does not run out on a slow machine
	walk := func(cycle int) {
		t.Helper()
		if err := rig.walkAt(ctx, start.Add(time.Duration(cycle)*presenceInterval)); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		if place := rig.readPlace(t).Through; place < last {
			t.Fatalf("cycle %d left the walk at %d, want it past the message at %d", cycle, place, last)
		}
	}
	walk(0)
	last = storeForAll(messages)
	start = rig.aged(t, walkedAge)
	rig.setClock(start)
	walk(1)
	for i := range sessions {
		if owed := rig.readExpiry(t, stopped(i)).Owed; len(owed) != messages+1 {
			t.Fatalf("UNKNOWN: %s is owed %d messages of different access facts, want %d, so not each message asked for its place", stopped(i), len(owed), messages+1)
		}
	}
	if places := reads.placeReads(); places != sessions {
		t.Errorf("two cycles over %d messages that are each owed to the same %d stopped sessions read their places %d times, want %d", messages+1, sessions, places, sessions)
	}
}

func TestAStoppedSessionsPlaceIsReadAgainOnceItHasComeBack(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, reads := countedReadsRig(t, 0)
	rig.join(t, expirySession)
	rig.leave(t)
	first := rig.storeProjectMail(t, "INFRA")
	start := time.Now().Add(walkedAge)
	rig.setClock(start)
	walk := func(cycle int, owed uint64) {
		t.Helper()
		reads.reset()
		if err := rig.walkAt(ctx, start.Add(time.Duration(cycle)*presenceInterval)); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		if places := reads.placeReads(); places != 1 {
			t.Fatalf("cycle %d read the place of %s %d times, want once for each time that it stopped", cycle, rig.sessionID, places)
		}
		rig.requireOwed(t, fmt.Sprintf("after cycle %d", cycle), owed)
	}
	walk(0, first)
	rig.comeBack(t, expiryReturn{})
	standIn := rig.attach(t, answerDone)
	rig.finish(t, standIn)
	standIn.close()
	rig.leave(t)
	rig.relays.clearOwned(nil)
	next := rig.storeProjectMail(t, "LEGION")
	start = rig.aged(t, walkedAge)
	rig.setClock(start)
	walk(1, next)
}

func TestARegistrationBesideAWalkThatIsBehindIsAnsweredWithinItsBound(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	rig, reads := countedReadsRig(t, 80*time.Millisecond)
	rig.deps.clock, rig.deps.consumers.clock = rig.ahead, rig.ahead
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	storeExpiryReadAheadMail(t, rig, slices.Repeat([]string{"notifications.team.expiry-registration-beside"}, 1_000))
	body := rig.registration(t, expiryReturn{confirms: true})
	reads.reset()
	ended, old := make(chan error, 1), rig.aged(t, walkedAge)
	go func() { ended <- rig.walkAt(ctx, old) }()
	testwait.Eventually(t, "the walk to fill the limit of reads by number", func() bool {
		_, most, _ := reads.counted()
		return most >= bus.StoredReadsAtOnce
	})
	began := time.Now()
	answer := expiryAnswerOf(t, rig.send(t, body))
	took := time.Since(began)
	select {
	case err := <-ended:
		t.Fatalf("UNKNOWN: the walk ended before the registration beside it was answered: %v", err)
	default:
	}
	if !answer.gap || took >= knownRecordWriteBound() {
		t.Fatalf("beside a walk that is behind, the registration was answered in %s with %s, want its session's loss within %s", took, answer.raw, knownRecordWriteBound())
	}
	stop()
	testwait.Receive(t, "the walk to end", ended)
}

func TestTheExpiryWalkStopsBeforeAnUnansweredReadWhoseSuccessorAnswered(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, proxy := expiryReadAheadRig(t)
	fake := clocktest.New(time.Now())
	rig.relays.clock = fake
	sessions := []string{"ses_expiry_read_one", "ses_expiry_read_two", "ses_expiry_read_three"}
	var records storedRecords
	subjects := make([]string, len(sessions))
	for i, sessionID := range sessions {
		records.follows(sessionID, nil, time.Now())
		subjects[i] = contracts.LegacyAgentSubject(sessionID)
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	messages := storeExpiryReadAheadMail(t, rig, subjects)
	const get = "$JS.API.STREAM.MSG.GET." + bus.Stream
	held := proxy.Withhold(get, fmt.Sprintf(`{"seq":%d}`, messages[1]))
	t.Cleanup(held.Release)
	later := proxy.Withhold(get, fmt.Sprintf(`{"seq":%d}`, messages[2]))
	t.Cleanup(later.Release)
	wire := watchCauseWire(t, rig.url, get, "_INBOX.>")
	walkCtx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	now := time.Now().Add(walkedAge)
	rig.setClock(now)
	go func() { ended <- rig.walkAt(walkCtx, now) }()
	testwait.Receive(t, "the second stored-message request to be held", held.Held())
	if _, concurrent := testwait.Within(later.Held(), expiryWalkTime); !concurrent {
		t.Fatal("the second stored-message read is held and no third read began, want bounded read-ahead before the second answers")
	}
	later.Release()
	for {
		msg := testwait.Receive(t, "the third stored-message answer while the second request is still held", wire.messages)
		if msg.Subject == get {
			continue
		}
		var answer struct {
			Message struct {
				Sequence uint64 `json:"seq"`
				Subject  string `json:"subject"`
			} `json:"message"`
		}
		if json.Unmarshal(msg.Data, &answer) != nil || answer.Message.Sequence != messages[2] || answer.Message.Subject != subjects[2] {
			continue
		}
		break
	}
	fake.Advance(expiryWalkCalls)
	if err := testwait.Receive(t, "the walk to return at its stored-read deadline", ended); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held read answered %v, want context.DeadlineExceeded", err)
	}
	if place := rig.readPlace(t); place.Through != messages[0] {
		t.Fatalf("a later read answered before the failed read at %d, and the walk saved %d, want %d", messages[1], place.Through, messages[0])
	}
	if owed := expirySequences(rig.readExpiry(t, sessions[0]).Owed); !slices.Equal(owed, []uint64{messages[0]}) {
		t.Fatalf("before the failed read %s is owed %v, want %d", sessions[0], owed, messages[0])
	}
	for _, sessionID := range sessions[1:] {
		record, found, err := rig.deps.known.Read(ctx, sessionID)
		if err != nil || !found {
			t.Fatalf("read %s after the failed read: found %t, %v", sessionID, found, err)
		}
		if record.Expiry != nil && len(record.Expiry.Owed) != 0 {
			t.Errorf("the walk recorded %v for %s beyond the failed read", expirySequences(record.Expiry.Owed), sessionID)
		}
	}
	held.Release()
	if err := rig.walkAt(ctx, now.Add(presenceInterval)); err != nil {
		t.Fatalf("resume at the failed read: %v", err)
	}
	if place := rig.readPlace(t); place.Through != messages[2] {
		t.Fatalf("the next cycle saved %d, want the last stored message %d", place.Through, messages[2])
	}
	for i, sessionID := range sessions {
		if owed := expirySequences(rig.readExpiry(t, sessionID).Owed); !slices.Equal(owed, []uint64{messages[i]}) {
			t.Errorf("after the retry %s is owed %v, want %d", sessionID, owed, messages[i])
		}
	}
}

func expiryWideRig(t *testing.T) (*expiryRig, *testnats.Proxy) {
	t.Helper()
	url := expiryURL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax))
	rig.deps.clock, rig.relays.clock, rig.deps.consumers.clock = clock.Real(), clock.Real(), clock.Real()
	return rig, proxy
}

func expiryWideTopics(count int) []string {
	topics := make([]string, count)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.expiry-wide-%04d", i)
	}
	return topics
}

func (r *expiryRig) comeBackUntilItsConsumerIsMade(t *testing.T, back expiryReturn) expiryAnswer {
	t.Helper()
	body := r.registration(t, back)
	return testwait.Until(t, "a registration of "+r.sessionID+" to be answered with its consumer made", func() (expiryAnswer, bool) {
		recorder := r.send(t, body)
		if recorder.Code == http.StatusServiceUnavailable {
			return expiryAnswer{raw: recorder.Body.String()}, false
		}
		answer := expiryAnswerOf(t, recorder)
		if creating := r.deps.consumers.inFlight(r.sessionID); creating != nil {
			testwait.Receive(t, "the create of the consumer of "+r.sessionID+" to end", creating.done)
			return answer, false
		}
		return answer, r.deps.consumers.keptStart(r.sessionID).start == 0
	})
}

func (r *expiryRig) joinUntilItsConsumerIsMade(t *testing.T, sessionID string, topics ...string) {
	t.Helper()
	r.sessionID = sessionID
	answer := r.comeBackUntilItsConsumerIsMade(t, expiryReturn{topics: topics})
	if answer.start == 0 {
		t.Fatalf("the registration's answer names no consumer start: %s", answer.raw)
	}
	r.resume = answer.start - 1
}

func TestASessionWithManyTopicsHoldsTheWalkForNoOther(t *testing.T) {
	t.Parallel()
	const wide, other, otherTopic = "ses_expiry_wide", "ses_expiry_beside_wide", "notifications.team.expiry-beside-wide"
	for _, row := range []struct {
		topics    int
		roundTrip time.Duration
	}{{5, 10 * time.Millisecond}, {682, 10 * time.Millisecond}, {2015, 2 * time.Millisecond}} {
		t.Run(fmt.Sprintf("%d topics at %s", row.topics, row.roundTrip), func(t *testing.T) {
			ctx := testwait.Context(t)
			rig, proxy := expiryWideRig(t)
			rig.join(t, other, otherTopic)
			rig.leave(t)
			topics := expiryWideTopics(row.topics)
			rig.joinUntilItsConsumerIsMade(t, wide, topics...)
			first := rig.store(t, topics[0])
			if err := rig.walkAt(ctx, rig.aged(t, walkedAge)); err != nil {
				t.Fatalf("the walk past the first message: %v", err)
			}
			rig.requireOwed(t, "before it reads", first)
			rig.storeBeside(t)
			proxy.SetLatency(row.roundTrip)
			standIn := rig.attach(t, answerDone)
			rig.finish(t, standIn)
			standIn.close()
			rig.leave(t)
			proxy.SetLatency(0)
			next, lost := rig.store(t, topics[1]), rig.store(t, otherTopic)
			old := rig.aged(t, walkedAge)
			proxy.SetLatency(row.roundTrip)
			err := rig.walkAt(ctx, old)
			proxy.SetLatency(0)
			if place := rig.readPlace(t).Through; err != nil || place < lost {
				t.Fatalf("the cycle after a session with %d topics read its owed message and stopped stands at %d (%v), want it past the next message for that session at %d and the one for another session at %d",
					row.topics, place, err, next, lost)
			}
			rig.requireOwed(t, "after the cycle", next)
			rig.ageOut(t, lost)
			rig.sessionID = other
			rig.requireLoss(t, "at the other session's return, with no resume point", expiryReturn{topics: []string{otherTopic}}, lost)
		})
	}
}

func TestASessionWithManyTopicsIsToldOfItsLossOnceItsConsumerIsMade(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		topics    int
		roundTrip time.Duration
	}{{5, 10 * time.Millisecond}, {64, 10 * time.Millisecond}, {682, 2 * time.Millisecond}} {
		t.Run(fmt.Sprintf("%d topics at %s", row.topics, row.roundTrip), func(t *testing.T) {
			rig, proxy := expiryWideRig(t)
			topics := expiryWideTopics(row.topics)
			rig.joinUntilItsConsumerIsMade(t, "ses_expiry_wide", topics...)
			rig.leave(t)
			lost := rig.store(t, topics[0])
			if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
				t.Fatalf("the walk past the message: %v", err)
			}
			rig.ageOut(t, lost)
			rig.storeBeside(t)
			proxy.SetLatency(row.roundTrip)
			back := expiryReturn{topics: topics, resume: &rig.resume, confirms: true}
			rig.requireLossIn(t, "at the first answer with its consumer made", rig.comeBackUntilItsConsumerIsMade(t, back), lost)
			proxy.SetLatency(0)
		})
	}
}

func TestTheWriteOfARecordWaitsOneSecondForTheTimeOfTheNextMessage(t *testing.T) {
	t.Parallel()
	reads := testnats.StartUnansweredRelayOn(t, testnats.URL(t), storedReads)
	rig, fake := expiryRelayOn(t, reads.URL()), clocktest.New(time.Now())
	rig.relays.clock = fake
	ctx, streamID := testwait.Context(t), rig.streamID(t)
	next := rig.store(t, "notifications.team.expiry-next")
	if storedAt := rig.relays.expiryStoredFrom(ctx, streamID, next); storedAt == 0 {
		t.Fatalf("UNKNOWN: the server answers and the time of the message at %d is not known", next)
	}
	reads.Arm(math.MaxInt)
	before, ended := len(fake.Armed()), make(chan int64, 1)
	go func() { ended <- rig.relays.expiryStoredFrom(ctx, streamID, next) }()
	armed := fake.AwaitArmedWhere(t, "the read of the message's time to have its limit", func(armed []time.Time) bool { return len(armed) > before })
	if limit := fake.Now().Add(time.Second); !slices.ContainsFunc(armed, limit.Equal) {
		t.Fatalf("the read of the message's time may take until one of %v, want it to end at %v, a second after it began", armed, limit)
	}
	fake.Advance(time.Second)
	if storedAt := testwait.Receive(t, "the read of the message's time to end at its limit", ended); storedAt != 0 {
		t.Fatalf("the server answered nothing and the message at %d is stored at %d, want no time", next, storedAt)
	}
}
