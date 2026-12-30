//go:build testhooks

package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALossIsToldWhereTheRelayStartsAnewDuringTheJudgement(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it is handed over", lost)
	first := rig.attach(t, answerReceived)
	first.receive(t, 1)
	look, err := rig.relays.lookAtOneExpiry(testwait.Context(t), rig.sessionID)
	if err != nil || look.answer == nil || look.answer.Relay == nil || look.answer.Position.Consumer != 1 || look.answer.Position.FloorConsumer != 0 {
		t.Fatalf("UNKNOWN: the look at the consumer is %+v (%v), want one delivery that waits for its answer at a relay here", look, err)
	}
	first.close()
	rig.relays.setOwned(false)
	rig.ageOut(t, lost)

	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				return errWalkEnded
			}
			return nil
		}
	})
	rig.store(t, rig.inbox())
	rig.attach(t, answerReceived).receive(t, 1)
	testwait.Eventually(t, "the judgement at the new relay's start to fail", func() bool {
		return strings.Contains(rig.harness.logs.String(), "session relay could not judge the session's expired mail")
	})
	probe.set(func() { probe.beforeSend = nil })
	rig.requireOwed(t, "before the earlier judgement is written", lost)
	if err := rig.relays.reconcileExpiry(testwait.Context(t), rig.sessionID, rig.relays.expiryReadOf(rig.sessionID, look)); err != nil {
		t.Fatalf("write the judgement that began before the relay's start: %v", err)
	}
	rig.requireLoss(t, "after the judgement went on beside a new relay", expiryReturn{resume: &rig.resume}, lost)
}

func TestALossIsToldAfterAFrontGapWhoseAnswerCameBeforeItsWrite(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	back := expiryReturn{resume: &rig.resume}
	rig.requireNoLoss(t, "before any mail left", back)
	gone := rig.storeBeside(t)
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone); err != nil {
		t.Fatalf("remove the message at %d from the stream's front: %v", gone, err)
	}
	first := rig.store(t, rig.inbox())
	write := rig.reads.Withhold(knownRecordReads, rig.recordRead())
	t.Cleanup(write.Release)
	standIn := rig.attach(t, answerDone)
	if frame := standIn.receive(t, 1)[0]; frame.seq != first || frame.msg.Header.Get(bus.RelayHeaderGapStreamSeq) == "" {
		t.Fatalf("UNKNOWN: the first frame is of %d with the headers %v, want the message at %d with the front's gap", frame.seq, frame.msg.Header, first)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, first)
	testwait.Receive(t, "the write of the front's gap to reach the record", write.Held())
	write.Release()
	rig.awaitReport(t)
	standIn.close()
	rig.relays.setOwned(false)

	told := rig.requireFront(t, "at the next registration", back, gone)
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	rig.requireLoss(t, "after the loss, with the front's frame answered", back, lost)
}

func TestAMessageAnsweredWhileItsJudgementIsWrittenIsNotOwed(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	first, second, third := rig.store(t, rig.inbox()), rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before the mail is handed over", first)
	standIn := rig.attach(t, answerReceived)
	frames := standIn.receive(t, 3)
	rig.awaitStartJudged(t)
	standIn.reply(frames[0], bus.RelayReplyDone)
	awaitAckState(t, rig.consumers, rig.sessionID, 2, first)

	var answered atomic.Bool
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID && answered.CompareAndSwap(false, true) {
				standIn.reply(frames[1], bus.RelayReplyDone)
				awaitAckState(t, rig.consumers, rig.sessionID, 1, second)
			}
			return nil
		}
	})
	if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
	}
	if !answered.Load() {
		t.Fatal("UNKNOWN: the judgement wrote nothing, so no answer came beside its write")
	}
	owed := rig.readExpiry(t, rig.sessionID)
	if owed.Owes(session.ExpiryKey{StreamID: rig.streamID(t), Sequence: second}) {
		t.Fatalf("the session answered the message at %d while the judgement was written, and its record owes %v", second, expirySequences(owed.Owed))
	}
	rig.leave(t)
	rig.ageOut(t, third)
	answer := rig.comeBack(t, expiryReturn{confirms: true})
	if !answer.gap || answer.key == nil {
		t.Fatalf("the message at %d expired unread and the answer tells no gap with a key: %s", third, answer.raw)
	}
	if named := rig.reported(t, rig.sessionID, *answer.key); slices.Contains(named, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: second}) {
		t.Errorf("the notice names %+v, want no message that the session has read", named)
	}
}

