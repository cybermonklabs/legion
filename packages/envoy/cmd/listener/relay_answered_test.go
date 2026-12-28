package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	answerRepeatWait = 5 * time.Second
	answerPlaces     = 16
	answerSoon       = 20 * time.Second
	answerRole       = "relay-answered"
	answerKey        = "legion-outbox:8612"
)

var errAnswerNotStored = errors.New("the store did not take the answer's write")

type answerRig struct {
	*expiryRig
	fake    *clocktest.Fake
	probe   *bucketWriteProbe
	failed  *atomic.Int32
	wire    *causeWire
	standIn *sessionStandIn
	role    contracts.Envelope
}

type answerSettings struct {
	repeatWait time.Duration
	places     int
	answer     func(relayedFrame) []string
}

func newAnswerRig(t *testing.T, settings answerSettings) *answerRig {
	t.Helper()
	rig := answerRigOn(t, expiryRelay(t), settings, expiryRigOn)
	rig.join(t, expirySession)
	return rig
}

func answerRigOn(t *testing.T, relay *relayRig, settings answerSettings, over func(*testing.T, *relayRig, ...session.KnownSessionsOption) *expiryRig) *answerRig {
	t.Helper()
	rig := &answerRig{fake: clocktest.New(time.Now()), probe: &bucketWriteProbe{}, failed: &atomic.Int32{}}
	relay.relays.clock = rig.fake
	if settings.repeatWait > 0 {
		relay.deps.consumers.consumers.SetAckWait(settings.repeatWait)
	}
	if settings.places > 0 {
		relay.deps.consumers.consumers.SetMaxAckPending(settings.places)
	}
	rig.expiryRig = over(t, relay, session.WithKnownSessionBucketWrap(rig.probe.wrap))
	return rig
}

func (r *answerRig) listen(t *testing.T, settings answerSettings) {
	t.Helper()
	r.wire = watchCauseWire(t, r.url, "$JS.API.CONSUMER.>", "$JS.ACK.>", "$KV."+bus.KnownSessionBucket+".>")
	r.standIn = r.attach(t, settings.answer)
}

func newToldRig(t *testing.T, settings answerSettings) *answerRig {
	t.Helper()
	rig := newAnswerRig(t, settings)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.expire(t, lost)
	back := expiryReturn{confirms: true}
	told := expiryAnswerOf(t, rig.send(t, rig.registration(t, back)))
	if !told.gap || told.key == nil {
		t.Fatalf("UNKNOWN: with the message at %d expired unread, the registration tells no notice: %s", lost, told.raw)
	}
	if again := expiryAnswerOf(t, rig.send(t, rig.registration(t, back.confirming(told.key)))); again.gap {
		t.Fatalf("UNKNOWN: the registration that confirms the notice tells one more: %s", again.raw)
	}
	if !rig.marked(t) {
		t.Fatal("UNKNOWN: after its notice the session's record holds no mark that it was told")
	}
	rig.listen(t, settings)
	return rig
}

func (r *answerRig) expire(t *testing.T, through uint64) {
	t.Helper()
	if err := r.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		t.Fatalf("remove the messages through %d from the stream: %v", through, err)
	}
}

func (r *answerRig) marked(t *testing.T) bool {
	t.Helper()
	record, found, err := r.deps.known.Read(testwait.Context(t), r.sessionID)
	if err != nil || !found || record.Expiry == nil {
		t.Fatalf("read the record of %s: found %t, %v", r.sessionID, found, err)
	}
	return record.Expiry.Told
}

func (r *answerRig) markTold(t *testing.T) {
	t.Helper()
	if err := r.relays.updateExpiry(testwait.Context(t), r.sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Told = true
		return nil
	}); err != nil {
		t.Fatalf("mark %s as told: %v", r.sessionID, err)
	}
}

func (r *answerRig) requireNoHole(t *testing.T, through uint64) {
	t.Helper()
	const passed = math.MaxInt64
	streamID := r.streamID(t)
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for record := range r.relays.expiryRecordsLocked(r.sessionID, streamID) {
		if proof := record.expiry.progress.Judge(session.ExpiryPosition{Stream: passed, Consumer: through}, 0, time.Time{}); proof.Through != passed {
			t.Errorf("with %d deliveries answered the proof ends at %d, so the relay counts a hole among them", through, proof.Through)
		}
		return
	}
	t.Errorf("UNKNOWN: no relay of %s holds what it took", r.sessionID)
}

