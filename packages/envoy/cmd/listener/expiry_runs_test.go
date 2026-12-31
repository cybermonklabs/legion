//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runEdgePlaces = relayEdgeInFlight
	runPlaces     = bus.SessionConsumerMaxAckPending
	runPull       = time.Second
	runCycles     = 8
)

var errRunNotSaved = errors.New("the store did not take the write")

// runMail is a row of messages, all of them stored by at.
type runMail struct {
	first, last uint64
	at          time.Time
}

type runHold struct {
	once          sync.Once
	held, release chan struct{}
}

// runHost is a session's host. It says of each frame at once that it has it, and answers a message when the run says
// so. A message that it has answered it answers again.
type runHost struct {
	standIn *sessionStandIn
	mu      sync.Mutex
	frames  map[uint64]relayedFrame
	done    map[uint64]bool
	gone    uint64
	heard   []lossKey
	confirm *lossKey
}

type listenerRun struct {
	t       *testing.T
	url     string
	places  int
	leader  natsgo.JetStreamContext
	rig     *expiryRig
	host    *runHost
	starts  int
	stopped bool
	hold    atomic.Pointer[runHold]
	failing atomic.Bool
	failed  atomic.Int32
}

func newListenerRun(t *testing.T, places int) *listenerRun {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	r := &listenerRun{t: t, url: timedURL(t, cluster.URLs()[0]), places: places}
	r.listen()
	info := testnats.AwaitSettledStream(t, r.rig.harness.client.JS(), bus.Stream)
	if copies := testnats.Copies(info.Cluster); copies != 3 {
		t.Fatalf("UNKNOWN: %d servers hold a copy of the stream, want 3", copies)
	}
	r.leader = cluster.MemberJetStream(t, cluster.Member(info.Cluster.Leader))
	r.cycle()
	r.rig.joinAs(t, expirySession, expiryReturn{confirms: true})
	r.host = &runHost{frames: map[uint64]relayedFrame{}, done: map[uint64]bool{}}
	r.host.standIn = startSessionStandIn(t, r.url, expirySession, func(frame relayedFrame) []string {
		for _, word := range r.host.take(frame) {
			_ = frame.msg.Respond([]byte(word))
		}
		return nil
	})
	go func() {
		for {
			select {
			case <-r.host.standIn.frames:
			case <-t.Context().Done():
				return
			}
		}
	}()
	return r
}

func (r *listenerRun) listen() {
	r.t.Helper()
	client, err := bus.ConnectOwningStream([]string{r.url}, bus.WithReplicas(3), answeredRequests(r.t), bus.WithKeepInterval(backgroundReadsHeld))
	if err != nil {
		r.t.Fatalf("connect the listener: %v", err)
	}
	r.t.Cleanup(client.Close)
	consumers := newSessionConsumerRigWithConnections(r.t, client, r.url, r.url, nil, []bus.ConnectOption{bus.WithPullExpires(runPull)})
	consumers.deps.consumers.consumers.SetMaxAckPending(r.places)
	consumers.deps.consumers.consumers.SetBeforeNextPull(func(string) {
		if hold := r.hold.Load(); hold != nil {
			hold.once.Do(func() { close(hold.held) })
			<-hold.release
		}
	})
	probe := &bucketWriteProbe{beforeSend: func(_, key string) error {
		if key != expirySession || !r.failing.Load() {
			return nil
		}
		r.failed.Add(1)
		return errRunNotSaved
	}}
	r.rig = unwalkedExpiryRigOn(r.t, relayRigOver(r.t, consumers, r.url, relayPauseFirst, relayPauseMax, nil),
		session.WithKnownSessionReplicas(3), session.WithKnownSessionBucketWrap(probe.wrap))
	r.rig.sessionID = expirySession
	r.rig.relays.receiptWait = math.MaxInt64
	r.stopped = false
	r.t.Cleanup(r.releasePulls)
	rig := r.rig
	r.t.Cleanup(func() {
		if r.t.Failed() && r.host != nil && r.rig == rig {
			record, _ := rig.deps.known.Get(expirySession)
			r.t.Logf("the session heard %+v; its record is %s", r.host.notices(), mustJSON(r.t, record.Expiry))
		}
	})
}

func (r *listenerRun) attach() { r.rig.relays.setOwned(true) }