// A purge leaves the consumer's acknowledgement floor behind the messages that the session answers next, if it removed
// mail that had been handed out twice. Mail that leaves by its age does not. The listener reads that floor as mail that
// it cannot vouch for, so it can tell of a possible loss that was none.
func TestAPurgeUnderMailHandedOutTwiceCostsOneNoticeAtMost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unanswered int
	}{
		{"with one message left unanswered", 1},
		{"with every later message answered", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			var mail []uint64
			store := func() {
				for range 3 {
					mail = append(mail, rig.store(t, rig.inbox()))
				}
			}
			end := func(standIn *sessionStandIn) {
				standIn.close()
				rig.relays.setOwned(false)
				testwait.Eventually(t, "the session's relay to end", func() bool {
					rig.relays.runs.mu.Lock()
					defer rig.relays.runs.mu.Unlock()
					return rig.relays.runs.n == 0
				})
			}
			store()
			once := rig.attach(t, answerReceived)
			once.receive(t, 3)
			end(once)
			again := rig.attach(t, answerReceived)
			again.receive(t, 3)
			store()
			again.receive(t, 3)
			end(again)
			rig.ageOut(t, mail[2])

			answered := mail[len(mail)-1-row.unanswered]
			rig.attach(t, func(frame relayedFrame) []string {
				if frame.seq <= answered {
					return answerDone(frame)
				}
				return answerReceived(frame)
			}).receive(t, 3)
			testwait.Eventually(t, "the session's answers to reach the server", func() bool {
				info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
				if err != nil || info.NumAckPending != row.unanswered {
					return false
				}
				if behind := info.AckFloor.Stream < answered; behind != (row.unanswered > 0) {
					t.Fatalf("UNKNOWN: with the messages through %d answered and %d left the server's floor is at %d", answered, row.unanswered, info.AckFloor.Stream)
				}
				return true
			})
			rig.pass(t, walkedAge)
			for _, sequence := range mail[3:] {
				if sequence > answered {
					break
				}
				if err := rig.harness.client.JS().DeleteMsg(bus.Stream, sequence); err != nil {
					t.Fatalf("remove the answered message at %d as its age does: %v", sequence, err)
				}
			}
			heard := 0
			back := expiryReturn{confirms: true}
			for hours := range 6 {
				rig.pass(t, walkedAge+time.Duration(hours)*time.Hour)
				answer := rig.comeBack(t, back)
				if answer.gap {
					heard++
				}
				back = back.confirming(answer.key)
			}
			if heard > row.unanswered {
				t.Fatalf("the session has lost nothing and heard of missing messages %d times, want at most %d", heard, row.unanswered)
			}
		})
	}
}

// shiftedRelayRig is a rig whose listener hears each time of the server at url through passed. A listener reads its
// sessions' consumers on a connection of their own, so both go through the relay that shifts the times. Hosts, and
// helpers that look into the server, dial the server itself.
func shiftedRelayRig(t *testing.T, url string, passed *randomTime, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	server := testnats.StartPublishRewriteRelayOn(t, url, storedReads, func(request []byte) ([]byte, error) { return request, nil })
	server.ShiftTimes(passed.at)
	client := relayRigClient(t, server.URL(), append([]bus.ConnectOption{bus.WithKeepInterval(backgroundReadsHeld)}, options...)...)
	rig := newRelayRigUnownedOn(t, client, server.URL(), relayPauseFirst, relayPauseMax)
	rig.url = url
	return rig
}

// agingRig is a rig on whose stream mail leaves at its age while the hours pass, with other sessions' mail in each.
type agingRig struct {
	*expiryRig
	passed *randomTime
	mail   []agedMessage
}

type agedMessage struct {
	sequence uint64
	at       time.Time
}

const agedMailLife = 72 * time.Hour

func (r *agingRig) keep(t *testing.T, subject string) uint64 {
	t.Helper()
	r.mail = append(r.mail, agedMessage{r.store(t, subject), r.passed.now()})
	return r.mail[len(r.mail)-1].sequence
}

