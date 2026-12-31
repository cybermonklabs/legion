//go:build testhooks

package main

import (
	"errors"
	"fmt"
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
	heard   []lossKey
	confirm *lossKey
}

// listenerRun is one listener after the other on a stream of three copies whose messages expire after maxAge, which
// stands for 72 hours.
type listenerRun struct {
	t       *testing.T
	url     string
	maxAge  time.Duration
	places  int
	rig     *expiryRig
	host    *runHost
	later   time.Duration
	starts  int
	stopped bool
	hold    atomic.Pointer[runHold]
	failing atomic.Bool
	failed  atomic.Int32
}

func (r *listenerRun) logPhase(phase string, start time.Time, first, last uint64) {
	end := time.Now()
	r.t.Logf("retention test=%q phase=%s first=%d last=%d start=%d end=%d elapsed=%d",
		r.t.Name(), phase, first, last, start.UnixNano(), end.UnixNano(), end.Sub(start).Nanoseconds())
}

func newListenerRun(t *testing.T, maxAge time.Duration, places int) *listenerRun {
	t.Helper()
	start := time.Now()
	r := &listenerRun{t: t, url: testnats.StartCluster(t, 3).URLs()[0], maxAge: maxAge, places: places}
	r.listen(bus.ConnectOwningStream)
	js := r.rig.harness.client.JS()
	info := testnats.AwaitSettledStream(t, js, bus.Stream)
	if copies := testnats.Copies(info.Cluster); copies != 3 {
		t.Fatalf("UNKNOWN: %d servers hold a copy of the stream, want 3", copies)
	}
	info.Config.MaxAge, info.Config.Duplicates = maxAge, maxAge
	testnats.UpdateStream(t, js, info.Config)
	r.cycle()
	r.rig.joinAs(t, expirySession, expiryReturn{confirms: true})
	r.host = &runHost{frames: map[uint64]relayedFrame{}, done: map[uint64]bool{}}
	r.host.standIn = startSessionStandIn(t, r.url, expirySession, r.host.take)
	go func() {
		for {
			select {
			case <-r.host.standIn.frames:
			case <-t.Context().Done():
				return
			}
		}
	}()
	r.logPhase("fixture", start, 0, 0)
	return r
}

