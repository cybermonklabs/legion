//go:build testhooks

package main

import (
	"cmp"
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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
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
	return newAnswerRig(t, settings).told(t, settings)
}

func (rig *answerRig) told(t *testing.T, settings answerSettings) *answerRig {
	t.Helper()
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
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
	streamID := r.streamID(t)
	position, err := r.consumers.Position(testwait.Context(t), streamID, r.sessionID)
	if err != nil || position.Consumer < through || position.FloorConsumer >= through {
		t.Fatalf("UNKNOWN: the server counts %d deliveries with its floor at %d (%v), want %d of them and a floor that covers fewer", position.Consumer, position.FloorConsumer, err, through)
	}
	relay := r.relays.expiryRelay(r.sessionID, streamID)
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	if proof := (session.ExpiryAnswer{Position: position, Relay: relay}).Prove(relay, 0, time.Time{}); relay == nil || proof.Through < position.Stream {
		t.Errorf("with %d deliveries answered the proof ends at %d, want it through the last one at %d: the relay counts a hole among them", through, proof.Through, position.Stream)
	}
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

func (r *answerRig) holdWrite(t *testing.T) (begun <-chan struct{}, finish func()) {
	t.Helper()
	return holdRecordWrite(t, r.probe, r.sessionID)
}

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

const heldAnswerLine = "session relay holds the acknowledgement of an answered message until the session's record takes the answer; the listener answers the message itself when it comes again"

func (r *answerRig) holds(seq uint64) bool {
	return len(linesIn(r.harness.logs.String(), heldAnswerLine, map[string]any{"session_id": r.sessionID, "stream_seq": float64(seq)})) > 0
}

func (r *answerRig) awaitHeld(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the listener to hold the acknowledgement of the message at %d", seq), func() bool { return r.holds(seq) })
}

func (r *answerRig) answerIntoHold(t *testing.T, frame relayedFrame) {
	t.Helper()
	r.standIn.reply(frame, bus.RelayReplyDone)
	r.awaitFailed(t, 1)
	r.requireHeld(t, 1, frame.seq)
}

func (r *answerRig) requireHeld(t *testing.T, unacknowledged int, last uint64) {
	t.Helper()
	held := func() bool { return r.holds(last) && r.consumer(t).NumAckPending == unacknowledged }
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

// stored returns what the session's record holds of its expired mail after each write since the rig listens that took the
// mark of a notice away. The judgement beside the relay's start writes the record too, and leaves the mark.
func (r *answerRig) stored(t *testing.T) []string {
	t.Helper()
	subjects, bodies := r.seen(t)
	var writes []string
	for i, subject := range subjects {
		if subject != "$KV."+bus.KnownSessionBucket+"."+r.sessionID {
			continue
		}
		var record session.KnownSession
		if err := json.Unmarshal(bodies[i], &record); err != nil {
			t.Fatalf("decode a write of the session's record: %v", err)
		}
		if !record.Expiry.Told {
			writes = append(writes, string(mustJSON(t, record.Expiry)))
		}
	}
	return writes
}

// requireLaterLossTold lets a further message expire unread, beside those of unread that the session never answered. The
// notice names the oldest of them.
func (r *answerRig) requireLaterLossTold(t *testing.T, unread ...uint64) {
	t.Helper()
	r.relays.clearOwned(nil)
	lost := r.store(t, r.inbox())
	r.pass(t, walkedAge+time.Hour)
	r.ageOut(t, lost)
	r.requireLoss(t, "after a message expired unread behind the session's answer", expiryReturn{}, slices.Min(append(unread, lost)))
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
	next.relays.setOwned(endlessTerm())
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
	rig.awaitStartJudged(t)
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
	backoff := expireReceiptWaitIntoPause(t, rig.fake, relayPauseFirst)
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
			if tries := rig.failed.Load(); tries != 2 {
				t.Errorf("the answer's write was tried %d times by the end of the stop, want the first try and the stop's one", tries)
			}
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
	rig.awaitStartJudged(t)
	rig.failWrites(1)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	rig.awaitAnsweredByTheListener(t, seq)
	if got, want := rig.acknowledged(t), []string{fmt.Sprintf("message %d as delivery 2", seq)}; !slices.Equal(got, want) {
		t.Errorf("the listener acknowledged %q, want %q", got, want)
	}
	if writes := rig.stored(t); len(writes) != 1 {
		t.Errorf("the session's record was written %d times, want once, at the repeat:\n%s", len(writes), strings.Join(writes, "\n"))
	}
	if delivered := rig.consumer(t).Delivered.Consumer; delivered != 2 {
		t.Errorf("the server delivered %d times, want the message and its one repeat", delivered)
	}
	rig.requireConsumerKept(t)
	rig.requireLaterLossTold(t)
}

func TestARepeatWhoseWriteFailsAgainLeavesNoHoleInTheDeliveries(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{repeatWait: answerRepeatWait})
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(math.MaxInt64)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitFailed(t, 2)
	rig.requireNoHole(t, 2)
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
	testwait.Until(t, "the write of each answer and of each repeat to fail", func() (int, bool) {
		unsaved := len(linesIn(rig.harness.logs.String(), unsavedAnswerLine, map[string]any{"session_id": rig.sessionID}))
		return unsaved, unsaved >= len(stored)+repeats
	})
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
			frame := path.taken(t, rig, seq)
			rig.failWrites(math.MaxInt64)
			rig.standIn.reply(frame, bus.RelayReplyDone)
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

func TestAnAnswerToAMessageShownAgainIsRecordedBeforeItsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newAnswerRig(t, answerSettings{})
	seq := inboxMail(t, rig)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before the session reads it", seq)
	rig.listen(t, answerSettings{})
	answerPaths[0].taken(t, rig, seq)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, rig.sessionID)
	rig.comeBack(t, expiryReturn{epoch: "epoch-2"})
	again := answerPaths[0].taken(t, rig, seq)
	rig.failWrites(1)
	rig.answerIntoHold(t, again)
	rig.comeBack(t, expiryReturn{epoch: "epoch-3"})
	rig.awaitAnsweredByTheListener(t, seq)
	rig.ageOut(t, seq)
	rig.requireNoLoss(t, "after the session answered the message that was shown again", expiryReturn{epoch: "epoch-3"})
}