func (r *listenerRun) stop() {
	r.t.Helper()
	r.releasePulls()
	testwait.Returns(r.t, "the listener to stop", func() { r.rig.relays.stop(testwait.Context(r.t)) })
	r.stopped = true
}

func (r *listenerRun) startAgain() {
	r.t.Helper()
	r.host.mu.Lock()
	r.host.frames = map[uint64]relayedFrame{}
	r.host.mu.Unlock()
	r.listen()
	r.attach()
}

// fill gives the session all that it is handed at once, through last, and then keeps the relay from asking for more.
func (r *listenerRun) fill(last uint64) {
	r.t.Helper()
	r.attach()
	testwait.Until(r.t, fmt.Sprintf("the message at %d to reach the session", last), func() (handed, done bool) {
		r.cycle()
		handed = r.host.handed(last)
		return handed, handed
	})
	hold := &runHold{held: make(chan struct{}), release: make(chan struct{})}
	r.hold.Store(hold)
	testwait.Receive(r.t, "the relay to have no request for more mail at the server", hold.held)
}

func (r *listenerRun) releasePulls() {
	if hold := r.hold.Swap(nil); hold != nil {
		close(hold.release)
	}
}

func (r *listenerRun) store(count int) runMail {
	r.t.Helper()
	inbox := r.rig.inbox()
	data := marshalListenerEnvelope(r.t, listenerTestEnvelope(inbox, "expiry-run"))
	acks := make([]natsgo.PubAckFuture, count)
	for i := range acks {
		ack, err := r.rig.harness.client.JS().PublishAsync(inbox, data)
		if err != nil {
			r.t.Fatalf("store message %d of %d: %v", i+1, count, err)
		}
		acks[i] = ack
	}
	var stored runMail
	for i, ack := range acks {
		select {
		case at := <-ack.Ok():
			if i == 0 {
				stored.first = at.Sequence
			}
			stored.last = at.Sequence
		case err := <-ack.Err():
			r.t.Fatalf("store message %d of %d: %v", i+1, count, err)
		case <-testwait.Context(r.t).Done():
			r.t.Fatalf("message %d of %d was not stored in time", i+1, count)
		}
	}
	if stored.last-stored.first != uint64(count-1) {
		r.t.Fatalf("UNKNOWN: %d messages have the sequences %d to %d, want them in a row", count, stored.first, stored.last)
	}
	stored.at = r.rig.now()
	return stored
}

func (r *listenerRun) age(mail runMail, old time.Duration) {
	r.t.Helper()
	if !r.stopped {
		r.cycle()
	}
	r.rig.awaitAnswersJudged(r.t)
	r.rig.setClock(mail.at.Add(old))
}

// expire ends mail by moving the time past its life and deleting it from the front of the stream. A stream that ends it
// by its real age would race with the test's setup on a full machine. TestAMessageDeletedAtTheFrontReadsAsAnExpiredOne
// shows that the listener reads the same either way.
func (r *listenerRun) expire(mail runMail) {
	r.t.Helper()
	r.age(mail, agedMailLife)
	first := r.front()
	apart := (mail.last-first)/runCycles + 1
	for sequence := first; sequence <= mail.last; sequence++ {
		if !r.stopped && (sequence-first)%apart == 0 {
			r.cycle()
		}
		err := testnats.AwaitReply(r.t, fmt.Sprintf("the delete of the message at %d", sequence), func(wait time.Duration) error {
			return r.leader.DeleteMsg(bus.Stream, sequence, natsgo.MaxWait(wait))
		})
		if err != nil && r.front() <= sequence {
			r.t.Fatalf("take the expired message at %d off the stream: %v", sequence, err)
		}
	}
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	r.host.gone = mail.last
}