func (r *agingRig) hourPasses(t *testing.T) {
	t.Helper()
	r.keep(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
	r.passed.pass(time.Hour)
	gone := uint64(0)
	for ; r.passed.now().Sub(r.mail[0].at) >= agedMailLife; r.mail = r.mail[1:] {
		gone = r.mail[0].sequence
	}
	if gone > 0 {
		r.ageOut(t, gone)
	}
}

func (r *expiryRig) judgeStop(t testing.TB) {
	t.Helper()
	evidence := r.relays.watchStop(r.sessionID)
	defer evidence.release()
	r.saveAtStop(t, evidence)
}

func (r *expiryRig) saveAtStop(t testing.TB, evidence *stopEvidence) {
	t.Helper()
	gone := func(context.Context, string) (session.SessionEntry, error) {
		return session.SessionEntry{}, natsgo.ErrKeyNotFound
	}
	if registered, err := r.deps.consumers.keepSettledPosition(testwait.Context(t), gone, r.sessionID, evidence); registered || err != nil {
		t.Errorf("the save of a session with no entry found one: %t, %v", registered, err)
	}
}

// newShiftedExpiryRig is a rig whose server tells the time that has passed, so that new mail is young after old mail.
func newShiftedExpiryRig(t *testing.T, options ...session.KnownSessionsOption) (*expiryRig, *randomTime) {
	t.Helper()
	passed := &randomTime{}
	rig := expiryRigOn(t, shiftedRelayRig(t, testnats.URL(t), passed), options...)
	rig.join(t, expirySession)
	return rig, passed
}

// A machine can sleep between what its listener knows of a session and the write of it. The session's mail grows old
// meanwhile, another listener's walk records it, and the first of it is answered: then the open set alone stands for the
// rest, and what was known before the sleep would close that set.
func TestAJudgementThatTheMachineSleptThroughLeavesTheSetOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before bool
		judge  func(t *testing.T, rig *expiryRig) error
	}{
		{"before the record was read", true, nil},
		{"between the check and the write", false, func(t *testing.T, rig *expiryRig) error {
			return rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID)
		}},
		{"beside a start of the relay", false, func(t *testing.T, rig *expiryRig) error {
			look, err := rig.relays.lookAtOneExpiry(testwait.Context(t), rig.sessionID)
			if err != nil {
				return err
			}
			_, err = rig.relays.judgeExpiryNotice(testwait.Context(t), rig.sessionID, look.stream.StreamID, expiryAsk{start: look.answer})
			return err
		}},
		{"at a stop", false, func(t *testing.T, rig *expiryRig) error {
			rig.judgeStop(t)
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig, passed := newShiftedExpiryRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
			old := rig.store(t, rig.inbox())
			rig.store(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
			passed.pass(walkedAge)
			rig.pass(t, time.Until(passed.now()))
			rig.requireOwed(t, "before the session reads it", old)
			first := rig.readExpiry(t, rig.sessionID).Owed[0]
			standIn := rig.attach(t, answerReceived)
			opened := standIn.receive(t, 1)[0]
			rig.awaitStartJudged(t)
			standIn.reply(opened, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, old)
			answered, waits := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			frames := standIn.receive(t, 2)
			if frames[0].seq != answered || frames[1].seq != waits {
				t.Fatalf("UNKNOWN: the session is handed %d and %d, want %d and %d", frames[0].seq, frames[1].seq, answered, waits)
			}

			sleep := func(t testing.TB) {
				t.Helper()
				passed.pass(walkedAge)
				rig.setClock(passed.now())
				if _, err := rig.movePlace(testwait.Context(t), passed.now()); err != nil {
					t.Fatalf("walk while the judgement waits: %v", err)
				}
				standIn.reply(frames[0], bus.RelayReplyDone)
				testwait.Eventually(t, "the listener to acknowledge the answered message", func() bool {
					info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
					return err == nil && info.NumAckPending == 1
				})
				record, _, err := rig.deps.known.Read(testwait.Context(t), rig.sessionID)
				if err != nil || len(record.Expiry.Open) == 0 || len(record.Expiry.Owed) != 0 {
					t.Fatalf("UNKNOWN: while the judgement waits the record holds %+v (%v), want an open set and nothing owed", record.Expiry, err)
				}
			}
			look, err := rig.relays.lookAtOneExpiry(testwait.Context(t), rig.sessionID)
			if err != nil {
				t.Fatalf("look at the session's consumer: %v", err)
			}
			known := rig.relays.expiryReadOf(rig.sessionID, look)
			if !known.Proof.CaughtUp {
				t.Fatalf("UNKNOWN: before the sleep the listener knows %+v, want the session caught up", known.Proof)
			}
			// A start of the relay judges only a record that waits for something, as one with a set that no judgement has closed.
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				if record.Expiry == nil {
					record.Expiry = &session.KnownExpiry{StreamID: first.StreamID}
				}
				record.Expiry.Open = []session.ExpiryOpenSet{{StreamID: first.StreamID, Sequence: first.Sequence, StoredAt: first.StoredAt, AccessFacts: first.AccessFacts}}
				return nil
			}); err != nil {
				t.Fatalf("leave the set of the first message open: %v", err)
			}
			testwait.Eventually(t, "the listener's copy of the record to hold the open set", func() bool {
				record, _ := rig.deps.known.Get(rig.sessionID)
				return expiryPending(record.Expiry)
			})
			if row.before {
				sleep(t)
				err = rig.relays.reconcileExpiry(testwait.Context(t), rig.sessionID, known)
			} else {
				var slept atomic.Bool
				probe.set(func() {
					probe.beforeSend = func(_, key string) error {
						if key == rig.sessionID && slept.CompareAndSwap(false, true) {
							return callbackStep(t, sleep)
						}
						return nil
					}
				})
				if err = row.judge(t, rig); !slept.Load() {
					t.Fatal("UNKNOWN: the judgement wrote nothing, so the machine did not sleep in it")
				}
			}
			if err != nil {
				t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
			}

			rig.pass(t, time.Until(passed.now()))
			rig.requireOwed(t, "at the next cycle", waits)
			standIn.close()
			rig.relays.setOwned(false)
			rig.ageOut(t, waits)
			rig.requireLoss(t, "after a message that waited through the sleep expired unread", expiryReturn{}, waits)
		})
	}
}