func newOldMailRig(t *testing.T, settings answerSettings, messages int) (*answerRig, *testnats.Proxy, []uint64) {
	t.Helper()
	url := expiryURL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig := answerRigOn(t, relay, settings, expiryRigOn)
	rig.join(t, expirySession)
	stored := make([]uint64, messages)
	for i := range stored {
		stored[i] = rig.store(t, rig.inbox())
	}
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before the session reads it", stored[0])
	rig.setClock(time.Now().Add(walkedAge))
	return rig, proxy, stored
}

func (r *answerRig) requireAcknowledgedSoon(t *testing.T, seq uint64) {
	t.Helper()
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return r.consumer(t).AckFloor.Stream >= seq }) {
		t.Fatalf("%s after the answer, while the server does not say where the consumer stands, the message at %d is still not acknowledged", answerSoon, seq)
	}
}

func TestAnAnswerIsWrittenAndAcknowledgedBeforeTheServerSaysWhereTheConsumerStands(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before func(t *testing.T, rig *answerRig)
	}{
		{"the last answer to old mail", func(*testing.T, *answerRig) {}},
		{"which is the first after a notice too", func(t *testing.T, rig *answerRig) { rig.markTold(t) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, proxy, stored := newOldMailRig(t, answerSettings{}, 1)
			row.before(t, rig)
			rig.listen(t, answerSettings{})
			frame := firstFrame(t, rig)
			position := proxy.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
			t.Cleanup(position.Release)
			rig.standIn.reply(frame, bus.RelayReplyDone)
			rig.requireAcknowledgedSoon(t, stored[0])
			if expiry := rig.readExpiry(t, rig.sessionID); len(expiry.Owed) > 0 || expiry.Told {
				t.Errorf("with the answer acknowledged the record still owes %v, and says that the session was told: %t", expirySequences(expiry.Owed), expiry.Told)
			}
			testwait.Receive(t, "the listener to ask where the consumer stands, after the last answer to old mail", position.Held())
		})
	}
}

func TestTheServerIsAskedWhereAConsumerStandsOnceAtATime(t *testing.T) {
	t.Parallel()
	rig, proxy, stored := newOldMailRig(t, answerSettings{places: 1}, 3)
	rig.listen(t, answerSettings{})
	subject := causeInfoSubject(fixedConsumerName(t, rig.sessionID))
	var first *testnats.Withheld
	for i, seq := range stored {
		frame := firstFrame(t, rig)
		if i == 0 {
			first = proxy.Withhold(subject, "")
			t.Cleanup(first.Release)
		}
		rig.standIn.reply(frame, bus.RelayReplyDone)
		rig.requireAcknowledgedSoon(t, seq)
		testwait.Receive(t, "the listener to ask where the consumer stands", first.Held())
	}
	if asked := first.Requests(); asked != 1 {
		t.Errorf("while the server had not answered, the listener asked %d times where the consumer stands, want once", asked)
	}
	second := proxy.Withhold(subject, "")
	t.Cleanup(second.Release)
	first.Release()
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return second.Requests() > 0 }) {
		t.Fatalf("%s after the server's answer the listener has not asked once more, for the answers since its question", answerSoon)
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

func TestARegistrationWaitsForNoWriteOfAProbesAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path     answerPath
		receipts int
	}{{answerPaths[1], 0}, {answerPaths[3], 1}} {
		for _, epoch := range []string{"epoch-1", "epoch-2"} {
			t.Run(row.path.name+", "+epoch, func(t *testing.T) {
				t.Parallel()
				rig := newToldRig(t, answerSettings{})
				frame := row.path.handOver(t, rig)
				var run *relayRun
				withHeldRelayFrame(t, rig.relayRig, frame, func(held *relayFrame) { run = held.run })
				begun, finish := rig.holdWrite(t)
				rig.standIn.reply(frame, bus.RelayReplyDone)
				testwait.Receive(t, "the write of the answer to begin", begun)
				testwait.Eventually(t, "the relay to take the answer to its probe and send the receipt that it owes", func() bool {
					rig.relays.framesMu.Lock()
					taken := run.probe == nil
					rig.relays.framesMu.Unlock()
					return taken && len(reportsOn(t, rig.harness.client, receiptReports)) == row.receipts
				})

				answered := make(chan *httptest.ResponseRecorder, 1)
				registration := rig.registration(t, expiryReturn{epoch: epoch, confirms: true})
				go func() { answered <- rig.send(t, registration) }()
				status := 0
				if !testwait.Holds(answerSoon, testwait.Poll, func() bool {
					select {
					case recorder := <-answered:
						status = recorder.Code
						return true
					default:
						return false
					}
				}) || status != http.StatusOK {
					t.Fatalf("with the write of the probe's answer not ended, the session's registration has the status %d after up to %s, want 200", status, answerSoon)
				}
				if epoch != "epoch-1" {
					testwait.Eventually(t, "the relay that sent the probe to end", run.ended)
				}
				if floor := rig.consumer(t).AckFloor.Stream; floor >= frame.seq {
					t.Errorf("before the first answer's write has ended the consumer's floor is %d, want it before the answered message at %d", floor, frame.seq)
				}
				finish()
				rig.awaitAnsweredByTheListener(t, frame.seq)
				row.path.ended(t, rig)
				rig.requireConsumerKept(t)
				rig.requireLaterLossTold(t)
			})
		}
	}
}