func (r *listenerRun) front() (first uint64) {
	r.t.Helper()
	if err := testnats.AwaitReply(r.t, "the read of the stream", func(wait time.Duration) error {
		info, err := r.leader.StreamInfo(bus.Stream, natsgo.MaxWait(wait))
		if err == nil {
			first = info.State.FirstSeq
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
	return first
}

func (r *listenerRun) cycle() {
	r.t.Helper()
	testwait.Until(r.t, "a cycle of the listener to end without an error", func() (error, bool) {
		err := r.rig.walkAt(testwait.Context(r.t), r.rig.now())
		return err, err == nil
	})
}

func (r *listenerRun) passOver(mail runMail) {
	r.t.Helper()
	r.age(mail, agedMailLife/3*2)
	testwait.Until(r.t, fmt.Sprintf("the listener's walk to pass the messages through %d", mail.last), func() (uint64, bool) {
		r.cycle()
		through := r.rig.readPlace(r.t).Through
		return through, through >= mail.last
	})
}

func (h *runHost) take(frame relayedFrame) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.frames[frame.seq] = frame
	if header := frame.msg.Header; header.Get(bus.RelayHeaderGap) == "true" {
		sequence, _ := strconv.ParseUint(header.Get("Envoy-Gap-Stream-Seq"), 10, 64)
		h.hear(lossKey{StreamID: header.Get("Envoy-Gap-Stream-Id"), Sequence: sequence})
	}
	if h.done[frame.seq] {
		return answerDone(frame)
	}
	return []string{bus.RelayReplyReceived}
}

func (h *runHost) hear(key lossKey) {
	h.confirm = &key
	if !slices.Contains(h.heard, key) {
		h.heard = append(h.heard, key)
	}
}

func (h *runHost) notices() []lossKey {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.heard)
}

func (h *runHost) handed(sequence uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, handed := h.frames[sequence]
	return handed
}

func (h *runHost) waiting() (count int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sequence := range h.frames {
		if sequence > h.gone && !h.done[sequence] {
			count++
		}
	}
	return count
}

func (r *listenerRun) awaitHanded(sequence uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the message at %d to reach the session", sequence), func() (handed, done bool) {
		handed = r.host.handed(sequence)
		return handed, handed
	})
}

func (r *listenerRun) requireNeverHanded(sequence uint64) {
	r.t.Helper()
	if r.host.handed(sequence) {
		r.t.Fatalf("UNKNOWN: the message at %d reached the session, want it to wait at the server", sequence)
	}
}

func (r *listenerRun) reply(first, last uint64) {
	r.t.Helper()
	for sequence := first; sequence <= last; sequence++ {
		r.host.mu.Lock()
		frame, handed := r.host.frames[sequence]
		r.host.done[sequence] = true
		r.host.mu.Unlock()
		if !handed {
			r.t.Fatalf("UNKNOWN: the session answers the message at %d, which has not reached it", sequence)
		}
		if err := r.host.standIn.conn.Publish(frame.msg.Reply, []byte(bus.RelayReplyDone)); err != nil {
			r.t.Fatalf("answer the message at %d: %v", sequence, err)
		}
	}
	if err := r.host.standIn.conn.FlushWithContext(testnats.Context(r.t)); err != nil {
		r.t.Fatalf("flush the answers to the messages from %d through %d: %v", first, last, err)
	}
}

func (r *listenerRun) answer(first, last uint64) {
	r.t.Helper()
	r.reply(first, last)
<<<<<<< 5807c0c0b7c05d8749756563a812925066127735
	streamID := r.rig.streamID(r.t)
	testwait.Until(r.t, fmt.Sprintf("the listener to have the answers to the messages from %d through %d", first, last), func() (uint64, bool) {
		answered := r.rig.relays.answeredExpiry(expirySession, streamID)
		floor := r.rig.sessionConsumer(r.t, expirySession).AckFloor.Stream
		for sequence := first; sequence <= last; sequence++ {
			if sequence > floor && !answered(session.ExpiryCandidate{Sequence: sequence}) {
				return sequence, false
			}
		}
		return last, true
=======
	testwait.Until(r.t, fmt.Sprintf("the server to have the answers to the messages from %d through %d", first, last), func() (string, bool) {
		waiting, pending := r.host.waiting(), r.rig.sessionConsumer(r.t, expirySession).NumAckPending
		return fmt.Sprintf("it waits for %d, and the session owes %d", pending, waiting), pending == waiting && waiting == r.host.waiting()
>>>>>>> 73a3f40b04750444762f58a16239143566c5afae
	})
}

func (r *listenerRun) register() (told bool) {
	r.t.Helper()
	r.host.mu.Lock()
	back := expiryReturn{epoch: fmt.Sprintf("epoch-%d", r.starts+1), confirms: true, confirmed: r.host.confirm}
	before := len(r.host.heard)
	r.host.confirm = nil
	r.host.mu.Unlock()
	answer := r.rig.comeBack(r.t, back)
	if answer.gap && answer.key == nil {
		r.t.Fatalf("the registration tells a gap with no key: %s", answer.raw)
	}
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	if answer.gap {
		r.host.hear(*answer.key)
	}
	return len(r.host.heard) > before
}

// hear waits until the session has heard so many notices. It registers and the listener goes on with its cycles, as both
// do in turn: one cycle can read the consumer's place before the last delivery shows in it. A cycle waits up to the end of
// the test's time, so this wait has an end before it.
func (r *listenerRun) hear(when string, notices int) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s: the session to hear of its loss, as notice %d", when, notices), func() bool {
		if len(r.host.notices()) < notices && !r.register() {
			r.cycle()
		}
		return len(r.host.notices()) >= notices
	})
	r.requireHeard(when, notices)
}