// A machine can also sleep inside a cycle, after its listener has read the stream. The last message of that read is then
// as old as the sleep was long.
func TestTheListenersMarkIsNoLaterThanItsReadOfTheStream(t *testing.T) {
	t.Parallel()
	const slept = 50 * time.Hour
	probe, fake := &bucketWriteProbe{}, clocktest.New(time.Now())
	relay := expiryRelay(t)
	relay.relays.clock = fake
	rig := expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	last := rig.store(t, rig.inbox())
	fake.Set(time.Now().Add(walkedAge))
	began := fake.Now()
	var sleep sync.Once
	probe.set(func() { probe.after = func(observedBucketWrite) { sleep.Do(func() { fake.Advance(slept) }) } })
	_, err := rig.movePlace(testwait.Context(t), began)
	probe.set(func() { probe.after = nil })
	if fake.Now().Sub(began) < slept {
		t.Fatalf("UNKNOWN: the walk wrote nothing (%v), so the machine did not sleep in it", err)
	}
	if young := rig.relays.expiryYoung(rig.streamID(t), expiryOld(fake.Now(), 72*time.Hour)); young != 0 {
		t.Fatalf("the listener read the stream's last message at %d, and the machine slept for %s before the cycle ended: each message after %d counts as young, want no mark", last, slept, young)
	}
}

// One walk serves the sessions of every machine. A listener whose clock runs ahead takes it over and passes mail that is
// still young to the listener of the session: it records the first message for both, and the session answers that one.
// While the session runs, its relay knows the second message as unanswered and records it once it is old, so the open
// set shows only where the session stops before that.
func TestAWalkWhoseClockRunsAheadClosesNoSetAtTheSessionsListener(t *testing.T) {
	t.Parallel()
	passed, url := &randomTime{}, testnats.URL(t)
	rig := expiryRigOn(t, shiftedRelayRig(t, url, passed))
	rig.join(t, expirySession)
	ahead := unwalkedExpiryRigOn(t, shiftedRelayRig(t, url, passed))
	old := rig.store(t, rig.inbox())
	rig.store(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
	passed.pass(walkedAge)
	rig.pass(t, time.Until(passed.now()))
	rig.requireOwed(t, "before the session reads it", old)
	standIn := rig.attach(t, answerReceived)
	opened := standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	standIn.reply(opened, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, rig.sessionID, old)
	answered, waits := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	frames := standIn.receive(t, 2)
	if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
	}
	if record := rig.readExpiry(t, rig.sessionID); len(record.Open) != 0 {
		t.Fatalf("UNKNOWN: with young mail at hand the record holds %+v, want the set of the first message closed", record)
	}

	passed.pass(46*time.Hour + 30*time.Minute)
	rig.setClock(passed.now())
	early := passed.now().Add(2 * time.Hour)
	ahead.setClock(early)
	if place, err := ahead.movePlace(testwait.Context(t), early); err != nil || place.Through < waits {
		t.Fatalf("UNKNOWN: the walk whose clock is two hours ahead stands at %d (%v), want it past %d", place.Through, err, waits)
	}
	rig.requireOwed(t, "after the early walk", answered)
	testwait.Eventually(t, "the session's listener to hear of the walk's place", func() bool {
		place, _ := rig.deps.known.CachedExpiryWalk()
		return place.Through >= waits
	})
	standIn.reply(frames[0], bus.RelayReplyDone)
	awaitAckState(t, rig.consumers, rig.sessionID, 1, answered)
	if record := rig.readExpiry(t, rig.sessionID); len(record.Open) == 0 || len(record.Owed) != 0 {
		t.Fatalf("UNKNOWN: after the answer the record holds %+v, want an open set and nothing owed", record)
	}
	if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
	}

	rig.leave(t)
	standIn.close()
	passed.pass(26 * time.Hour)
	rig.pass(t, time.Until(passed.now()))
	rig.ageOut(t, waits)
	rig.requireLoss(t, "back after a message that the early walk had passed expired unread", expiryReturn{resume: &answered}, waits)
}