func TestAReceiptIsTriedAgainWhereItsFirstAnswerIsRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path  answerPath
		delay func(t *testing.T, rig *answerRig)
	}{
		{answerPaths[2], nothingMore},
		{answerPaths[3], func(t *testing.T, rig *answerRig) {
			t.Helper()
			retryAt := rig.fake.Now().Add(relayNakDelay)
			rig.fake.AwaitArmedAt(t, "the failed receipt's retry delay", retryAt)
			rig.fake.Set(retryAt)
		}},
	} {
		t.Run(row.path.name, func(t *testing.T) {
			t.Parallel()
			rig := newAnswerRig(t, answerSettings{})
			var calls atomic.Int32
			rig.relays.cfg.publishDeadLetter = countingPublish(&calls, 1)(rig.relays.cfg.publishDeadLetter)
			rig.told(t, answerSettings{})
			frame := row.path.handOver(t, rig)
			rig.standIn.reply(frame, bus.RelayReplyDone)
			row.delay(t, rig)
			again := rig.standIn.collect(t, 1, answerSoon)[0]
			if again.seq != frame.seq {
				t.Fatalf("after its receipt could not be stored the session was sent the message at %d, want the one at %d again", again.seq, frame.seq)
			}
			rig.standIn.reply(again, bus.RelayReplyDone)
			rig.awaitAnsweredByTheListener(t, frame.seq)
			requireTheReceipt(t, rig)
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
	rig.awaitHeld(t, first.seq)
	second := answerPaths[0].handOver(t, rig)
	rig.standIn.reply(second, bus.RelayReplyDone)
	rig.awaitAnsweredByTheListener(t, second.seq)
	want := []string{fmt.Sprintf("message %d as delivery 2", second.seq), fmt.Sprintf("message %d as delivery 3", first.seq)}
	if got := rig.acknowledged(t); !slices.Equal(got, want) {
		t.Errorf("the listener acknowledged %q, want %q", got, want)
	}
	if writes := rig.stored(t); len(writes) != 1 {
		t.Errorf("the session's record was written %d times, want once, at the second answer:\n%s", len(writes), strings.Join(writes, "\n"))
	}
	rig.requireConsumerKept(t)
	rig.requireLaterLossTold(t)
}

func TestAHeldAcknowledgementWhoseMessageExpiredLeavesItsPlace(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	first := answerPaths[0].handOver(t, rig)
	rig.failWrites(2)
	rig.answerIntoHold(t, first)
	rig.ageOut(t, first.seq)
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
	rig.answerIntoHold(t, first)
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
	rig.answerIntoHold(t, frame)
	if answer := expiryAnswerOf(t, rig.send(t, rig.registration(t, expiryReturn{epoch: "epoch-2", confirms: true}))); answer.gap {
		t.Fatalf("UNKNOWN: the registration that starts the relay again tells a gap: %s", answer.raw)
	}
	rig.awaitAnsweredByTheListener(t, frame.seq)
	rig.requireConsumerKept(t)
	rig.requireLaterLossTold(t)
}

func TestARelayThatStartsAgainDuringTheWriteOfAnAnswerShowsTheMessageNoMore(t *testing.T) {
	t.Parallel()
	for _, path := range []answerPath{answerPaths[0], answerPaths[2]} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newToldRig(t, answerSettings{})
			frame := path.handOver(t, rig)
			begun, finish := rig.holdWrite(t)
			rig.standIn.reply(frame, bus.RelayReplyDone)
			testwait.Receive(t, "the write of the answer to begin", begun)
			if answer := expiryAnswerOf(t, rig.send(t, rig.registration(t, expiryReturn{epoch: "epoch-2", confirms: true}))); answer.gap {
				t.Fatalf("UNKNOWN: the registration that starts the relay again tells a gap: %s", answer.raw)
			}
			testwait.Eventually(t, "the server to send the answered message to the relay again", func() bool { return rig.consumer(t).Delivered.Consumer > 1 })
			unread := rig.noneThroughMarker(t, rig.standIn, rig.sessionID)
			if floor := rig.consumer(t).AckFloor.Stream; floor >= frame.seq {
				t.Errorf("before the answer's write has ended the consumer's floor is %d, want it before the answered message at %d", floor, frame.seq)
			}
			finish()
			awaitAckState(t, rig.consumers, rig.sessionID, 1, frame.seq)
			path.ended(t, rig)
			rig.requireConsumerKept(t)
			rig.requireLaterLossTold(t, unread.seq)
		})
	}
}