func (r *listenerRun) listen(connect func(urls []string, options ...bus.ConnectOption) (*bus.Client, error)) {
	r.t.Helper()
	client, err := connect([]string{r.url}, bus.WithReplicas(3), answeredRequests(r.t), bus.WithKeepInterval(backgroundReadsHeld))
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
	r.rig.setClock(time.Now().Add(r.later))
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

// startAgain starts the next listener. It does not own the stream: an owner sets its messages' 72 hours again.
func (r *listenerRun) startAgain() {
	r.t.Helper()
	r.host.mu.Lock()
	r.host.frames = map[uint64]relayedFrame{}
	r.host.mu.Unlock()
	r.listen(bus.Connect)
	r.attach()
}

// fill gives the session all that it is handed at once, through last, and then keeps the relay from asking for more. The
// message at oldest has to be stored still: once it expires, its place goes to a message that waits at the server.
func (r *listenerRun) fill(oldest, last uint64) {
	r.t.Helper()
	start := time.Now()
	r.attach()
	testwait.Eventually(r.t, fmt.Sprintf("the message at %d to reach the session, or the one at %d to expire", last, oldest), func() bool {
		r.cycle()
		return r.host.handed(last) || r.front() > oldest
	})
	r.logPhase("fill-delivery", start, oldest, last)
	start = time.Now()
	hold := &runHold{held: make(chan struct{}), release: make(chan struct{})}
	r.hold.Store(hold)
	testwait.Receive(r.t, "the relay to have no request for more mail at the server", hold.held)
	r.logPhase("pull-held", start, oldest, last)
	r.inTime(oldest, "when the relay asked for no more mail")
}

// inTime skips a try whose setup came too late for its case: the message at sequence had to be stored still.
func (r *listenerRun) inTime(sequence uint64, when string) {
	r.t.Helper()
	start := time.Now()
	if front := r.front(); front > sequence {
		r.t.Skipf("the setup came too late: the stream begins at %d, and the message at %d had to be stored still %s", front, sequence, when)
	}
	r.logPhase("still-stored", start, sequence, sequence)
}

func (r *listenerRun) releasePulls() {
	if hold := r.hold.Swap(nil); hold != nil {
		close(hold.release)
	}
}

func (r *listenerRun) store(count int) runMail {
	r.t.Helper()
	start := time.Now()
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
	stored.at = time.Now()
	r.logPhase("publish-and-ack", start, stored.first, stored.last)
	return stored
}

func (r *listenerRun) awaitAge(mail runMail, age time.Duration) {
	r.t.Helper()
	start := time.Now()
	testwait.Until(r.t, fmt.Sprintf("the messages through %d to be %s old", mail.last, age), func() (time.Duration, bool) {
		old := time.Since(mail.at)
		return old, old >= age
	})
	r.logPhase("intended-aging", start, mail.first, mail.last)
}

// awaitExpired waits until the message at sequence has left the stream. A listener that runs goes on with its cycles
// meanwhile, as it does each minute: a minute of the 72 hours is a few milliseconds here, so at each look.
func (r *listenerRun) awaitExpired(sequence uint64) {
	r.t.Helper()
	start := time.Now()
	var cycleWork time.Duration
	var cycles int
	testwait.Until(r.t, fmt.Sprintf("the message at %d to expire", sequence), func() (uint64, bool) {
		if !r.stopped {
			cycleStart := time.Now()
			r.cycle()
			cycleWork += time.Since(cycleStart)
			cycles++
		}
		first := r.front()
		return first, first > sequence
	})
	r.logPhase("native-expiry", start, sequence, sequence)
	r.t.Logf("retention test=%q expiry_target=%d cycles=%d cycle_work=%d", r.t.Name(), sequence, cycles, cycleWork.Nanoseconds())
}

func (r *listenerRun) front() uint64 {
	r.t.Helper()
	info, err := r.rig.harness.client.JS().StreamInfo(bus.Stream, testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
	return info.State.FirstSeq
}

func (r *listenerRun) cycle() {
	r.t.Helper()
	testwait.Until(r.t, "a cycle of the listener to end without an error", func() (error, bool) {
		err := r.rig.walkAt(testwait.Context(r.t), time.Now().Add(r.later))
		return err, err == nil
	})
}

func (r *listenerRun) passOver(mail runMail) {
	r.t.Helper()
	r.awaitAge(mail, r.maxAge/3*2)
	start := time.Now()
	testwait.Until(r.t, fmt.Sprintf("the listener's walk to pass the messages through %d", mail.last), func() (uint64, bool) {
		r.cycle()
		through := r.rig.readPlace(r.t).Through
		return through, through >= mail.last
	})
	r.logPhase("walk", start, mail.first, mail.last)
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

func (r *listenerRun) awaitHanded(sequence uint64) {
	r.t.Helper()
	start := time.Now()
	testwait.Eventually(r.t, fmt.Sprintf("the message at %d to reach the session or to expire", sequence), func() bool {
		return r.host.handed(sequence) || r.front() > sequence
	})
	if !r.host.handed(sequence) {
		r.inTime(sequence, "until it reached the session")
	}
	r.logPhase("delivery", start, sequence, sequence)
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
	start := time.Now()
	r.reply(first, last)
	r.logPhase("answer-reply", start, first, last)
	start = time.Now()
	streamID := r.rig.streamID(r.t)
	testwait.Until(r.t, fmt.Sprintf("the listener to have the answers to the messages from %d through %d", first, last), func() (uint64, bool) {
		answered := r.rig.relays.answeredExpiry(expirySession, streamID)
		floor := r.rig.sessionConsumer(r.t, expirySession).AckFloor.Stream
		for sequence := first; sequence <= last; sequence++ {
			if sequence > floor && !answered(sequence) {
				return sequence, false
			}
		}
		return last, true
	})
	r.logPhase("answer-judgment", start, first, last)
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

// runCap is the time in which one test begins another try. A test may take a minute with all its tries.
const runCap = 55 * time.Second

// untilReached runs a case whose setup races with the end of its messages. A try that was too slow for its case is
// skipped, since it says nothing of the listener, and the next one begins if a whole try, which takes so long, still fits.
func untilReached(t *testing.T, takes time.Duration, try func(t *testing.T)) {
	t.Helper()
	for began, tries := time.Now(), 1; ; tries++ {
		reached := true
		t.Run(fmt.Sprintf("try %d", tries), func(t *testing.T) {
			defer func() { reached = !t.Skipped() }()
			try(t)
		})
		if reached {
			return
		}
		if time.Since(began)+takes > runCap {
			t.Fatalf("UNKNOWN: neither red nor green: the setup came too late in each try (%d), so the case was never reached", tries)
		}
	}
}

func TestASessionThatReadsItsOldMailSlowlyHearsOfNoLossAt16(t *testing.T) {
	t.Parallel()
	untilReached(t, 36*time.Second, func(t *testing.T) { requireSlowReaderHears(t, runEdgePlaces, 1) })
}

func TestASessionThatReadsItsOldMailSlowlyHearsOfNoLossAt1024(t *testing.T) {
	t.Parallel()
	untilReached(t, 36*time.Second, func(t *testing.T) { requireSlowReaderHears(t, runPlaces, 0) })
}

func requireSlowReaderHears(t *testing.T, places, most int) {
	t.Helper()
	const half, step = 50, 10
	r := newListenerRun(t, 24*time.Second, places)
	slowly := func(mail runMail) {
		start := time.Now()
		for first := mail.first; first <= mail.last; first += step {
			r.awaitHanded(first + step - 1)
			r.answer(first, first+step-1)
			r.cycle()
			r.register()
		}
		r.logPhase("read-batch", start, mail.first, mail.last)
	}
	first := r.store(half)
	r.awaitAge(first, 8*time.Second)
	second := r.store(half)
	r.passOver(first)
	r.attach()
	slowly(first)
	r.inTime(first.first, "when the session had answered it")
	r.awaitExpired(first.last)
	r.passOver(second)
	slowly(second)
	r.inTime(second.first, "when the session had answered it")
	r.awaitExpired(second.last)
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
	untilReached(t, 30*time.Second, func(t *testing.T) { requirePossibleLossToldAfterItsHour(t, runEdgePlaces) })
}

func TestAPossibleLossIsToldAtTheFirstRegistrationAfterAnHourAcrossTwoRestartsAt1024(t *testing.T) {
	t.Parallel()
	untilReached(t, 30*time.Second, func(t *testing.T) { requirePossibleLossToldAfterItsHour(t, runPlaces) })
}

func requirePossibleLossToldAfterItsHour(t *testing.T, places int) {
	t.Helper()
	const unread = 20
	r := newListenerRun(t, 24*time.Second, places)
	first := r.store(places + 1)
	waits := first.last
	r.awaitAge(first, 8*time.Second)
	second := r.store(unread)
	r.passOver(first)
	r.fill(first.first, waits-1)
	r.answer(first.first, waits-1)
	r.cycle()
	r.inTime(first.first, "when the session had answered it")
	r.passOver(second)
	r.awaitExpired(waits)
	r.requireNeverHanded(waits)
	r.cycle()
	r.register()
	r.requireHeard("right after the possible loss was found", 0)
	for _, r.later = range []time.Duration{20 * time.Minute, 40 * time.Minute} {
		r.stop()
		r.startAgain()
		r.awaitHanded(second.first + uint64(min(places, unread)) - 1)
		r.cycle()
		r.register()
		r.requireHeard(fmt.Sprintf("%s after the possible loss was found, with the listener started again", r.later), 0)
	}
	r.later = 59 * time.Minute
	r.cycle()
	r.register()
	r.requireHeard("59 minutes after the possible loss was found", 0)
	r.later = 61 * time.Minute
	r.rig.setClock(time.Now().Add(r.later))
	if !r.register() {
		t.Fatal("the first registration after the hour tells nothing of the possible loss")
	}
	r.inTime(second.first, "when the hour was over")
	r.requireNames("at the first registration after the hour", first.first, waits)
	r.register()
	r.cycle()
	r.register()
	r.requireHeard("after the notice was confirmed", 1)
}

type runBehind struct {
	*listenerRun
	handed, next, waits, last uint64
}

// newRunBehind gives a session more mail than it is handed at once. The message at handed expires first, and it has
// reached the session. The one at waits expires later, by between, and it never does. The one at next is the next that
// the session answers.
func newRunBehind(t *testing.T, maxAge, between time.Duration, places int) runBehind {
	t.Helper()
	r := newListenerRun(t, maxAge, places)
	first := r.store(places - 1)
	r.awaitAge(first, between)
	second := r.store(5)
	r.awaitAge(first, maxAge/3*2)
	r.fill(first.first, second.first)
	r.answer(first.first+1, first.last)
	r.passOver(first)
	r.inTime(first.first, "when the listener's walk had passed it")
	r.passOver(second)
	r.inTime(second.first, "when the listener's walk had passed it")
	r.requireHeard("before a message expired", 0)
	return runBehind{listenerRun: r, handed: first.first, next: second.first, waits: second.first + 1, last: second.last}
}

func TestALossOfHandedOutMailAndOneOfWaitingMailAreEachToldAt16(t *testing.T) {
	t.Parallel()
	untilReached(t, 35*time.Second, func(t *testing.T) { requireHandedAndWaitingLossTold(t, runEdgePlaces) })
}

func TestALossOfHandedOutMailAndOneOfWaitingMailAreEachToldAt1024(t *testing.T) {
	t.Parallel()
	untilReached(t, 35*time.Second, func(t *testing.T) { requireHandedAndWaitingLossTold(t, runPlaces) })
}

func requireHandedAndWaitingLossTold(t *testing.T, places int) {
	t.Helper()
	r := newRunBehind(t, 24*time.Second, 7*time.Second, places)
	r.awaitExpired(r.next - 1)
	firstExpired := time.Now()
	r.cycle()
	r.hear("after the message that was handed out expired", 1)
	r.requireNames("after the message that was handed out expired", r.handed, r.handed)
	r.register()
	r.answer(r.next, r.next)
	r.logPhase("first-expiry-to-next-answer", firstExpired, r.next, r.next)
	r.awaitExpired(r.last)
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
	untilReached(t, 17*time.Second, func(t *testing.T) { requireLossesToldAtTheReturn(t, runEdgePlaces) })
}

func TestASessionThatStoppedBeforeItWasToldHearsOfItsLossesAtItsReturnAt1024(t *testing.T) {
	t.Parallel()
	untilReached(t, 17*time.Second, func(t *testing.T) { requireLossesToldAtTheReturn(t, runPlaces) })
}

func requireLossesToldAtTheReturn(t *testing.T, places int) {
	t.Helper()
	r := newRunBehind(t, 12*time.Second, time.Second, places)
	r.awaitExpired(r.last)
	r.requireNeverHanded(r.waits)
	r.cycle()
	r.requireHeard("before the session stops", 0)
	r.leave()
	r.hear("at the session's return", 1)
	r.requireNames("at the session's return", r.handed, r.handed)
	r.requireNoMore("after the notice", 1)
}

// newQuietRun tells a session of a loss. The session then takes nothing for three hours, in which 20 messages expire.
// The message at next is still stored.
func newQuietRun(t *testing.T) (r *listenerRun, next uint64) {
	t.Helper()
	const maxAge = 12 * time.Second
	r = newListenerRun(t, maxAge, runPlaces)
	lost := r.store(1)
	r.awaitAge(lost, 500*time.Millisecond)
	hours := make([]runMail, 0, 3)
	for _, count := range []int{7, 7, 6} {
		mail := r.store(count)
		r.awaitAge(mail, maxAge/72)
		hours = append(hours, mail)
	}
	r.awaitAge(lost, 4*time.Second)
	waiting := r.store(1)
	r.passOver(lost)
	r.attach()
	r.awaitHanded(waiting.last)
	r.passOver(hours[2])
	r.awaitExpired(lost.last)
	r.cycle()
	r.hear("after the first loss", 1)
	r.requireNames("after the first loss", lost.first, lost.last)
	r.inTime(hours[1].first, "when the session heard the first notice")
	for i, mail := range hours {
		r.awaitExpired(mail.last)
		r.cycle()
		r.register()
		r.requireHeard(fmt.Sprintf("hour %d after the notice, with nothing taken", i+1), 1)
	}
	return r, waiting.first
}

func TestLossesWhileASessionTakesNothingAreToldTogetherAfterItsNextMessage(t *testing.T) {
	t.Parallel()
	untilReached(t, 17*time.Second, func(t *testing.T) {
		r, next := newQuietRun(t)
		r.answer(next, next)
		r.cycle()
		r.hear("after the session took a message", 2)
		r.requireNoMore("after the second notice", 2)
	})
}

func TestLossesWhileASessionTakesNothingAreToldTogetherAtItsReturn(t *testing.T) {
	t.Parallel()
	untilReached(t, 17*time.Second, func(t *testing.T) {
		r, _ := newQuietRun(t)
		r.leave()
		r.hear("at the session's return", 2)
		r.requireNoMore("after the second notice", 2)
	})
}

func TestALossOfAHandedOutMessageIsToldByTheNextListener(t *testing.T) {
	t.Parallel()
	untilReached(t, 16*time.Second, func(t *testing.T) {
		r := newListenerRun(t, 12*time.Second, runPlaces)
		lost := r.store(1)
		r.passOver(lost)
		r.attach()
		r.awaitHanded(lost.first)
		r.stop()
		r.awaitExpired(lost.last)
		r.startAgain()
		r.readOneMore()
		r.hear("after the next listener started", 1)
		r.requireNames("after the next listener started", lost.first, lost.last)
		r.requireNoMore("after the notice", 1)
	})
}

func TestALossAfterANoticeWhoseEndWasNotSavedIsTold(t *testing.T) {
	t.Parallel()
	untilReached(t, 28*time.Second, func(t *testing.T) {
		r := newListenerRun(t, 18*time.Second, runPlaces)
		first := r.store(1)
		r.awaitAge(first, 5*time.Second)
		next := r.store(1)
		r.awaitAge(next, time.Second)
		lost := r.store(1)
		r.passOver(first)
		r.attach()
		r.awaitHanded(lost.last)
		r.awaitExpired(first.last)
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
		r.inTime(next.first, "when the next listener had started")
		r.awaitExpired(lost.last)
		r.cycle()
		r.readOneMore()
		r.hear("after the session took its next message", 2)
		r.requireNames("after the session took its next message", lost.first, lost.last)
		r.requireNoMore("after the second notice", 2)
	})
}

func TestMailReadShortlyBeforeItExpiresIsNoLoss(t *testing.T) {
	t.Parallel()
	untilReached(t, 28*time.Second, func(t *testing.T) {
		const maxAge = 24 * time.Second
		r := newListenerRun(t, maxAge, runPlaces)
		r.leave()
		mail := r.store(5)
		r.passOver(mail)
		r.attach()
		r.register()
		r.awaitHanded(mail.last)
		r.answer(mail.first, mail.last)
		r.cycle()
		if left := maxAge - time.Since(mail.at); left <= session.ExpiryFrontMargin {
			t.Skipf("the setup came too late: the messages had %s left when the session had answered them, want more than %s", left, session.ExpiryFrontMargin)
		}
		r.awaitExpired(mail.last)
		r.cycle()
		r.register()
		r.requireNoMore("after the messages that the session read expired", 0)
	})
}