func (r *listenerRun) requireHeard(when string, notices int) {
	r.t.Helper()
	if heard := r.host.notices(); len(heard) != notices {
		r.t.Fatalf("%s: the session has heard %d notices, want %d: %+v", when, len(heard), notices, heard)
	}
}

func (r *listenerRun) requireNames(when string, first, last uint64) {
	r.t.Helper()
	heard := r.host.notices()
	named := r.rig.reported(r.t, expirySession, heard[len(heard)-1])
	streamID := r.rig.streamID(r.t)
	if !slices.ContainsFunc(named, func(key session.ExpiryKey) bool {
		return (key.StreamID == streamID || key.StreamID == session.AfterKeyStream(streamID)) && first <= key.Sequence && key.Sequence <= last
	}) {
		r.t.Fatalf("%s: the notice names %+v, want a message from %d through %d", when, named, first, last)
	}
}

// requireNoMore lets the session confirm what it heard and read one more message: after that it hears of whatever is
// still on its record.
func (r *listenerRun) requireNoMore(when string, notices int) {
	r.t.Helper()
	r.register()
	r.readOneMore()
	r.register()
	r.requireHeard(when, notices)
}

func (r *listenerRun) readOneMore() {
	r.t.Helper()
	young := r.store(1)
	r.awaitHanded(young.first)
	r.answer(young.first, young.last)
	r.cycle()
}

func (r *listenerRun) leave() {
	r.t.Helper()
	r.releasePulls()
	r.rig.leave(r.t)
	r.starts++
}

func TestASessionThatReadsItsOldMailSlowlyHearsOfNoLossAt16(t *testing.T) {
	t.Parallel()
	requireSlowReaderHears(t, runEdgePlaces, 1)
}

func TestASessionThatReadsItsOldMailSlowlyHearsOfNoLossAt1024(t *testing.T) {
	t.Parallel()
	requireSlowReaderHears(t, runPlaces, 0)
}

func requireSlowReaderHears(t *testing.T, places, most int) {
	t.Helper()
	const half, step = 50, 10
	r := newListenerRun(t, places)
	slowly := func(mail runMail) {
		for first := mail.first; first <= mail.last; first += step {
			r.awaitHanded(first + step - 1)
			r.answer(first, first+step-1)
			r.cycle()
			r.register()
		}
	}
	first := r.store(half)
	r.age(first, 24*time.Hour)
	second := r.store(half)
	r.passOver(first)
	r.attach()
	slowly(first)
	r.expire(first)
	r.passOver(second)
	slowly(second)
	r.expire(second)
	r.cycle()
	r.register()
	r.readOneMore()
	r.register()
	r.register()
	heard := r.host.notices()
	if len(heard) > most {
		t.Fatalf("the session answered each of its %d messages before it expired and heard %d notices, want at most %d: %+v", 2*half, len(heard), most, heard)
	}
	t.Logf("the session heard %d notices", len(heard))
}

func TestAPossibleLossIsToldAtTheFirstRegistrationAfterAnHourAcrossTwoRestartsAt16(t *testing.T) {
	t.Parallel()
	requirePossibleLossToldAfterItsHour(t, runEdgePlaces)
}

func TestAPossibleLossIsToldAtTheFirstRegistrationAfterAnHourAcrossTwoRestartsAt1024(t *testing.T) {
	t.Parallel()
	requirePossibleLossToldAfterItsHour(t, runPlaces)
}