// A completion counts when the session answers, also where the relay holds the acknowledgement until
// the session's record takes the answer. The relay's record keeps the message as unacknowledged for
// as long, and the repeat that the listener then answers itself counts nothing. Controls: a relay that
// notes the held acknowledgement as sent, and one that does not note it once it goes out with the
// repeat, each fail on that record.
func TestAHeldAcknowledgementCountsOneCompletionAndIsNotedWhenItGoesOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		settings answerSettings
		again    func(*testing.T, *answerRig)
	}{
		{"the server sends the message again", answerSettings{repeatWait: answerRepeatWait}, func(*testing.T, *answerRig) {}},
		{"the relay starts again", answerSettings{}, func(t *testing.T, rig *answerRig) {
			rig.send(t, rig.registration(t, expiryReturn{epoch: "epoch-2", confirms: true}))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := expiryRelay(t)
			met := countOutcomes(relay)
			rig := answerRigOn(t, relay, row.settings, expiryRigOn)
			rig.join(t, expirySession)
			rig.told(t, row.settings)
			frame := answerPaths[0].handOver(t, rig)
			counts := outcomeCounts{}
			for _, outcome := range []string{outcomeSent, outcomeReceived, outcomeDone, outcomeRedelivered, outcomeNak} {
				counts[outcomeSeries(outcome)] = seriesValue(t, met, outcomeSeries(outcome))
			}
			key := relayIdentityKey{streamID: rig.streamID(t), seq: frame.seq}
			unacknowledged := func() bool {
				rig.relays.framesMu.Lock()
				defer rig.relays.framesMu.Unlock()
				for record := range rig.relays.records {
					if identity := record.identities[key]; identity != nil && record.sessionID == rig.sessionID {
						return !identity.phase.acknowledged()
					}
				}
				return false
			}
			rig.failWrites(1)
			rig.standIn.reply(frame, bus.RelayReplyDone)
			rig.awaitFailed(t, 1)
			rig.requireHeld(t, 1, frame.seq)
			counts[outcomeSeries(outcomeDone)]++
			requireCounts(t, met, counts)
			if !unacknowledged() {
				t.Fatalf("the relay's record says that the message at %d was acknowledged while its acknowledgement is held", frame.seq)
			}
			row.again(t, rig)
			rig.awaitAnsweredByTheListener(t, frame.seq)
			testwait.Eventually(t, fmt.Sprintf("the relay's record to note the acknowledgement of the message at %d", frame.seq), func() bool { return !unacknowledged() })
			requireCounts(t, met, counts)
		})
	}
}

func TestAListenerThatStopsTriesTheHeldWriteOnceMore(t *testing.T) {
	t.Parallel()
	settings := answerSettings{}
	rig := newToldRig(t, settings)
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.answerIntoHold(t, frame)
	rig.stopListener(t)
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
		t.Fatalf("%s after the listener's stop the answered message at %d is still not acknowledged", answerSoon, frame.seq)
	}
	next := rig.startListener(t, settings)
	// An answer to the marker would clear the mark that the held write has to clear.
	unread := next.noneThroughMarker(t, rig.standIn, rig.sessionID)
	next.requireConsumerKept(t)
	next.requireLaterLossTold(t, unread.seq)
}

// A stop that overtakes the write of a session's answer still settles that answer, on each path: the
// write fails late in the stop, past the time for the relays' hand-overs, the stop tries it once
// more, and the message is acknowledged. So the next listener does not send it again. Control: a
// probe's answer that the stop leaves unsettled is tried once and comes again.
func TestAStopTriesTheWriteItOvertookOnceMoreOnEachPath(t *testing.T) {
	t.Parallel()
	for _, path := range answerPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			settings := answerSettings{}
			rig := newToldRig(t, settings)
			frame := path.handOver(t, rig)
			var tries atomic.Int32
			rig.probe.set(func() {
				rig.probe.beforeSend = func(_, key string) error {
					if key != rig.sessionID || tries.Add(1) > 1 {
						return nil
					}
					<-rig.relays.ctx.Done()
					rig.fake.Advance(2 * bus.SessionPullDrainWait)
					return errAnswerNotStored
				}
			})
			rig.standIn.reply(frame, bus.RelayReplyDone)
			testwait.Eventually(t, "the answer's write to begin", func() bool { return tries.Load() == 1 })
			rig.stopListener(t)
			if got := tries.Load(); got != 2 {
				t.Errorf("the answer's write was tried %d times by the end of the stop, want the one it overtook and one more", got)
			}
			if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
				t.Errorf("%s after the listener's stop the answered message at %d is still not acknowledged", answerSoon, frame.seq)
			}
			path.ended(t, rig)
			next := rig.startListener(t, settings)
			unread := next.noneThroughMarker(t, rig.standIn, rig.sessionID)
			next.requireConsumerKept(t)
			next.requireLaterLossTold(t, unread.seq)
		})
	}
}

// A role message that a probe sent again owes its receipt before its acknowledgement, at a stop too,
// and the write of its answer has failed once. The stop comes while the receipt goes out, or before
// the settlement has claimed it, when the relay ends and its record forgets the message. A receipt
// that cannot be stored leaves the message, and the write, to the next listener. Controls: a receipt
// that the stop cuts off comes again, one claimed after the relay's end is never sent, and a message
// acknowledged without its receipt does not come again.
func TestAStopSettlesAProbesRoleReceiptBeforeItsAcknowledgement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                     string
		waits, stored, handsBack bool
	}{
		{"the stop comes while the receipt goes out", false, true, false},
		{"the stop comes before the receipt is claimed", true, true, false},
		{"the receipt cannot be stored", false, false, false},
		{"the receipt outlasts the wait before the lease release", false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := answerSettings{}
			rig := newToldRig(t, settings)
			rig.relays.nakDelay = 20 * time.Millisecond
			released := make(chan struct{})
			path := answerPaths[3]
			frame := path.handOver(t, rig)
			rig.failWrites(1)
			publish := rig.relays.cfg.publishDeadLetter
			sending := make(chan struct{})
			begun := sync.OnceFunc(func() { close(sending) })
			rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
				begun()
				<-rig.relays.ctx.Done()
				rig.fake.Advance(2 * bus.SessionPullDrainWait)
				if !rig.relays.runs.wait(testwait.Context(t)) {
					t.Error("the relay's run waits for the receipt past the time for its hand-over")
				}
				if row.handsBack {
					select {
					case <-released:
					case <-ctx.Done():
					}
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !row.stored {
					return errAnswerNotStored
				}
				return publish(ctx, subject, item, msgID)
			}
			locks := &rig.deps.consumers.locks
			unlock := func() {}
			if row.waits {
				unlock = locks.lock(rig.sessionID)
			}
			rig.standIn.reply(frame, bus.RelayReplyDone)
			if row.waits {
				awaitLockUsers(t, locks, rig.sessionID, 2)
			} else {
				testwait.Receive(t, "the receipt's publish to begin", sending)
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				ctx := testwait.Context(t)
				if row.handsBack {
					rig.relays.waitCleanStopWrites(ctx, handBackRelayWritesWait)
				}
				close(released)
				rig.relays.stop(ctx)
			}()
			testwait.Receive(t, "the stop to begin", rig.relays.ctx.Done())
			if !rig.relays.runs.wait(testwait.Context(t)) {
				t.Fatal("UNKNOWN: the relay's run did not end")
			}
			unlock()
			testwait.Receive(t, "the listener's relays to stop", stopped)
			if row.stored {
				if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
					t.Errorf("%s after the listener's stop the answered message at %d is still not acknowledged", answerSoon, frame.seq)
				}
				path.ended(t, rig)
				next := rig.startListener(t, settings)
				unread := next.noneThroughMarker(t, rig.standIn, rig.sessionID)
				next.requireConsumerKept(t)
				next.requireLaterLossTold(t, unread.seq)
				return
			}
			if got := rig.acknowledged(t); len(got) != 0 {
				t.Errorf("the listener acknowledged %v without the receipt that it owes", got)
			}
			if !rig.marked(t) {
				t.Error("the stop wrote the answer whose receipt it could not store")
			}
			next := rig.startListener(t, settings)
			again := rig.standIn.collect(t, 1, answerSoon)[0]
			if again.seq != frame.seq {
				t.Fatalf("the next listener sent the host the message at %d, want the one at %d again", again.seq, frame.seq)
			}
			rig.standIn.reply(again, bus.RelayReplyDone)
			next.awaitAnsweredByTheListener(t, frame.seq)
			path.ended(t, next)
			next.requireConsumerKept(t)
			next.requireLaterLossTold(t)
		})
	}
}