func (r *answerRig) failWrites(times int64) {
	var left atomic.Int64
	left.Store(times)
	r.probe.set(func() {
		r.probe.beforeSend = func(_, key string) error {
			if key != r.sessionID || left.Add(-1) < 0 {
				return nil
			}
			r.failed.Add(1)
			return errAnswerNotStored
		}
	})
}

func (r *answerRig) takeWrites() { r.probe.set(func() { r.probe.beforeSend = nil }) }

func (r *answerRig) awaitFailed(t *testing.T, writes int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d writes of an answer to fail", writes), func() (int32, bool) {
		failed := r.failed.Load()
		return failed, failed >= writes
	})
}

func (r *answerRig) consumer(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	return r.sessionConsumer(t, r.sessionID)
}

func (r *answerRig) awaitAnsweredByTheListener(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to acknowledge the message at %d, which its host has answered", seq), func() (string, bool) {
		select {
		case frame := <-r.standIn.frames:
			t.Fatalf("the host was sent the message at %d again, which it had answered", frame.seq)
		default:
		}
		info := r.consumer(t)
		return fmt.Sprintf("%d unacknowledged, floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 0 && info.AckFloor.Stream >= seq
	})
}

func (r *answerRig) requireHeld(t *testing.T, unacknowledged int, last uint64) {
	t.Helper()
	const line = "session relay holds the acknowledgement of an answered message until the session's record takes the answer; the listener answers the message itself when it comes again"
	held := func() bool {
		return len(linesIn(r.harness.logs.String(), line, map[string]any{"session_id": r.sessionID, "stream_seq": float64(last)})) > 0 &&
			r.consumer(t).NumAckPending == unacknowledged
	}
	if !testwait.Holds(answerSoon, testwait.Poll, held) {
		t.Fatalf("%s after the answer to the message at %d, %d messages are unacknowledged, want %d, that one among them", answerSoon, last, r.consumer(t).NumAckPending, unacknowledged)
	}
}

func (r *answerRig) seen(t *testing.T) (subjects []string, bodies [][]byte) {
	t.Helper()
	through := r.wire.syncRig(t, r.sessionConsumerRig)
	return r.wire.log[:through], r.wire.data[:through]
}

func (r *answerRig) requireConsumerKept(t *testing.T) {
	t.Helper()
	subjects, bodies := r.seen(t)
	for i, subject := range subjects {
		call, _, ours := strings.Cut(strings.TrimPrefix(subject, "$JS.API.CONSUMER."), "."+bus.Stream+".")
		if !ours {
			continue
		}
		made := strings.HasSuffix(call, "CREATE") && !strings.Contains(string(bodies[i]), `"action":"update"`)
		if made || call == "DELETE" || call == "RESET" {
			t.Errorf("the server was asked %s %s, want no consumer made, deleted or reset", subject, bodies[i])
		}
	}
}

func (r *answerRig) acknowledged(t *testing.T) (deliveries []string) {
	t.Helper()
	subjects, bodies := r.seen(t)
	prefix := "$JS.ACK." + bus.Stream + "." + fixedConsumerName(t, r.sessionID) + "."
	for i, subject := range subjects {
		numbers, ours := strings.CutPrefix(subject, prefix)
		if fields := strings.Split(numbers, "."); ours && len(fields) > 2 && (len(bodies[i]) == 0 || string(bodies[i]) == "+ACK") {
			deliveries = append(deliveries, fmt.Sprintf("message %s as delivery %s", fields[1], fields[2]))
		}
	}
	return deliveries
}

func (r *answerRig) stored(t *testing.T) int {
	t.Helper()
	subjects, _ := r.seen(t)
	writes := 0
	for _, subject := range subjects {
		if subject == "$KV."+bus.KnownSessionBucket+"."+r.sessionID {
			writes++
		}
	}
	return writes
}

func (r *answerRig) requireLaterLossTold(t *testing.T) {
	t.Helper()
	r.relays.setOwned(false)
	lost := r.store(t, r.inbox())
	r.expire(t, lost)
	r.comeBack(t, expiryReturn{confirms: true})
	r.fake.Advance(session.ExpiryLossPatience)
	if answer := r.comeBack(t, expiryReturn{confirms: true}); !answer.gap {
		t.Fatalf("the message at %d expired unread after the session's answer, and the next registration tells nothing: %s", lost, answer.raw)
	}
}

func (r *answerRig) stopListener(t *testing.T) {
	t.Helper()
	testwait.Returns(t, "the listener's relays to stop", func() { r.relays.stop(testwait.Context(t)) })
}