func requirePossibleLossToldAfterItsHour(t *testing.T, places int) {
	t.Helper()
	const unread = 20
	r := newListenerRun(t, places)
	first := r.store(places + 1)
	waits := first.last
	r.age(first, 23*time.Hour)
	second := r.store(unread)
	r.passOver(first)
	r.fill(waits - 1)
	r.answer(first.first, waits-1)
	r.cycle()
	r.passOver(second)
	r.expire(first)
	r.requireNeverHanded(waits)
	gone := r.rig.now()
	r.cycle()
	r.register()
	r.requireHeard("right after the possible loss was found", 0)
	found := r.rig.now()
	for _, later := range []time.Duration{20 * time.Minute, 40 * time.Minute} {
		r.stop()
		r.rig.setClock(gone.Add(later))
		r.startAgain()
		r.awaitHanded(second.first + uint64(min(places, unread)) - 1)
		r.cycle()
		r.register()
		r.requireHeard(fmt.Sprintf("%s after the possible loss was found, with the listener started again", later), 0)
	}
	r.rig.setClock(gone.Add(59 * time.Minute))
	r.cycle()
	r.register()
	r.requireHeard("59 minutes after the possible loss was found", 0)
	r.rig.setClock(found.Add(61 * time.Minute))
	if !r.register() {
		t.Fatal("the first registration after the hour tells nothing of the possible loss")
	}
	r.requireNames("at the first registration after the hour", first.first, waits)
	r.register()
	r.cycle()
	r.register()
	r.requireHeard("after the notice was confirmed", 1)
}

type runBehind struct {
	*listenerRun
	older, younger      runMail
	handed, next, waits uint64
}

// newRunBehind gives a session more mail than it is handed at once. The message at handed expires first, and it has
// reached the session. The one at waits expires later, by between, and it never does. The one at next is the next that
// the session answers.
func newRunBehind(t *testing.T, between time.Duration, places int) runBehind {
	t.Helper()
	r := newListenerRun(t, places)
	older := r.store(places - 1)
	r.age(older, between)
	younger := r.store(5)
	r.age(older, agedMailLife/3*2)
	r.fill(younger.first)
	r.answer(older.first+1, older.last)
	r.passOver(older)
	r.passOver(younger)
	r.requireHeard("before a message expired", 0)
	return runBehind{listenerRun: r, older: older, younger: younger, handed: older.first, next: younger.first, waits: younger.first + 1}
}

func TestALossOfHandedOutMailAndOneOfWaitingMailAreEachToldAt16(t *testing.T) {
	t.Parallel()
	requireHandedAndWaitingLossTold(t, runEdgePlaces)
}

func TestALossOfHandedOutMailAndOneOfWaitingMailAreEachToldAt1024(t *testing.T) {
	t.Parallel()
	requireHandedAndWaitingLossTold(t, runPlaces)
}

func requireHandedAndWaitingLossTold(t *testing.T, places int) {
	t.Helper()
	r := newRunBehind(t, 21*time.Hour, places)
	r.expire(r.older)
	r.cycle()
	r.hear("after the message that was handed out expired", 1)
	r.requireNames("after the message that was handed out expired", r.handed, r.handed)
	r.register()
	r.answer(r.next, r.next)
	r.expire(r.younger)
	r.requireNeverHanded(r.waits)
	r.cycle()
	r.releasePulls()
	r.readOneMore()
	r.hear("after the message that waited expired", 2)
	r.requireNames("after the message that waited expired", r.next, r.waits)
	r.requireNoMore("after both notices", 2)
}

func TestASessionThatStoppedBeforeItWasToldHearsOfItsLossesAtItsReturnAt16(t *testing.T) {
	t.Parallel()
	requireLossesToldAtTheReturn(t, runEdgePlaces)
}

func TestASessionThatStoppedBeforeItWasToldHearsOfItsLossesAtItsReturnAt1024(t *testing.T) {
	t.Parallel()
	requireLossesToldAtTheReturn(t, runPlaces)
}