// The stop tries a held answer's write at once, beside whatever else is still out, such as another
// message's role receipt. Control: a stop that waits for that first tries it only afterwards.
func TestAStopTriesAHeldWriteAtOnceBesideOtherWork(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.requireHeld(t, 1, frame.seq)
	rig.relays.lines.Add()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.relays.stop(testwait.Context(t))
	}()
	testwait.Eventually(t, "the held message to be acknowledged while other work is still out", func() bool { return rig.consumer(t).NumAckPending == 0 })
	select {
	case <-stopped:
		t.Error("UNKNOWN: the stop ended while other work was out")
	default:
	}
	rig.relays.lines.Done()
	testwait.Receive(t, "the listener's relays to stop", stopped)
}

// The one more try belongs to the stop. An answer whose write fails only after the stop's time has
// run out is held and not tried again. Control: a permission that outlives the stop tries it again.
func TestAListenerWhoseStopHasEndedTriesNoHeldWriteAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		after func(lateHandBack, fail func())
	}{
		{"the write fails", func(_, fail func()) { fail() }},
		{"a late hand-back, then the write fails", func(lateHandBack, fail func()) { lateHandBack(); fail() }},
		{"the write fails, then a late hand-back", func(lateHandBack, fail func()) { fail(); lateHandBack() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newToldRig(t, answerSettings{})
			frame := answerPaths[0].handOver(t, rig)
			fails := make(chan struct{})
			var tries atomic.Int32
			rig.probe.set(func() {
				rig.probe.beforeSend = func(_, key string) error {
					if key != rig.sessionID {
						return nil
					}
					if tries.Add(1) == 1 {
						<-fails
					}
					return errAnswerNotStored
				}
			})
			rig.standIn.reply(frame, bus.RelayReplyDone)
			testwait.Eventually(t, "the answer's write to begin", func() bool { return tries.Load() == 1 })
			stop, end := context.WithTimeout(context.Background(), time.Second)
			defer end()
			testwait.Returns(t, "the listener's relays to stop with the write under way", func() { rig.relays.stop(stop) })
			if stop.Err() == nil {
				t.Fatal("UNKNOWN: the stop ended before its time with the answer's write under way")
			}
			row.after(func() { rig.relays.waitCleanStopWrites(stop, handBackRelayWritesWait) }, func() {
				close(fails)
				rig.requireHeld(t, 1, frame.seq)
			})
			if !rig.relays.lines.wait(testwait.Context(t)) {
				t.Fatal("UNKNOWN: the acknowledgements under way did not end")
			}
			if got := tries.Load(); got != 1 {
				t.Errorf("the answer's write was tried %d times, want the one that failed after the stop had ended", got)
			}
		})
	}
}