// While the walk runs ahead, its last message is always young to the session's listener. A session that has answered all
// that the walk has passed still hears of nothing, also when it comes back after a stop longer than mail lives. Three
// servers, since the consumer then says how far it has looked.
func TestAWalkWhoseClockRunsAheadTellsAQuietSessionNothing(t *testing.T) {
	t.Parallel()
	passed, url := &randomTime{}, testnats.StartCluster(t, 3).URLs()[0]
	listen := func() *expiryRig {
		t.Helper()
		return unwalkedExpiryRigOn(t, shiftedRelayRig(t, url, passed, bus.WithReplicas(3)), session.WithKnownSessionReplicas(3))
	}
	rig := &agingRig{expiryRig: listen(), passed: passed}
	if copies := testnats.Copies(testnats.AwaitSettledStream(t, rig.harness.client.JS(), bus.Stream).Cluster); copies != 3 {
		t.Fatalf("UNKNOWN: %d servers hold a copy of the stream, want 3", copies)
	}
	ahead := listen()
	rig.pass(t, 0)
	rig.join(t, expirySession)
	last := rig.keep(t, rig.inbox())
	for range int(walkedAge / time.Hour) {
		rig.hourPasses(t)
	}
	rig.pass(t, time.Until(passed.now()))
	rig.requireOwed(t, "before the session reads it", last)
	standIn := rig.attach(t, answerDone)
	rig.finish(t, standIn)
	back, told := expiryReturn{resume: &last, confirms: true}, 0
	hourPasses := func() {
		t.Helper()
		rig.hourPasses(t)
		early := passed.now().Add(2 * time.Hour)
		ahead.setClock(early)
		place, err := ahead.movePlace(testwait.Context(t), early)
		if age := passed.now().Sub(time.UnixMilli(place.PassedAt)); err != nil || age >= 47*time.Hour {
			t.Fatalf("UNKNOWN: the walk that runs ahead passed a message of %s last (%v), want one that is young to the session's listener", age, err)
		}
		testwait.Eventually(t, "the session's listener to hear of the walk's place", func() bool {
			held, _ := rig.deps.known.CachedExpiryWalk()
			return held.Through >= place.Through
		})
		rig.pass(t, time.Until(passed.now()))
	}
	for range 72 {
		hourPasses()
		answer := rig.comeBack(t, back)
		if back.confirmed = answer.key; answer.gap {
			told++
		}
	}
	if told != 0 {
		t.Fatalf("in three quiet days beside a walk whose clock is two hours ahead the session is told %d times, want never", told)
	}
	rig.deregister(t, rig.sessionID, "")
	rig.awaitNoConsumer(t, rig.sessionID)
	left := mustJSON(t, rig.readExpiry(t, rig.sessionID))
	for range 80 {
		hourPasses()
	}
	if answer := rig.comeBack(t, back); answer.gap {
		t.Fatalf("back after 80 hours in which it was owed nothing the session is told %s, want nothing; it had left with the record %s", answer.raw, left)
	}
}

// On one server the listener does not learn that a session has caught up which has no mail after an old message: the
// consumer reports its last delivery, and not how far it has looked. So a possible loss that was none is told, at most
// once more at each return, until the session answers a new message.
func TestAQuietSessionWhoseLastMessageWasOldIsToldOnceMoreAtMostAtEachReturn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reads bool
	}{
		{"after a last message that it read", true},
		{"after a last message that expired unread", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shifted, passed := newShiftedExpiryRig(t)
			rig := &agingRig{expiryRig: shifted, passed: passed}
			hourPasses := func() {
				t.Helper()
				rig.hourPasses(t)
				rig.pass(t, time.Until(passed.now()))
			}
			var heard []string
			began := passed.now()
			back := expiryReturn{confirms: true}
			hoursPass := func(hours int) (told int) {
				t.Helper()
				for range hours {
					hourPasses()
					answer := rig.comeBack(t, back)
					back.confirmed = answer.key
					if answer.gap {
						told++
						heard = append(heard, fmt.Sprintf("%s old: %+v", passed.now().Sub(began).Round(time.Hour), rig.reported(t, rig.sessionID, *answer.key)))
					}
				}
				return told
			}

			last := rig.keep(t, rig.inbox())
			for range int(walkedAge / time.Hour) {
				hourPasses()
			}
			rig.requireOwed(t, "before the session reads it", last)
			told := 0
			if !row.reads {
				told = hoursPass(int((agedMailLife - walkedAge) / time.Hour))
			}
			standIn := rig.attach(t, answerDone)
			if row.reads {
				rig.finish(t, standIn)
				back.resume = &last
			}
			if told += hoursPass(48); told > 1 || !row.reads && told == 0 {
				t.Fatalf("in two quiet days after its last message the session is told %d times, want its loss once, and at most one notice where it lost nothing", told)
			}
			for stop := 1; stop <= 3; stop++ {
				rig.leave(t)
				if again := hoursPass(12); again > 1 {
					t.Fatalf("in the 12 hours after stop %d the session is told %d times, want once at most; it has heard, by the age of its last message then,\n%s", stop, again, strings.Join(heard, "\n"))
				}
			}
			before := len(heard)
			last = rig.keep(t, rig.inbox())
			if got := rig.finish(t, standIn); got != last {
				t.Fatalf("UNKNOWN: the session answers the message at %d, want the new one at %d", got, last)
			}
			back.resume = &last
			hoursPass(12)
			for range 3 {
				rig.leave(t)
				hoursPass(12)
			}
			t.Logf("the session has heard, by the age of its last old message then,\n%s", strings.Join(heard, "\n"))
			if len(heard) != before {
				t.Fatalf("after it has answered a new message the session is told %d times, want never; its record: %s", len(heard)-before, mustJSON(t, rig.readExpiry(t, rig.sessionID)))
			}
		})
	}
}