func requireLossesToldAtTheReturn(t *testing.T, places int) {
	t.Helper()
	r := newRunBehind(t, 6*time.Hour, places)
	r.expire(r.older)
	r.expire(r.younger)
	r.requireNeverHanded(r.waits)
	r.cycle()
	r.requireHeard("before the session stops", 0)
	r.leave()
	r.hear("at the session's return", 1)
	r.requireNames("at the session's return", r.handed, r.handed)
	r.requireNoMore("after the notice", 1)
}

// newQuietRun tells a session of a loss. The session then takes nothing for five hours, in which 20 messages expire.
// The message at next is still stored.
func newQuietRun(t *testing.T) (r *listenerRun, next uint64) {
	t.Helper()
	r = newListenerRun(t, runPlaces)
	lost := r.store(1)
	r.age(lost, 3*time.Hour)
	hours := make([]runMail, 0, 3)
	for _, count := range []int{7, 7, 6} {
		mail := r.store(count)
		r.age(mail, time.Hour)
		hours = append(hours, mail)
	}
	r.age(lost, 24*time.Hour)
	waiting := r.store(1)
	r.passOver(lost)
	r.attach()
	r.awaitHanded(waiting.last)
	r.passOver(hours[2])
	r.expire(lost)
	r.cycle()
	r.hear("after the first loss", 1)
	r.requireNames("after the first loss", lost.first, lost.last)
	for i, mail := range hours {
		r.expire(mail)
		r.cycle()
		r.register()
		r.requireHeard(fmt.Sprintf("%d hours after the notice, with nothing taken", i+3), 1)
	}
	return r, waiting.first
}

func TestLossesWhileASessionTakesNothingAreToldTogetherAfterItsNextMessage(t *testing.T) {
	t.Parallel()
	r, next := newQuietRun(t)
	r.answer(next, next)
	r.cycle()
	r.hear("after the session took a message", 2)
	r.requireNoMore("after the second notice", 2)
}

func TestLossesWhileASessionTakesNothingAreToldTogetherAtItsReturn(t *testing.T) {
	t.Parallel()
	r, _ := newQuietRun(t)
	r.leave()
	r.hear("at the session's return", 2)
	r.requireNoMore("after the second notice", 2)
}

func TestALossOfAHandedOutMessageIsToldByTheNextListener(t *testing.T) {
	t.Parallel()
	r := newListenerRun(t, runPlaces)
	lost := r.store(1)
	r.passOver(lost)
	r.attach()
	r.awaitHanded(lost.first)
	r.stop()
	r.expire(lost)
	r.startAgain()
	r.readOneMore()
	r.hear("after the next listener started", 1)
	r.requireNames("after the next listener started", lost.first, lost.last)
	r.requireNoMore("after the notice", 1)
}

func TestALossAfterANoticeWhoseEndWasNotSavedIsTold(t *testing.T) {
	t.Parallel()
	r := newListenerRun(t, runPlaces)
	first := r.store(1)
	r.age(first, 20*time.Hour)
	next := r.store(1)
	r.age(next, 4*time.Hour)
	lost := r.store(1)
	r.passOver(first)
	r.attach()
	r.awaitHanded(lost.last)
	r.expire(first)
	r.passOver(lost)
	r.hear("after the first loss", 1)
	r.register()
	r.failing.Store(true)
	r.reply(next.first, next.last)
	testwait.Eventually(t, "the save of the session's next answer to fail", func() bool { return r.failed.Load() > 0 })
	r.stop()
	r.failing.Store(false)
	r.startAgain()
	r.awaitHanded(lost.last)
	r.expire(next)
	r.expire(lost)
	r.cycle()
	r.readOneMore()
	r.hear("after the session took its next message", 2)
	r.requireNames("after the session took its next message", lost.first, lost.last)
	r.requireNoMore("after the second notice", 2)
}

func TestMailReadShortlyBeforeItExpiresIsNoLoss(t *testing.T) {
	t.Parallel()
	r := newListenerRun(t, runPlaces)
	r.leave()
	mail := r.store(5)
	r.passOver(mail)
	r.age(mail, agedMailLife-session.ExpiryFrontMargin-10*time.Minute)
	r.attach()
	r.register()
	r.awaitHanded(mail.last)
	r.answer(mail.first, mail.last)
	r.cycle()
	r.expire(mail)
	r.cycle()
	r.register()
	r.requireNoMore("after the messages that the session read expired", 0)
}