func TestAMessageThatACrashedListenerNeverHandedOverComesOnce(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	rig.relays.clearOwned(nil)
	rig.stopListener(t)
	seq := rig.store(t, rig.inbox())
	ctx := testwait.Context(t)
	crashed, err := rig.consumers.Pull(ctx, rig.sessionID, fixedConsumerName(t, rig.sessionID), nil)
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

func TestAStopKeepsItsAnsweredMailWhenTheRelayEndsDuringThePositionRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(t *testing.T, rig *answerRig, proxy *testnats.Proxy) (reached <-chan struct{}, release func())
	}{
		{"while the server has not said where the consumer stands", func(t *testing.T, rig *answerRig, proxy *testnats.Proxy) (<-chan struct{}, func()) {
			position := proxy.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
			t.Cleanup(position.Release)
			return position.Held(), func() {
				if asked := position.Requests(); asked != 1 {
					t.Fatalf("UNKNOWN: the server was asked %d times where the consumer stands, want the stop's question alone", asked)
				}
				position.Release()
			}
		}},
		{"before the server is asked", func(t *testing.T, rig *answerRig, _ *testnats.Proxy) (<-chan struct{}, func()) {
			deletion := newCausePause(t, rig.sessionID)
			rig.deps.consumers.beforeConsumerDelete = deletion.hold
			return deletion.reached, deletion.release
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, proxy, stored := newOldMailRig(t, answerSettings{}, 2)
			settled, lost := stored[0], stored[1]
			streamID := rig.streamID(t)
			ending := newCausePause(t, rig.sessionID)
			rig.relays.handOverBegins = func(sessionID string, reason relayCancelReason) {
				if reason == relayCancelSessionGone {
					ending.hold(sessionID)
				}
			}
			rig.listen(t, answerSettings{answer: answerReceived})
			first := rig.standIn.receive(t, 2)[0]
			if first.seq != settled {
				t.Fatalf("UNKNOWN: the host was sent the message at %d first, want the one at %d", first.seq, settled)
			}
			rig.awaitStartJudged(t)
			rig.failWrites(1)
			rig.standIn.reply(first, bus.RelayReplyDone)
			rig.awaitFailed(t, 1)
			awaitAckState(t, rig.consumers, rig.sessionID, 1, settled)
			rig.requireOwed(t, "UNKNOWN: after an answer whose write failed", settled)

			reached, release := row.hold(t, rig, proxy)
			rig.deregisterWithoutWaiting(t, rig.sessionID, "")
			testwait.Receive(t, "the stopped session's relay to begin its hand-over", ending.reached)
			testwait.Receive(t, "the stop to reach the point where it is held", reached)
			if rig.relays.expiryRelay(rig.sessionID, streamID) == nil {
				t.Fatal("UNKNOWN: the relay had ended before the stop was held")
			}
			ending.release()
			testwait.Eventually(t, "the relay to end", func() bool { return rig.relays.expiryRelay(rig.sessionID, streamID) == nil })
			release()
			awaitConsumerDeletes(t, rig.deps.consumers, "the stopped session's record is read")
			rig.awaitNoConsumer(t, rig.sessionID)
			t.Logf("after the stop the record owes %v; the message at %d was answered and the one at %d was not", expirySequences(rig.readExpiry(t, rig.sessionID).Owed), settled, lost)
			rig.ageOut(t, lost)
			rig.requireLoss(t, "after the second message is lost", expiryReturn{}, lost)
		})
	}
}

// writesTogether lets the writes of one record go only once as many have come as answers still have to be written, so that
// each round lands one of them and the others meet a conflict. Where they come one at a time it lets them all go.
type writesTogether struct {
	mu    sync.Mutex
	want  int
	come  int
	round chan struct{}
	apart bool
}

func (w *writesTogether) wait() {
	w.mu.Lock()
	if w.apart || w.want <= 1 {
		w.mu.Unlock()
		return
	}
	round := w.round
	if w.come++; w.come == w.want {
		w.want, w.come, w.round = w.want-1, 0, make(chan struct{})
		close(round)
	}
	w.mu.Unlock()
	if _, together := testwait.Within(round, 500*time.Millisecond); !together {
		w.mu.Lock()
		w.apart = true
		w.mu.Unlock()
	}
}

// A record owes one message for each project whose mail waits. Each answer takes its own off, so the writes of answers that
// come together conflict. One message stays unanswered: the answer that leaves none waiting starts a judgement, and its
// write takes off every message answered so far, which ends the conflicts.
func TestAnswersThatComeTogetherAreEachWritten(t *testing.T) {
	t.Parallel()
	rig, frames := newOwedRig(t)
	rig.markTold(t)
	answered, waiting := frames[:len(frames)-1], frames[len(frames)-1]
	together := &writesTogether{want: len(answered), round: make(chan struct{})}
	rig.probe.set(func() {
		rig.probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				together.wait()
			}
			return nil
		}
	})
	for _, frame := range answered {
		rig.standIn.reply(frame, bus.RelayReplyDone)
	}
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 1 }) {
		t.Errorf("%s after the session answered %d of %d messages together, %d are not acknowledged, want 1", answerSoon, len(answered), len(frames), rig.consumer(t).NumAckPending)
	}
	if lines := linesIn(rig.harness.logs.String(), unsavedAnswerLine, nil); len(lines) != 0 {
		t.Errorf("the listener gave up the writes of %d answers of %d that came together, want none: %v", len(lines), len(answered), lines[0])
	}
	if owed := expirySequences(rig.readExpiry(t, rig.sessionID).Owed); !slices.Equal(owed, []uint64{waiting.seq}) {
		t.Errorf("after the session answered each message but the one at %d the record owes %v", waiting.seq, owed)
	}
}

const writeComes = time.Second

type writesInTurn struct {
	came chan chan struct{}
	open chan struct{}
}

func (w *writesInTurn) hold() {
	write := make(chan struct{})
	w.came <- write
	select {
	case <-write:
	case <-w.open:
	}
}

func (w *writesInTurn) next(writes int) (held []chan struct{}) {
	for len(held) < writes {
		write, came := testwait.Within(w.came, writeComes)
		if !came {
			break
		}
		held = append(held, write)
	}
	return held
}

func (w *writesInTurn) letGo(held []chan struct{}) {
	for len(held) > 0 {
		var again []chan struct{}
		for _, write := range held {
			close(write)
			again = append(again, w.next(1)...)
		}
		held = again
	}
	close(w.open)
}