type readingRig struct {
	*agingRig
	listen  func() *expiryRig
	standIn *sessionStandIn
	back    expiryReturn
	epochs  int
	keys    []lossKey
	heard   []string
}

func newReadingRigOn(t *testing.T, confirms bool, url string, copies int) *readingRig {
	t.Helper()
	passed := &randomTime{}
	listen := func() *expiryRig {
		t.Helper()
		return unwalkedExpiryRigOn(t, shiftedRelayRig(t, url, passed, bus.WithReplicas(copies)), session.WithKnownSessionReplicas(copies))
	}
	rig := &readingRig{agingRig: &agingRig{expiryRig: listen(), passed: passed}, listen: listen, back: expiryReturn{confirms: confirms}}
	rig.pass(t, 0)
	rig.join(t, expirySession)
	rig.standIn = rig.attach(t, answerDone)
	for range int(walkedAge / time.Hour) {
		rig.reads(t)
		rig.hourPasses(t)
	}
	rig.setClock(rig.passed.now())
	rig.registers(t)
	return rig
}

func newReadingRig(t *testing.T, confirms bool) *readingRig {
	t.Helper()
	rig := newReadingRigOn(t, confirms, testnats.URL(t), 1)
	rig.stopsListening(t)
	read, held := *rig.back.resume, rig.keep(t, rig.inbox())
	pullAsAnEndedListener(t, rig.relayRig, rig.sessionID, held)
	start, err := rig.consumers.RestartAtFloor(testwait.Context(t), rig.sessionID, []string{rig.inbox(), "notifications.github.example.repository.pr.1"})
	if err != nil || !start.Created {
		t.Fatalf("UNKNOWN: a restart with a changed filter = %+v, %v; want the consumer made again", start, err)
	}
	rig.nextListens(t, func(*expiryRig) {})
	rig.takes(t, held)
	info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
	if err != nil || info.Config.OptStartSeq <= read {
		t.Fatalf("UNKNOWN: the next listener's consumer is %+v (%v), want one that begins after %d", info, err, read)
	}
	return rig
}

func (r *readingRig) hears(t *testing.T, how string, gap bool, key *lossKey) {
	t.Helper()
	if !gap || key != nil && slices.Contains(r.keys, *key) {
		return
	}
	if key != nil {
		r.keys, r.back.confirmed = append(r.keys, *key), key
	}
	r.heard = append(r.heard, fmt.Sprintf("%s after %s, with the record %s", how, r.passed.now().Sub(r.mail[0].at).Round(time.Hour), mustJSON(t, r.readExpiry(t, r.sessionID))))
}

func (r *readingRig) hearsFrame(t *testing.T, frame relayedFrame) {
	t.Helper()
	header := frame.msg.Header
	var key *lossKey
	if sequence, err := strconv.ParseUint(header.Get(bus.RelayHeaderGapStreamSeq), 10, 64); err == nil {
		key = &lossKey{StreamID: header.Get(bus.RelayHeaderGapStreamID), Sequence: sequence}
	}
	r.hears(t, fmt.Sprintf("by the frame of %d", frame.seq), header.Get(bus.RelayHeaderGap) == "true", key)
}

func (r *readingRig) takes(t *testing.T, sequence uint64) {
	t.Helper()
	r.hearsFrame(t, r.standIn.receive(t, 1)[0])
	awaitAcked(t, r.consumers, r.sessionID, sequence)
	for {
		select {
		case frame := <-r.standIn.frames:
			r.hearsFrame(t, frame)
			continue
		default:
		}
		r.back.resume = &sequence
		return
	}
}

func (r *readingRig) reads(t *testing.T) {
	t.Helper()
	r.takes(t, r.keep(t, r.inbox()))
}

func (r *readingRig) registers(t *testing.T) {
	t.Helper()
	answer := r.comeBack(t, r.back)
	r.hears(t, "by a registration", answer.gap, answer.key)
}

func (r *readingRig) walks(t *testing.T) {
	t.Helper()
	r.pass(t, time.Until(r.passed.now()))
}

func (r *readingRig) hours(t *testing.T, hours int, each func(hour int)) {
	t.Helper()
	for hour := range hours {
		r.reads(t)
		r.hourPasses(t)
		r.setClock(r.passed.now())
		each(hour)
		r.walks(t)
		r.registers(t)
	}
}

func (r *readingRig) quietHours(t *testing.T, hours int) {
	t.Helper()
	for range hours {
		r.hourPasses(t)
		r.setClock(r.passed.now())
		r.registers(t)
		r.walks(t)
		r.registers(t)
	}
}

func (r *readingRig) awaitStarting(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the session's relay to start and take no message yet", func() bool {
		started, relayed := r.relays.expiryStarted(r.sessionID)
		return relayed && !started
	})
}