func (r *answerRig) startListener(t *testing.T, settings answerSettings) *answerRig {
	t.Helper()
	client := relayRigClient(t, r.url, bus.WithKeepInterval(backgroundReadsHeld))
	next := answerRigOn(t, newRelayRigUnownedOn(t, client, r.url, relayPauseFirst, relayPauseMax), settings, unwalkedExpiryRigOn)
	next.sessionID, next.resume, next.wire, next.standIn, next.role = r.sessionID, r.resume, r.wire, r.standIn, r.role
	next.relays.setOwned(true)
	return next
}

type answerPath struct {
	name  string
	store func(t *testing.T, rig *answerRig) uint64
	frame func(t *testing.T, rig *answerRig) relayedFrame
	ended func(t *testing.T, rig *answerRig)
}

func (p answerPath) handOver(t *testing.T, rig *answerRig) relayedFrame {
	t.Helper()
	seq := p.store(t, rig)
	return p.taken(t, rig, seq)
}

func (p answerPath) taken(t *testing.T, rig *answerRig, seq uint64) relayedFrame {
	t.Helper()
	frame := p.frame(t, rig)
	if frame.seq != seq {
		t.Fatalf("UNKNOWN: the host was sent the message at %d, want the one at %d", frame.seq, seq)
	}
	return frame
}

func inboxMail(t *testing.T, rig *answerRig) uint64 {
	t.Helper()
	return rig.store(t, rig.inbox())
}

func firstFrame(t *testing.T, rig *answerRig) relayedFrame {
	t.Helper()
	return rig.standIn.receive(t, 1)[0]
}

func frameAfterAPause(t *testing.T, rig *answerRig) relayedFrame {
	t.Helper()
	firstFrame(t, rig)
	expireReceiptWait(t, rig.fake)
	backoff := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	rig.fake.Set(backoff)
	return firstFrame(t, rig)
}

func roleMail(t *testing.T, rig *answerRig) uint64 {
	t.Helper()
	item, header, _ := owedFrame(answerRole, receiptDaemon, rig.sessionID, answerKey, true)
	rig.role = item
	return storeOwed(t, rig.relayRig, rig.sessionID, item, header)
}

func requireTheReceipt(t *testing.T, rig *answerRig) {
	t.Helper()
	_, _, id := owedFrame(answerRole, receiptDaemon, rig.sessionID, answerKey, true)
	requireReceipt(t, rig.relayRig, rig.role, id, answerKey, rig.sessionID, answerRole)
}

func nothingMore(*testing.T, *answerRig) {}

var answerPaths = []answerPath{
	{"an ordinary answer", inboxMail, firstFrame, nothingMore},
	{"the answer to a frame sent again after a pause", inboxMail, frameAfterAPause, nothingMore},
	{"a role message that owes a receipt", roleMail, firstFrame, requireTheReceipt},
	{"a role message sent again after a pause", roleMail, frameAfterAPause, requireTheReceipt},
}

func TestALossIsToldAfterTheWriteOfTheFirstAnswerFailedOnce(t *testing.T) {
	t.Parallel()
	for _, path := range answerPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newToldRig(t, answerSettings{repeatWait: answerRepeatWait})
			frame := path.handOver(t, rig)
			rig.failWrites(1)
			rig.standIn.reply(frame, bus.RelayReplyDone)
			rig.awaitFailed(t, 1)
			rig.awaitAnsweredByTheListener(t, frame.seq)
			path.ended(t, rig)
			rig.requireConsumerKept(t)
			rig.requireLaterLossTold(t)
		})
	}
}

func TestALossIsToldWhereTheListenerRestartsAfterTheWriteOfTheFirstAnswerFailed(t *testing.T) {
	t.Parallel()
	for _, path := range answerPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			settings := answerSettings{}
			rig := newToldRig(t, settings)
			frame := path.handOver(t, rig)
			rig.failWrites(math.MaxInt64)
			rig.standIn.reply(frame, bus.RelayReplyDone)
			rig.awaitFailed(t, 1)
			rig.stopListener(t)
			next := rig.startListener(t, settings)
			again := rig.standIn.collect(t, 1, answerSoon)[0]
			if again.seq != frame.seq {
				t.Fatalf("the listener that started sent the host the message at %d, want the one at %d again", again.seq, frame.seq)
			}
			rig.standIn.reply(again, bus.RelayReplyDone)
			next.awaitAnsweredByTheListener(t, frame.seq)
			path.ended(t, next)
			rig.requireConsumerKept(t)
			next.requireConsumerKept(t)
			next.requireLaterLossTold(t)
		})
	}
}