// The writes go one after another, so of those that are made side by side only the first of each round lands. The write of
// the last answer starts a judgement, which takes every answered message off the record, so it goes last. The listener
// that wrote the answers still knows them, so the session comes back to the next one.
func TestASessionThatAnsweredItsMailTogetherIsToldOfNoLossOnceItExpired(t *testing.T) {
	t.Parallel()
	rig, frames := newOwedRig(t)
	rig.markTold(t)
	newest := slices.MaxFunc(frames, func(a, b relayedFrame) int { return cmp.Compare(a.seq, b.seq) }).seq
	first, last := frames[:len(frames)-1], frames[len(frames)-1]
	turns := &writesInTurn{came: make(chan chan struct{}, 2*len(frames)), open: make(chan struct{})}
	rig.probe.set(func() {
		rig.probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				turns.hold()
			}
			return nil
		}
	})
	for _, frame := range first {
		rig.standIn.reply(frame, bus.RelayReplyDone)
	}
	held := turns.next(len(first))
	rig.standIn.reply(last, bus.RelayReplyDone)
	turns.letGo(append(held, turns.next(1)...))
	testwait.Eventually(t, "the listener to acknowledge each message that the session answered", func() bool {
		return rig.consumer(t).NumAckPending == 0
	})
	rig.awaitAnswersJudged(t)
	rig.stopListener(t)

	next := rig.nextListener(t)
	next.ageOut(t, newest)
	answer := next.comeBack(t, expiryReturn{confirms: true, resume: &newest})
	if !answer.gap && answer.key == nil {
		return
	}
	var named []session.ExpiryKey
	if answer.key != nil {
		named = next.reported(t, next.sessionID, *answer.key)
	}
	t.Fatalf("the session answered each of its %d messages before they expired, and at its return it is told that messages may be missing: the notice names %+v", len(frames), named)
}

func newOwedRig(t *testing.T) (*answerRig, []relayedFrame) {
	t.Helper()
	settings := answerSettings{places: answerPlaces, answer: answerReceived}
	rig := newAnswerRig(t, settings)
	stored := make([]uint64, answerPlaces)
	for i := range stored {
		stored[i] = rig.storeProjectMail(t, fmt.Sprintf("P%c", 'A'+i))
	}
	rig.pass(t, walkedAge)
	rig.listen(t, settings)
	frames := rig.standIn.receive(t, len(stored))
	rig.awaitStartJudged(t)
	if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
	}
	if owed := expirySequences(rig.readExpiry(t, rig.sessionID).Owed); !slices.Equal(owed, stored) {
		t.Fatalf("UNKNOWN: with an old message of each of %d projects waiting for its answer the record owes %v, want each of %v", len(stored), owed, stored)
	}
	return rig, frames
}

func TestAnswersThatWaitForASlowWriteAreEachWritten(t *testing.T) {
	t.Parallel()
	rig, frames := newOwedRig(t)
	slow, behind, streamID := frames[0], frames[1:len(frames)-1], rig.streamID(t)
	writing, taken := make(chan struct{}), make(chan struct{})
	begin, take := sync.OnceFunc(func() { close(writing) }), sync.OnceFunc(func() { close(taken) })
	t.Cleanup(take)
	rig.probe.set(func() {
		rig.probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				begin()
				<-taken
			}
			return nil
		}
	})
	rig.standIn.reply(slow, bus.RelayReplyDone)
	testwait.Receive(t, "the write of the first answer to begin", writing)
	for _, frame := range behind {
		rig.standIn.reply(frame, bus.RelayReplyDone)
	}
	testwait.Eventually(t, "the listener to have the answers behind it", func() bool {
		answered := rig.relays.answeredExpiry(rig.sessionID, streamID)
		return !slices.ContainsFunc(behind, func(frame relayedFrame) bool { return !answered(session.ExpiryCandidate{Sequence: frame.seq}) })
	})
	rig.fake.Advance(relayRestartCallBudget())
	take()
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 1 }) {
		t.Errorf("%s after the slow write ended, %d messages are not acknowledged, want 1", answerSoon, rig.consumer(t).NumAckPending)
	}
	owed := expirySequences(rig.readExpiry(t, rig.sessionID).Owed)
	for _, frame := range behind {
		if slices.Contains(owed, frame.seq) {
			t.Errorf("the session answered the message at %d while an earlier answer's write was slow, and with that acknowledged its record owes %v", frame.seq, owed)
		}
	}
}

func TestACleanStopWaitsForAnAnswerWriteBeforeReleasingTheLease(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	answered, writing, resume := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	released := make(chan bool, 1)
	receiver := receiverForStopWrites(t, rig.relayRig, func() {
		select {
		case <-answered:
			released <- true
		default:
			released <- false
		}
	})
	frame := answerPaths[0].handOver(t, rig)
	withHeldRelayFrame(t, rig.relayRig, frame, func(held *relayFrame) {
		held.acker = stopAnswerAcker{SessionAcker: held.acker, answered: sync.OnceFunc(func() { close(answered) })}
	})
	entered := sync.OnceFunc(func() { close(writing) })
	rig.probe.set(func() {
		rig.probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				entered()
				<-resume
			}
			return nil
		}
	})
	rig.standIn.reply(frame, bus.RelayReplyDone)
	testwait.Receive(t, "the answer to reach its blocked known-session writer", writing)
	stopped := startStopWrites(t, receiver)
	finishStopWriteBeforeRelease(t, rig.relays, released, finish)
	testwait.Receive(t, "the clean stop to finish after the recorded answer", stopped)
	rig.awaitAnsweredByTheListener(t, frame.seq)
	if rig.marked(t) {
		t.Fatal("the clean stop left the session marked as told after its recorded answer")
	}
}