func (r *readingRig) reconnects(t *testing.T) {
	t.Helper()
	r.epochs++
	r.back.epoch = fmt.Sprintf("epoch-%d", r.epochs+1)
	r.registers(t)
	r.walksBesideTheStart(t)
}

func (r *readingRig) walksBesideTheStart(t *testing.T) {
	t.Helper()
	r.awaitStarting(t)
	r.walks(t)
	if started, relayed := r.relays.expiryStarted(r.sessionID); started || !relayed {
		t.Fatalf("UNKNOWN: after the walk the relay runs %t and has started %t, want it still to take its first message", relayed, started)
	}
	testwait.Eventually(t, "the walk to have passed the oldest message", func() bool {
		place, _ := r.deps.known.CachedExpiryWalk()
		return place.Through >= r.mail[0].sequence
	})
}

func (r *readingRig) pauses(t *testing.T) {
	t.Helper()
	logged := func(line string) int { return strings.Count(r.harness.logs.String(), line) }
	paused, ended := logged(relayPausedPrefix), logged(relayRewindPrefix)
	r.standIn.silent.Store(true)
	sequence := r.keep(t, r.inbox())
	testwait.Eventually(t, "the relay to pause", func() bool { return logged(relayPausedPrefix) > paused })
	r.standIn.silent.Store(false)
	testwait.Eventually(t, "the relay to end its pause", func() bool { return logged(relayRewindPrefix) > ended })
	r.takes(t, sequence)
}

func (r *readingRig) stopsListening(t *testing.T) {
	t.Helper()
	r.relays.setOwned(false)
	testwait.Eventually(t, "the session's relay to end", func() bool {
		r.relays.runs.mu.Lock()
		defer r.relays.runs.mu.Unlock()
		return r.relays.runs.n == 0
	})
}

func (r *readingRig) nextListens(t *testing.T, before func(next *expiryRig)) {
	t.Helper()
	r.stopsListening(t)
	next := r.listen()
	next.sessionID, next.resume = r.sessionID, r.resume
	next.setClock(r.passed.now())
	before(next)
	r.expiryRig = next
	next.relays.setOwned(true)
}

func (r *readingRig) changesRecord(t *testing.T, change func(expiry *session.KnownExpiry)) {
	t.Helper()
	if err := r.deps.known.UpdateExpiry(testwait.Context(t), r.sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: r.streamID(t)}
		}
		change(record.Expiry)
		return nil
	}); err != nil {
		t.Fatalf("leave the record as the release before wrote it: %v", err)
	}
}

func (r *readingRig) plantFalseRecord(t *testing.T, due bool) {
	t.Helper()
	streamID := r.streamID(t)
	of := func(name string) session.ExpiryAccessFacts {
		return session.ExpiryAccessFacts{Projects: []string{name}}
	}
	owed := func(message agedMessage, facts session.ExpiryAccessFacts) session.ExpiryCandidate {
		return session.ExpiryCandidate{StreamID: streamID, Sequence: message.sequence, StoredAt: message.at.UnixMilli(), AccessFacts: facts}
	}
	first := r.mail[0]
	r.changesRecord(t, func(expiry *session.KnownExpiry) {
		expiry.Owed = []session.ExpiryCandidate{owed(r.mail[2], session.ExpiryAccessFacts{}), owed(r.mail[4], of("ONE")), owed(r.mail[8], of("TWO"))}
		expiry.Open = []session.ExpiryOpenSet{{StreamID: streamID, Sequence: first.sequence, StoredAt: first.at.UnixMilli(), AccessFacts: of("THREE")}}
		if due {
			expiry.Lost = []session.ExpiryCandidate{{StreamID: session.AfterKeyStream(streamID), Sequence: first.sequence, AccessFacts: of("THREE")}}
		}
	})
}

type heldPulls struct{ release <-chan struct{} }

func (h heldPulls) BeforeRequest(ctx context.Context, _ bus.PullRequest) {
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (heldPulls) RequestSent(bus.PullRequest, error) {}

func forEachHost(t *testing.T, test func(t *testing.T, confirms bool)) {
	t.Helper()
	for name, confirms := range map[string]bool{"a host that confirms": true, "a host that does not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, confirms)
		})
	}
}

func TestASessionThatReadItsMailBeforeItsConsumerWasMadeHearsOfNoLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		each func(t *testing.T, rig *readingRig, hour int)
	}{
		{"while one listener takes over from another", func(t *testing.T, rig *readingRig, hour int) {
			if hour%10 == 0 {
				rig.nextListens(t, func(*expiryRig) {})
				rig.walksBesideTheStart(t)
			}
		}},
		{"while it reconnects with a new epoch", func(t *testing.T, rig *readingRig, hour int) {
			if hour < 3 {
				rig.reconnects(t)
			}
		}},
		{"while its relay restarts, also after a pause", func(t *testing.T, rig *readingRig, hour int) {
			switch {
			case hour >= 10:
			case hour%2 == 0:
				rig.reconnects(t)
			default:
				rig.pauses(t)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachHost(t, func(t *testing.T, confirms bool) {
				rig := newReadingRig(t, confirms)
				rig.hours(t, 36, func(hour int) { row.each(t, rig, hour) })
				if len(rig.heard) > 0 {
					t.Fatalf("the session has read all its mail and hears of missing messages %d times:\n%s", len(rig.heard), strings.Join(rig.heard, "\n"))
				}
			})
		})
	}
}