func TestTheListenerAnswersTheRepeatOfAnAnsweredMessage(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{repeatWait: answerRepeatWait})
	seq := rig.store(t, rig.inbox())
	frame := firstFrame(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	rig.awaitAnsweredByTheListener(t, seq)
	if got, want := rig.acknowledged(t), []string{fmt.Sprintf("message %d as delivery 2", seq)}; !slices.Equal(got, want) {
		t.Errorf("the listener acknowledged %q, want %q", got, want)
	}
	if writes := rig.stored(t); writes != 1 {
		t.Errorf("the session's record was written %d times, want once, at the repeat", writes)
	}
	if delivered := rig.consumer(t).Delivered.Consumer; delivered != 2 {
		t.Errorf("the server delivered %d times, want the message and its one repeat", delivered)
	}
	rig.requireNoHole(t, 2)
	rig.requireConsumerKept(t)
	rig.requireLaterLossTold(t)
}

func TestOneHeldAcknowledgementLeavesTheOtherPlacesToTheSessionsMail(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{repeatWait: answerRepeatWait, places: answerPlaces, answer: answerDone})
	rig.failWrites(math.MaxInt64)
	stored := make([]uint64, answerPlaces+1)
	for i := range stored {
		stored[i] = rig.store(t, rig.inbox())
	}
	requireSequences(t, rig.standIn.collect(t, len(stored), answerSoon), stored...)
	const repeats = 2
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool {
		info := rig.consumer(t)
		return info.NumAckPending == 1 && info.AckFloor.Stream < stored[0] && info.Delivered.Consumer >= uint64(len(stored)+repeats)
	}) {
		info := rig.consumer(t)
		t.Fatalf("%s after the answers, %d messages are unacknowledged above the floor %d after %d deliveries, want only the one at %d, which came again %d times",
			answerSoon, info.NumAckPending, info.AckFloor.Stream, info.Delivered.Consumer, stored[0], repeats)
	}
	rig.awaitFailed(t, int32(len(stored)+repeats))
	last := rig.store(t, rig.inbox())
	requireSequences(t, rig.standIn.collect(t, 1, answerSoon), last)
	rig.takeWrites()
	rig.awaitAnsweredByTheListener(t, last)
	if rig.marked(t) {
		t.Error("after the write that landed the record still says that the session was told")
	}
	rig.requireConsumerKept(t)
}

func requireSequences(t *testing.T, frames []relayedFrame, want ...uint64) {
	t.Helper()
	got := make([]uint64, len(frames))
	for i, frame := range frames {
		got[i] = frame.seq
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the host was sent the messages at %v, want %v", got, want)
	}
}

func TestAnAnswerThatIsNotTheFirstAfterANoticeWaitsForNoWrite(t *testing.T) {
	t.Parallel()
	for _, path := range answerPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newAnswerRig(t, answerSettings{})
			seq := path.store(t, rig)
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "before the session reads it", seq)
			rig.listen(t, answerSettings{})
			rig.failWrites(math.MaxInt64)
			rig.standIn.reply(path.taken(t, rig, seq), bus.RelayReplyDone)
			if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
				t.Fatalf("%s after the answer, with a store that takes no write, the message at %d is still not acknowledged", answerSoon, seq)
			}
			rig.awaitFailed(t, 1)
			if delivered := rig.consumer(t).Delivered.Consumer; delivered != 1 {
				t.Errorf("the server delivered %d times, want once", delivered)
			}
			path.ended(t, rig)
			rig.requireConsumerKept(t)
		})
	}
}

func TestAReceiptGoesOutBeforeTheWriteOfTheAnswerEnds(t *testing.T) {
	t.Parallel()
	for _, path := range answerPaths[2:] {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newToldRig(t, answerSettings{})
			frame := path.handOver(t, rig)
			writing := make(chan struct{})
			finish := sync.OnceFunc(func() { close(writing) })
			t.Cleanup(finish)
			rig.probe.set(func() {
				rig.probe.beforeSend = func(_, key string) error {
					if key == rig.sessionID {
						<-writing
					}
					return nil
				}
			})
			rig.standIn.reply(frame, bus.RelayReplyDone)
			if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return len(reportsOn(t, rig.harness.client, receiptReports)) > 0 }) {
				t.Fatalf("%s after the answer, with its write not ended, the daemon has no receipt", answerSoon)
			}
			if pending := rig.consumer(t).NumAckPending; pending != 1 {
				t.Errorf("before the first answer's write has ended, %d messages are unacknowledged, want the answered one", pending)
			}
			finish()
			rig.awaitAnsweredByTheListener(t, frame.seq)
			path.ended(t, rig)
			rig.requireConsumerKept(t)
			rig.requireLaterLossTold(t)
		})
	}
}