func TestACleanStopRetriesAnAnswerWhoseFirstWriteFailsDuringTheStop(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	writing, resume := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	released := make(chan struct{}, 1)
	receiver := receiverForStopWrites(t, rig.relayRig, func() { released <- struct{}{} })
	frame := answerPaths[0].handOver(t, rig)
	var first atomic.Bool
	rig.probe.set(func() {
		rig.probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID && first.CompareAndSwap(false, true) {
				close(writing)
				<-resume
				return errAnswerNotStored
			}
			return nil
		}
	})
	rig.standIn.reply(frame, bus.RelayReplyDone)
	testwait.Receive(t, "the first answer write to block", writing)
	stopped := startStopWrites(t, receiver)
	testwait.Receive(t, "the lease release with the first answer write still blocked", released)
	testwait.Receive(t, "the bounded clean stop to return", stopped)
	if pending := rig.consumer(t).NumAckPending; pending != 1 {
		t.Fatalf("the blocked first answer left %d messages unacknowledged, want its one frame", pending)
	}
	handle, received := recordingHandler()
	standby := startReceiverRigOnHeldLeaseClock(t, rig.url, rig.relays.machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
	standby.awaitState(t, receiveActive, 5*time.Second)
	if status := standby.lease.Status(); status.How != leaseTakenReleased {
		t.Fatalf("the standby took the lease by %s, want a clean release", status.How)
	}
	publishDurable(t, standby.client, "after the hung answer")
	awaitReceivedPastHandBacks(t, received, "after the hung answer", 5*time.Second, "the standby while the first answer write is blocked")
	finish()
	rig.stopListener(t)
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
		t.Fatalf("%s after the clean stop the answered message at %d is still not acknowledged", answerSoon, frame.seq)
	}
	rig.awaitAnsweredByTheListener(t, frame.seq)
	if rig.marked(t) {
		t.Fatal("the clean stop left the session marked as told after retrying its first answer")
	}
	if want, got := []string{fmt.Sprintf("message %d as delivery 1", frame.seq)}, rig.acknowledged(t); !slices.Equal(got, want) {
		t.Fatalf("the server received acknowledgements %v, want %v", got, want)
	}
}

func TestACleanStopDoesNotDuplicateAHeldAnswerWhoseRetryIsInFlight(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{})
	released := make(chan struct{}, 1)
	receiver := receiverForStopWrites(t, rig.relayRig, func() { released <- struct{}{} })
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	if !rig.relays.lines.wait(testwait.Context(t)) {
		t.Fatal("the failed first answer write did not finish")
	}
	writing, resume := make(chan struct{}), make(chan struct{})
	entered := sync.OnceFunc(func() { close(writing) })
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	rig.probe.set(func() {
		rig.probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				entered()
				<-resume
			}
			return nil
		}
	})
	stopped := startStopWrites(t, receiver)
	testwait.Receive(t, "the held answer's retry to block", writing)
	testwait.Receive(t, "the lease release while the held answer's retry is blocked", released)
	testwait.Receive(t, "the bounded clean stop to return", stopped)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	testwait.Returns(t, "the final relay stop to respect its ended budget", func() { rig.relays.stop(ctx) })
	if pending := rig.consumer(t).NumAckPending; pending != 1 {
		t.Fatalf("the blocked retry left %d messages unacknowledged, want its one frame", pending)
	}
	finish()
	if !rig.relays.lines.wait(testwait.Context(t)) {
		t.Fatal("the held answer's retry did not finish after its writer was released")
	}
	rig.awaitAnsweredByTheListener(t, frame.seq)
	if rig.marked(t) {
		t.Fatal("the clean stop left the session marked as told after the held answer's retry")
	}
	if want, got := []string{fmt.Sprintf("message %d as delivery 1", frame.seq)}, rig.acknowledged(t); !slices.Equal(got, want) {
		t.Fatalf("the server received acknowledgements %v, want %v", got, want)
	}
	if warnings := linesIn(rig.harness.logs.String(), "session relay could not answer the consumer for a frame", map[string]any{"session_id": rig.sessionID, "reply": bus.RelayReplyDone}); len(warnings) != 0 {
		t.Fatalf("the listener could not acknowledge the held answer after its retry: %v", warnings)
	}
}

func TestAStopAcknowledgesAHeldAnswerWhileAnotherSessionsReceiptBlocks(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_stop_receipt_beside_held", "stop-receipt-beside-held", "legion-outbox:1241"
	rig := newToldRig(t, answerSettings{})
	answered := answerPaths[0].handOver(t, rig)
	rig.failWrites(1)
	rig.standIn.reply(answered, bus.RelayReplyDone)
	rig.awaitFailed(t, 1)
	rig.requireHeld(t, 1, answered.seq)

	writing, resume := make(chan struct{}), make(chan struct{})
	entered := sync.OnceFunc(func() { close(writing) })
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	next := rig.relays.cfg.publishDeadLetter
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, topic string, item contracts.Envelope, id string) error {
		entered()
		<-resume
		return next(ctx, topic, item, id)
	}
	standIn := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig.relayRig, holder, item, header)
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	standIn.reply(frame, bus.RelayReplyDone)
	testwait.Receive(t, "the other session's role receipt to block", writing)

	stopped := make(chan struct{})
	ctx := testwait.Context(t)
	go func() {
		defer close(stopped)
		rig.relays.stop(ctx)
	}()
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return rig.consumer(t).NumAckPending == 0 }) {
		t.Fatalf("%s into the stop the held answer to the message at %d waits for the receipt of %s", answerSoon, answered.seq, holder)
	}
	rig.awaitAnsweredByTheListener(t, answered.seq)
	if rig.marked(t) {
		t.Fatal("the stop left the session marked as told after its held answer")
	}
	select {
	case <-stopped:
		t.Fatal("the stop returned with the other session's receipt still blocked")
	default:
	}
	finish()
	testwait.Receive(t, "the stop to return after the receipt", stopped)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig.relayRig, item, id, key, holder, role)
	if want, got := []string{fmt.Sprintf("message %d as delivery 1", answered.seq)}, rig.acknowledged(t); !slices.Equal(got, want) {
		t.Fatalf("the server received acknowledgements %v, want %v", got, want)
	}
}