func TestAQuietSessionWhoseConsumerIsOlderThanItsMailHearsOfNoLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		copies  int
		planted bool
		most    int
	}{
		{"once a new listener takes over, on one server", 1, false, 0},
		{"where its record holds an open place, on one server", 1, true, 2},
		{"where its record holds an open place, on three servers", 3, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachHost(t, func(t *testing.T, confirms bool) {
				url := testnats.URL(t)
				if row.copies > 1 {
					url = testnats.StartCluster(t, row.copies).URLs()[0]
				}
				rig := newReadingRigOn(t, confirms, url, row.copies)
				first, streamID := rig.mail[0], rig.streamID(t)
				for range int((agedMailLife-walkedAge)/time.Hour) - 1 {
					rig.hourPasses(t)
				}
				rig.nextListens(t, func(*expiryRig) {
					if row.planted {
						rig.changesRecord(t, func(expiry *session.KnownExpiry) {
							expiry.Open = []session.ExpiryOpenSet{{StreamID: streamID, Sequence: first.sequence, StoredAt: first.at.UnixMilli()}}
						})
					}
				})
				rig.walksBesideTheStart(t)
				if row.planted {
					rig.passed.pass(listenerPresenceInterval)
					rig.setClock(rig.passed.now())
					rig.walks(t)
				}
				rig.quietHours(t, int(agedMailLife/time.Hour))
				quiet := len(rig.heard)
				rig.hours(t, 3, func(int) {})
				if len(rig.heard) > row.most {
					t.Fatalf("the session has lost nothing and hears of missing messages %d times while it is quiet and %d times after its next message, want %d at most:\n%s",
						quiet, len(rig.heard)-quiet, row.most, strings.Join(rig.heard, "\n"))
				}
			})
		})
	}
}

func TestOneNoticeEndsWhatARecordOwesOfMailBeforeItsConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		due   bool
		first func(rig *readingRig, t *testing.T)
	}{
		{"with a loss that is due, and a registration first", true, (*readingRig).registers},
		{"with no loss yet, and the walk first", false, (*readingRig).walks},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachHost(t, func(t *testing.T, confirms bool) {
				rig := newReadingRig(t, confirms)
				rig.nextListens(t, func(*expiryRig) { rig.plantFalseRecord(t, row.due) })
				rig.awaitStarting(t)
				row.first(rig, t)
				rig.hours(t, 36, func(hour int) {
					if hour < 3 {
						rig.reconnects(t)
					}
				})
				if len(rig.heard) != 1 {
					t.Fatalf("the session hears of missing messages %d times, want once:\n%s", len(rig.heard), strings.Join(rig.heard, "\n"))
				}

				rig.leave(t)
				lost := rig.keep(t, rig.inbox())
				for range int(agedMailLife / time.Hour) {
					rig.hourPasses(t)
					rig.setClock(rig.passed.now())
					rig.walks(t)
				}
				answer := rig.comeBack(t, rig.back)
				if !answer.gap {
					t.Fatalf("the message at %d expired unread after that notice, and the answer tells nothing: %s", lost, answer.raw)
				}
				if answer.key != nil {
					rig.requireReported(t, "at the return after a real loss", *answer.key, rig.lossKeys(t, lost)...)
				}
			})
		})
	}
}

func TestMailThatWaitsWhileItsRelayStartsIsOwed(t *testing.T) {
	t.Parallel()
	rig := newReadingRig(t, true)
	rig.stopsListening(t)
	waits := rig.keep(t, rig.inbox())
	for range int(walkedAge / time.Hour) {
		rig.hourPasses(t)
	}
	release := make(chan struct{})
	pull := sync.OnceFunc(func() { close(release) })
	rig.nextListens(t, func(next *expiryRig) {
		t.Cleanup(pull)
		next.deps.consumers.consumers.SetPullObserver(heldPulls{release})
		next.comeBack(t, rig.back)
	})
	rig.walksBesideTheStart(t)
	rig.requireOwed(t, "beside the start of its relay", waits)
	rig.standIn.close()
	pull()
	rig.leave(t)
	for range int((agedMailLife - walkedAge) / time.Hour) {
		rig.hourPasses(t)
	}
	rig.setClock(rig.passed.now())
	rig.requireLoss(t, "after the message that waited expired unread", rig.back, waits)
}