func TestAHeldAcknowledgementNeedsNoWriteOnceAnotherAnswerRemovedTheMark(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{repeatWait: answerRepeatWait})
	first := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(first, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	second := answerPaths[0].handOver(t, rig)
	rig.standIn.reply(second, bus.RelayReplyDone)
	rig.awaitAnsweredByTheListener(t, second.seq)
	want := []string{fmt.Sprintf("message %d as delivery 2", second.seq), fmt.Sprintf("message %d as delivery 3", first.seq)}
	if got := rig.acknowledged(t); !slices.Equal(got, want) {
		t.Errorf("the listener acknowledged %q, want %q", got, want)
	}
	if writes := rig.stored(t); writes != 1 {
		t.Errorf("the session's record was written %d times, want once, at the second answer", writes)
	}
	rig.requireConsumerKept(t)
	rig.requireLaterLossTold(t)
}

func TestAHeldAcknowledgementWhoseMessageExpiredLeavesItsPlace(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	first := answerPaths[0].handOver(t, rig)
	rig.failWrites(2)
	rig.standIn.reply(first, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	rig.expire(t, first.seq)
	rig.fake.Advance(2 * bus.SessionConsumerAckWait)
	second := answerPaths[0].handOver(t, rig)
	rig.standIn.reply(second, bus.RelayReplyDone)
	rig.requireHeld(t, 1, second.seq)
	rig.stopListener(t)
	rig.awaitAnsweredByTheListener(t, second.seq)
	if rig.marked(t) {
		t.Error("after the write that landed the record still says that the session was told")
	}
}

func TestTheFirstAnswerAfterANewNoticeWaitsBesideAnEarlierOneThatNeedsNoWrite(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	first := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(first, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	second := answerPaths[0].handOver(t, rig)
	rig.standIn.reply(second, bus.RelayReplyDone)
	rig.requireHeld(t, 1, first.seq)
	rig.markTold(t)
	rig.failWrites(1)
	third := answerPaths[0].handOver(t, rig)
	rig.standIn.reply(third, bus.RelayReplyDone)
	rig.requireHeld(t, 2, third.seq)
	rig.stopListener(t)
	rig.awaitAnsweredByTheListener(t, third.seq)
	if rig.marked(t) {
		t.Error("after the write that landed the record still says that the session was told")
	}
}

func TestARelayThatStartsAgainAnswersTheMessageWhoseAcknowledgementIsHeld(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	if answer := expiryAnswerOf(t, rig.send(t, rig.registration(t, expiryReturn{epoch: "epoch-2", confirms: true}))); answer.gap {
		t.Fatalf("UNKNOWN: the registration that starts the relay again tells a gap: %s", answer.raw)
	}
	rig.awaitAnsweredByTheListener(t, frame.seq)
	rig.requireConsumerKept(t)
	rig.requireLaterLossTold(t)
}

func TestAListenerThatStopsTriesTheHeldWriteOnceMore(t *testing.T) {
	t.Parallel()
	settings := answerSettings{}
	rig := newToldRig(t, settings)
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	rig.stopListener(t)
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
		t.Fatalf("%s after the listener's stop the answered message at %d is still not acknowledged", answerSoon, frame.seq)
	}
	next := rig.startListener(t, settings)
	next.noneThroughMarker(t, rig.standIn, rig.sessionID)
	next.requireConsumerKept(t)
	next.requireLaterLossTold(t)
}

func TestAMessageThatACrashedListenerNeverHandedOverComesOnce(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	rig.relays.setOwned(false)
	rig.stopListener(t)
	seq := rig.store(t, rig.inbox())
	ctx := testwait.Context(t)
	crashed, err := rig.consumers.Pull(ctx, rig.sessionID, fixedConsumerName(t, rig.sessionID))
	if err != nil {
		t.Fatalf("pull the consumer of %s as the listener that crashes: %v", rig.sessionID, err)
	}
	taken, err := crashed.Next(ctx)
	if err != nil || taken.StreamSeq != seq {
		t.Fatalf("UNKNOWN: the listener that crashes took the message at %d, want %d: %v", taken.StreamSeq, seq, err)
	}
	crashed.Stop()

	next := rig.startListener(t, answerSettings{})
	frame := rig.standIn.collect(t, 1, answerSoon)[0]
	if frame.seq != seq {
		t.Fatalf("the listener that started sent the message at %d, want the one at %d", frame.seq, seq)
	}
	rig.standIn.reply(frame, bus.RelayReplyDone)
	next.noneThroughMarker(t, rig.standIn, rig.sessionID)
	next.requireConsumerKept(t)
}
