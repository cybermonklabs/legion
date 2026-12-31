//go:build testhooks

package main

import (
	"context"
	"fmt"
	"math"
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
	"github.com/sjawhar/envoy/internal/logging"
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
	rig.awaitStartJudged(t)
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
	rig.awaitReport(t, 1)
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

// The answer's write lands between a judgement's look at the record and its write, so the judgement tries again with
// what it had noted. The listener ends before it takes that back.
func TestAMessageAnsweredBetweenTwoTriesOfAJudgementIsNotOwed(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.joinAs(t, expirySession, expiryReturn{confirms: true})
	lost := rig.store(t, rig.inbox())
	rig.setClock(rig.storedAt(t, lost).Add(20 * time.Hour))
	read, waits := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	standIn := rig.attach(t, answerReceived)
	frames := standIn.receive(t, 2)
	rig.awaitStartJudged(t)
	told := rig.comeBack(t, expiryReturn{confirms: true})
	if told.key == nil {
		t.Fatalf("UNKNOWN: the message at %d expired unread and the answer names no notice: %s", lost, told.raw)
	}
	key := session.ExpiryKey{StreamID: rig.streamID(t), Sequence: read}
	if owed := rig.readExpiry(t, rig.sessionID); !owed.Owes(key) {
		t.Fatalf("UNKNOWN: the record owes %v, want the message at %d that waits for its answer", expirySequences(owed.Owed), read)
	}

	var writes atomic.Int32
	probe.set(func() {
		probe.beforeSend = func(_, sessionID string) error {
			if sessionID != rig.sessionID {
				return nil
			}
			switch n := writes.Add(1); {
			case n == 1:
				standIn.reply(frames[0], bus.RelayReplyDone)
				awaitAckState(t, rig.consumers, rig.sessionID, 1, read)
				testwait.Eventually(t, "the write of the answer to land", func() bool {
					record := rig.readExpiry(t, rig.sessionID)
					return !record.Owes(key)
				})
			case n > 3:
				return errWalkEnded
			}
			return nil
		}
	})
	confirmed := session.ExpiryKey(*told.key)
	_, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, rig.streamID(t), &confirmed, nil)
	if n := writes.Load(); n < 3 {
		t.Fatalf("UNKNOWN: the record was written %d times (%v), want the judgement's first try, the answer and the second try", n, err)
	}
	if owed := rig.readExpiry(t, rig.sessionID); owed.Owes(key) {
		t.Errorf("the session answered the message at %d between two tries of a judgement, and its record owes %v", read, expirySequences(owed.Owed))
	}

	rig.relays.setOwned(false)
	standIn.close()
	next := rig.nextListener(t)
	next.ageOut(t, waits)
	answer := next.comeBack(t, expiryReturn{confirms: true})
	if answer.key == nil {
		t.Fatalf("the message at %d expired unread and the next listener names no notice: %s", waits, answer.raw)
	}
	if named := next.reported(t, next.sessionID, *answer.key); slices.Contains(named, key) {
		t.Errorf("the next listener's notice names %+v, want no message that the session has read", named)
	}
}

const builtCaseTries = 5

func untilBuilt(t *testing.T, name string, run func(t *testing.T, missed *string)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		var missed string
		for try := 1; try <= builtCaseTries; try++ {
			missed = ""
			if !t.Run(fmt.Sprintf("try %d", try), func(t *testing.T) { run(t, &missed) }) || missed == "" {
				return
			}
			t.Logf("try %d of %d did not build the case: %s", try, builtCaseTries, missed)
		}
		t.Fatalf("UNKNOWN: none of %d tries built the case; in the last, %s", builtCaseTries, missed)
	})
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
		untilBuilt(t, row.name, func(t *testing.T, missed *string) {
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
					*missed = fmt.Sprintf("with the messages through %d answered and %d left the server's floor is at %d, and its consumer counts %d deliveries",
						answered, row.unanswered, info.AckFloor.Stream, info.Delivered.Consumer)
				}
				return true
			})
			if *missed != "" {
				return
			}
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

// agingRig is a rig on whose stream mail leaves at its age while the hours pass, with other sessions' mail in each.
type agingRig struct {
	*expiryRig
	mail []agedMessage
}

type agedMessage struct {
	sequence uint64
	at       time.Time
}

const agedMailLife = 72 * time.Hour

func (r *agingRig) keep(t *testing.T, subject string) uint64 {
	t.Helper()
	r.mail = append(r.mail, agedMessage{r.store(t, subject), r.times.now()})
	return r.mail[len(r.mail)-1].sequence
}

func (r *agingRig) hourPasses(t *testing.T) {
	t.Helper()
	r.keep(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
	r.times.pass(time.Hour)
	gone := uint64(0)
	for ; r.times.now().Sub(r.mail[0].at) >= agedMailLife; r.mail = r.mail[1:] {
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
	r.deps.consumers.keepSettledPosition(testwait.Context(t), r.sessionID, evidence)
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
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			old := rig.store(t, rig.inbox())
			rig.store(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
			rig.times.pass(walkedAge)
			rig.pass(t, 0)
			rig.requireOwed(t, "before the session reads it", old)
			first := rig.readExpiry(t, rig.sessionID).Owed[0]
			standIn := rig.attach(t, answerReceived)
			opened := standIn.receive(t, 1)[0]
			rig.awaitStartJudged(t)
			standIn.reply(opened, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, old)
			rig.awaitAnswersJudged(t)
			answered, waits := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			frames := standIn.receive(t, 2)
			if frames[0].seq != answered || frames[1].seq != waits {
				t.Fatalf("UNKNOWN: the session is handed %d and %d, want %d and %d", frames[0].seq, frames[1].seq, answered, waits)
			}

			sleep := func(t testing.TB) {
				t.Helper()
				rig.times.pass(walkedAge)
				rig.setClock(rig.now())
				if _, err := rig.movePlace(testwait.Context(t), rig.now()); err != nil {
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
				awake := make(chan struct{})
				probe.set(func() {
					probe.beforeSend = func(_, key string) error {
						if key == rig.sessionID && slept.CompareAndSwap(false, true) {
							defer close(awake)
							return callbackStep(t, sleep)
						}
						return nil
					}
				})
				if err = row.judge(t, rig); !slept.Load() {
					t.Fatal("UNKNOWN: the judgement wrote nothing, so the machine did not sleep in it")
				}
				// A write returns once its time is over, also while the sleep in it goes on, and a stop reports no such write.
				testwait.Receive(t, "the sleep inside the write to end", awake)
			}
			if err != nil {
				t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
			}

			rig.pass(t, 0)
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
	rig.setClock(rig.now().Add(walkedAge))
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

const earlyWalk = 2 * time.Hour

// earlyRelayOn is a relay rig whose server answers with a time that is too late by earlyWalk. Beside a listener whose
// clock is as far ahead, the walk passes mail that is still young. So does the walk of an older listener, which asks its
// own clock alone.
func earlyRelayOn(t *testing.T, url string, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	server := testnats.StartUnansweredRelayOn(t, url, "expiry.unused")
	server.AnswerAhead(earlyWalk)
	return expiryRelayOn(t, before(t, url, server.URL()), options...)
}

// One walk serves the sessions of every machine. A listener whose clock runs ahead takes it over and passes mail that is
// still young to the listener of the session: it records the first message for both, and the session answers that one.
// While the session runs, its relay knows the second message as unanswered and records it once it is old, so the open
// set shows only where the session stops before that.
func TestAWalkWhoseClockRunsAheadClosesNoSetAtTheSessionsListener(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	ahead := unwalkedExpiryRigOn(t, earlyRelayOn(t, expiryURL(t)))
	old := rig.store(t, rig.inbox())
	rig.store(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
	rig.times.pass(walkedAge)
	rig.pass(t, 0)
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

	rig.times.pass(46*time.Hour + 30*time.Minute)
	rig.setClock(rig.now())
	early := rig.now().Add(earlyWalk)
	ahead.ahead.set(early)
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
	rig.times.pass(26 * time.Hour)
	rig.pass(t, 0)
	rig.ageOut(t, waits)
	rig.requireLoss(t, "back after a message that the early walk had passed expired unread", expiryReturn{resume: &answered}, waits)
}

// While the walk runs ahead, its last message is always young to the session's listener. A session that has answered all
// that the walk has passed still hears of nothing, also when it comes back after a stop longer than mail lives. Three
// servers, since the consumer then says how far it has looked.
func TestAWalkWhoseClockRunsAheadTellsAQuietSessionNothing(t *testing.T) {
	t.Parallel()
	url := timedURL(t, testnats.StartCluster(t, 3).URLs()[0])
	listen := func(relayOn func(*testing.T, string, ...bus.ConnectOption) *relayRig) *expiryRig {
		t.Helper()
		return unwalkedExpiryRigOn(t, relayOn(t, url, bus.WithReplicas(3)), session.WithKnownSessionReplicas(3))
	}
	rig := &agingRig{expiryRig: listen(expiryRelayOn)}
	if copies := testnats.Copies(testnats.AwaitSettledStream(t, rig.harness.client.JS(), bus.Stream).Cluster); copies != 3 {
		t.Fatalf("UNKNOWN: %d servers hold a copy of the stream, want 3", copies)
	}
	ahead := listen(earlyRelayOn)
	rig.pass(t, 0)
	rig.join(t, expirySession)
	last := rig.keep(t, rig.inbox())
	for range int(walkedAge / time.Hour) {
		rig.hourPasses(t)
	}
	rig.pass(t, 0)
	rig.requireOwed(t, "before the session reads it", last)
	standIn := rig.attach(t, answerDone)
	rig.finish(t, standIn)
	back, told := expiryReturn{resume: &last, confirms: true}, 0
	hourPasses := func() {
		t.Helper()
		rig.hourPasses(t)
		early := rig.now().Add(earlyWalk)
		ahead.ahead.set(early)
		place, err := ahead.movePlace(testwait.Context(t), early)
		if age := rig.now().Sub(time.UnixMilli(place.PassedAt)); err != nil || age >= 47*time.Hour {
			t.Fatalf("UNKNOWN: the walk that runs ahead passed a message of %s last (%v), want one that is young to the session's listener", age, err)
		}
		testwait.Eventually(t, "the session's listener to hear of the walk's place", func() bool {
			held, _ := rig.deps.known.CachedExpiryWalk()
			return held.Through >= place.Through
		})
		rig.pass(t, 0)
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

// A consumer with one copy reports its last delivery, and not how far it has looked. The pull's heartbeats say that, so a
// session with no mail after an old message has caught up all the same, and hears of what it lost alone. Where its mail
// expired before its relay ran, nothing shows what else left the stream until then: it hears of that once, after its loss.
func TestAQuietSessionOnOneServerIsToldOfWhatItLostAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		relayed, read, asksBefore bool
		want                      int
	}{
		{"after a last message that it read", true, true, false, 0},
		{"after a last message that it was handed and did not read", true, false, false, 1},
		{"after such a message whose loss its registration finds", true, false, true, 1},
		{"after a last message that expired before its relay ran", false, false, false, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := expiryURL(t)
			consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), url, url, nil,
				[]bus.ConnectOption{bus.WithPullExpires(600 * time.Millisecond)})
			rig := &agingRig{expiryRig: expiryRigOn(t, relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))}
			rig.join(t, expirySession)
			relayed := false
			var heard []string
			began := rig.now()
			back := expiryReturn{confirms: true}
			var standIn *sessionStandIn
			hoursPass := func(steps ...int) {
				t.Helper()
				for _, hours := range steps {
					for range hours {
						rig.hourPasses(t)
					}
					if relayed {
						rig.awaitLook(t)
					}
					if !row.asksBefore {
						rig.pass(t, 0)
					}
					answer := rig.comeBack(t, back)
					relayed = standIn != nil
					if back.confirmed = answer.key; answer.gap {
						heard = append(heard, fmt.Sprintf("%s old: %+v", rig.now().Sub(began).Round(time.Hour), rig.reported(t, rig.sessionID, *answer.key)))
					}
					if row.asksBefore {
						rig.pass(t, 0)
					}
				}
			}
			stopsPass := func() {
				t.Helper()
				for range 3 {
					rig.leave(t)
					relayed = false
					hoursPass(1, 10, 1)
				}
			}

			last := rig.keep(t, rig.inbox())
			for range int(walkedAge / time.Hour) {
				rig.hourPasses(t)
				rig.pass(t, 0)
			}
			rig.requireOwed(t, "before the session reads it", last)
			if !row.relayed {
				hoursPass(int((agedMailLife-walkedAge)/time.Hour)-1, 1)
			}
			var reads atomic.Bool
			reads.Store(row.read)
			standIn = rig.attach(t, func(frame relayedFrame) []string {
				if reads.Load() {
					return answerDone(frame)
				}
				return answerReceived(frame)
			})
			switch {
			case row.read:
				rig.finish(t, standIn)
				back.resume = &last
			case row.relayed:
				standIn.receive(t, 1)
			}
			rig.awaitStartJudged(t)
			relayed = true
			hoursPass(1, 1, 20, 1, 1, 1, 22, 1)
			reads.Store(true)
			stopsPass()
			last = rig.keep(t, rig.inbox())
			if got := rig.finish(t, standIn); got != last {
				t.Fatalf("UNKNOWN: the session answers the message at %d, want the new one at %d", got, last)
			}
			back.resume = &last
			hoursPass(1, 10, 1)
			stopsPass()
			if len(heard) != row.want {
				t.Fatalf("the session is told %d times, want %d; it has heard, by the age of its first message then,\n%s\nits record: %s",
					len(heard), row.want, strings.Join(heard, "\n"), mustJSON(t, rig.readExpiry(t, rig.sessionID)))
			}
		})
	}
}

// awaitLook waits for a heartbeat that names the stream's last message.
func (r *expiryRig) awaitLook(t *testing.T) {
	t.Helper()
	info, err := r.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's last message: %v", err)
	}
	streamID := r.streamID(t)
	testwait.Eventually(t, "a heartbeat of the session's pull to name the stream's last message", func() bool {
		return r.relays.expiryLook(r.sessionID, streamID).Stream >= info.State.LastSeq
	})
}

type lateExpiryReads struct {
	presenceReads
	between func()
}

func (r lateExpiryReads) StreamPresence(ctx context.Context) (bus.StreamPresence, error) {
	r.between()
	return r.presenceReads.StreamPresence(ctx)
}

func (r *expiryRig) cycle(t *testing.T, between func()) {
	t.Helper()
	observer := &presenceObserver{
		relays: r.relays, logger: logging.New("test"), present: map[uint64]struct{}{}, clock: clocktest.New(r.reached(r.now())),
		reads: lateExpiryReads{streamPresenceReads{consumers: r.deps.consumers.consumers, client: r.harness.client}, between},
	}
	observer.cycle(testwait.Context(t))
}

func (r *expiryRig) expireInACycle(t *testing.T, sequence uint64) {
	t.Helper()
	r.setClock(r.storedAt(t, sequence).Add(agedMailLife - time.Second))
	r.cycle(t, func() { r.ageOut(t, sequence) })
}

func newReceivedRig(t *testing.T, options ...session.KnownSessionsOption) (*expiryRig, *sessionStandIn, relayedFrame) {
	t.Helper()
	return receivedRigOn(t, expiryRelay(t), options...)
}

func receivedRigOn(t *testing.T, relay *relayRig, options ...session.KnownSessionsOption) (*expiryRig, *sessionStandIn, relayedFrame) {
	t.Helper()
	rig := expiryRigOn(t, relay, options...)
	rig.join(t, expirySession)
	standIn := rig.attach(t, answerReceived)
	waits := rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", waits)
	rig.storeBeside(t)
	return rig, standIn, frame
}

func TestAMessageThatExpiresUnansweredIsTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		expires func(t *testing.T, rig *expiryRig, sequence uint64)
	}{
		{"before any cycle", func(t *testing.T, rig *expiryRig, sequence uint64) {
			t.Helper()
			rig.ageOut(t, sequence)
		}},
		{"before a whole cycle", func(t *testing.T, rig *expiryRig, sequence uint64) {
			t.Helper()
			rig.ageOut(t, sequence)
			rig.cycle(t, func() {})
		}},
		{"between the walk and the presence read of one cycle", func(t *testing.T, rig *expiryRig, sequence uint64) {
			t.Helper()
			rig.expireInACycle(t, sequence)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _, frame := newReceivedRig(t)
			row.expires(t, rig, frame.seq)
			rig.requireLoss(t, "after the message left the stream with no answer", expiryReturn{}, frame.seq)
		})
	}
}

func (r *expiryRig) settleUnsaved(t *testing.T, probe *bucketWriteProbe, sequence uint64, settle func()) {
	t.Helper()
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == r.sessionID {
				return errAnswerNotStored
			}
			return nil
		}
	})
	settle()
	testwait.Eventually(t, "the write that settles the message to fail", func() bool {
		return len(linesIn(r.harness.logs.String(), unsavedAnswerLine, map[string]any{"stream_seq": float64(sequence)})) > 0
	})
	probe.set(func() { probe.beforeSend = nil })
	r.requireOwed(t, "with the message settled and still on the record", sequence)
}

func answeredOnceGone(t *testing.T, then func(t *testing.T, rig *expiryRig, read session.ExpiryRead)) {
	t.Helper()
	probe := &bucketWriteProbe{}
	rig, standIn, frame := newReceivedRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.expireInACycle(t, frame.seq)
	look, err := rig.relays.lookAtOneExpiry(testwait.Context(t), rig.sessionID)
	if err != nil {
		t.Fatalf("ask where the consumer of %s stands: %v", rig.sessionID, err)
	}
	read := rig.relays.expiryReadOf(rig.sessionID, look)
	rig.settleUnsaved(t, probe, frame.seq, func() { standIn.reply(frame, bus.RelayReplyDone) })
	then(t, rig, read)
	rig.requireNoLoss(t, "after the session answered the message", expiryReturn{})
}

func nothingFirst(*testing.T, *expiryRig, session.ExpiryRead) {}

func writeLateJudgement(t *testing.T, rig *expiryRig, read session.ExpiryRead) {
	t.Helper()
	if err := rig.relays.reconcileExpiry(testwait.Context(t), rig.sessionID, read); err != nil {
		t.Fatalf("write the judgement that read before the answer came: %v", err)
	}
}

func endRelayFirst(t *testing.T, rig *expiryRig, _ session.ExpiryRead) {
	t.Helper()
	rig.endRelay(t)
}

func (r *expiryRig) endRelay(t *testing.T) {
	t.Helper()
	r.relays.setOwned(false)
	testwait.Eventually(t, "the session's relay and its judgements to end", func() bool {
		r.relays.framesMu.Lock()
		records := len(r.relays.records)
		r.relays.framesMu.Unlock()
		r.relays.runs.mu.Lock()
		defer r.relays.runs.mu.Unlock()
		return records == 0 && r.relays.runs.n == 0
	})
}

func endRelayUnserved(t *testing.T, rig *expiryRig, _ session.ExpiryRead) {
	t.Helper()
	release := make(chan struct{})
	serve := sync.OnceFunc(func() { close(release) })
	t.Cleanup(serve)
	replaceWatcher(t, rig.deps.known, "watcher", "known session store", func(kv jetstream.KeyValue) jetstream.KeyValue {
		return heldScanKV{KeyValue: kv, release: release}
	})
	if rig.deps.known.Opened() {
		t.Fatal("UNKNOWN: the known-session store serves before its first read has completed")
	}
	rig.endRelay(t)
	serve()
	testwait.Eventually(t, "the known-session store to serve again", rig.deps.known.Opened)
}

func withheldUnsaved(t *testing.T) (*privateRig, *expiryRig, *sessionStandIn, uint64) {
	t.Helper()
	access, rig := privateExpiryRig(t)
	probe := &bucketWriteProbe{}
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(probe.wrap)))
	withheld := rig.storeProjectMail(t, "PRIV")
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", withheld)
	access.makePrivate(t, "PRIV")
	var standIn *sessionStandIn
	rig.settleUnsaved(t, probe, withheld, func() {
		standIn = rig.attach(t, answerDone)
		awaitCounts(t, access.met, outcomeCounts{refusalSeries(withheldPrivateProject): 1})
		awaitAcked(t, rig.consumers, rig.sessionID, withheld)
		rig.awaitStartJudged(t)
	})
	return access, rig, standIn, withheld
}

func withheldBeforeGone(t *testing.T) {
	t.Helper()
	access, rig, _, withheld := withheldUnsaved(t)
	rig.ageOut(t, withheld)
	access.makePublic(t, "PRIV")
	rig.requireNoLoss(t, "once PRIV is permitted again", expiryReturn{})
}

func absentCopyBeforeGone(t *testing.T) {
	t.Helper()
	const ci = "notifications.github.acme.widgets.ci.>"
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession, ci)
	reference, _ := expiryCIMail(t)
	reference.SourceEventID = "another-delivery"
	withheld := rig.storeRaw(t, reference.Topic, marshalListenerEnvelope(t, reference))
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", withheld)
	rig.settleUnsaved(t, probe, withheld, func() {
		rig.attach(t, answerDone)
		testwait.Eventually(t, "the listener to withhold the copy", func() bool {
			return len(linesIn(rig.harness.logs.String(), "listener withheld a frame from a session", map[string]any{"reason": "ci_copy_absent"})) > 0
		})
		rig.awaitStartJudged(t)
	})
	rig.ageOut(t, withheld)
	rig.requireNoLoss(t, "after the listener withheld the copy", expiryReturn{topics: []string{ci}})
}

const expiryMovedRole = "expiry-moved"

func newRoleMailRig(t *testing.T, probe *bucketWriteProbe) (*expiryRig, uint64) {
	t.Helper()
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	moved := rig.storeRaw(t, rig.inbox(), marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleTopicPrefix+expiryMovedRole, expiryMovedRole)))
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", moved)
	return rig, moved
}

func (r *expiryRig) moveRole(t *testing.T, holder string) {
	t.Helper()
	if _, _, err := r.harness.registry.SetRole(holder, r.harness.config.machineID, expiryMovedRole, false); err != nil {
		t.Fatalf("claim %s for %s: %v", expiryMovedRole, holder, err)
	}
}

func (r *expiryRig) awaitCopied(t *testing.T, sequence uint64) {
	t.Helper()
	testwait.Eventually(t, "the listener to copy the role's mail to its lane", func() bool {
		return len(linesIn(r.harness.logs.String(), relayCopiedLine, map[string]any{"stream_seq": float64(sequence)})) > 0
	})
}

// learnFloor has the session's relay learn a floor of its consumer at or past the message at sequence, and pass it.
func (r *expiryRig) learnFloor(t *testing.T, standIn *sessionStandIn, sequence uint64) {
	t.Helper()
	awaitAcked(t, r.consumers, r.sessionID, sequence)
	streamID := r.streamID(t)
	r.relays.framesMu.Lock()
	var record *relayRecord
	for record = range r.relays.records {
	}
	run, generation := record.owner, record.generation
	r.relays.framesMu.Unlock()
	pending := func() relayConsumerFloor {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		return record.pending
	}
	r.relays.readFloor(testwait.Context(t), run, streamID, generation)
	if floor := pending(); floor.ackFloor < sequence {
		t.Fatalf("UNKNOWN: the relay learned the floor %+v, want one at or past the message at %d", floor, sequence)
	}
	r.store(t, r.inbox())
	standIn.receive(t, 1)
	if floor := pending(); !floor.created.IsZero() {
		t.Fatalf("UNKNOWN: the relay handed over a later message and still holds the floor %+v", floor)
	}
}

func roleMailBeforeGone(t *testing.T, then func(rig *expiryRig, standIn *sessionStandIn, moved uint64)) {
	t.Helper()
	probe := &bucketWriteProbe{}
	rig, moved := newRoleMailRig(t, probe)
	var standIn *sessionStandIn
	rig.settleUnsaved(t, probe, moved, func() {
		standIn = rig.attach(t, answerDone)
		rig.awaitCopied(t, moved)
		rig.awaitStartJudged(t)
	})
	then(rig, standIn, moved)
	rig.ageOut(t, moved)
	rig.requireNoLoss(t, "after the listener copied the role's mail", expiryReturn{})
}

func pausedRoleMailBeforeGone(t *testing.T) {
	t.Helper()
	probe := &bucketWriteProbe{}
	rig, moved := newRoleMailRig(t, probe)
	rig.moveRole(t, rig.sessionID)
	fake := clocktest.New(rig.now())
	rig.relays.clock = fake
	standIn := rig.attach(t, nil)
	standIn.receive(t, 1)
	rig.awaitStartJudged(t)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, rig.sessionID)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	rig.moveRole(t, "ses_expiry_next")
	rig.settleUnsaved(t, probe, moved, func() {
		fake.Set(backoff)
		rig.awaitCopied(t, moved)
		after := rig.store(t, rig.inbox())
		frame := standIn.receive(t, 1)[0]
		if frame.seq != after {
			t.Fatalf("UNKNOWN: the session was sent the message at %d, want the one at %d that was stored after the copy", frame.seq, after)
		}
		standIn.reply(frame, bus.RelayReplyDone)
		awaitAcked(t, rig.consumers, rig.sessionID, after)
		rig.awaitStartJudged(t)
	})
	rig.ageOut(t, moved)
	rig.requireNoLoss(t, "after a paused relay copied the role's mail", expiryReturn{})
}

func TestAMessageAnsweredOnceItHasLeftTheStreamIsNoLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"zz two messages, answered in the minute in which they left", func(t *testing.T) { answeredBothOnceGone(t, false) }},
		{"zz two messages, answered after a cycle saw them gone", func(t *testing.T) { answeredBothOnceGone(t, true) }},
		{"before a judgement reads", func(t *testing.T) { answeredOnceGone(t, nothingFirst) }},
		{"between a judgement's reads and its write", func(t *testing.T) { answeredOnceGone(t, writeLateJudgement) }},
		{"before its relay ends", func(t *testing.T) { answeredOnceGone(t, endRelayFirst) }},
		{"before its relay ends while the known-session store cannot serve", func(t *testing.T) { answeredOnceGone(t, endRelayUnserved) }},
		{"withheld before it left the stream", withheldBeforeGone},
		{"an absent CI copy withheld before it left the stream", absentCopyBeforeGone},
		{"mail of a role that nobody holds", func(t *testing.T) { roleMailBeforeGone(t, func(*expiryRig, *sessionStandIn, uint64) {}) }},
		{"mail of a role that nobody holds, once its relay learned a later floor", func(t *testing.T) {
			roleMailBeforeGone(t, func(rig *expiryRig, standIn *sessionStandIn, moved uint64) {
				rig.learnFloor(t, standIn, moved)
				rig.requireOwed(t, "with the floor past the message", moved)
			})
		}},
		{"mail of a role that moved while its relay paused", pausedRoleMailBeforeGone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func (s *sessionStandIn) withhold(frame relayedFrame) {
	s.t.Helper()
	done := natsgo.NewMsg(frame.msg.Reply)
	done.Data = []byte(bus.RelayReplyDone)
	done.Header.Set(relayHeaderWithheld, "true")
	if err := s.conn.PublishMsg(done); err != nil {
		s.t.Fatalf("answer the message at %d done, withheld: %v", frame.seq, err)
	}
}

func socketWithheldUnsaved(t *testing.T) (*expiryRig, *sessionStandIn, uint64) {
	t.Helper()
	probe := &bucketWriteProbe{}
	rig, standIn, frame := newReceivedRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.settleUnsaved(t, probe, frame.seq, func() { standIn.withhold(frame) })
	return rig, standIn, frame.seq
}

func TestAWithheldMessageStaysSettledWhenTheListenerAnswersItsRepeat(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{repeatWait: answerRepeatWait})
	frame := answerPaths[0].handOver(t, rig)
	rig.failWrites(math.MaxInt64)
	rig.standIn.withhold(frame)
	rig.awaitFailed(t, 2)
	testwait.Eventually(t, "the listener to count the message it withheld twice as settled", func() bool {
		return rig.relays.answeredExpiry(rig.sessionID, rig.streamID(t))(frame.seq)
	})
}

func TestAMessageShownAfterItWasWithheldIsStillTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		withhold func(t *testing.T) (rig *expiryRig, standIn *sessionStandIn, withheld uint64, permit func())
	}{
		{"by the listener", func(t *testing.T) (*expiryRig, *sessionStandIn, uint64, func()) {
			t.Helper()
			access, rig, standIn, withheld := withheldUnsaved(t)
			return rig, standIn, withheld, func() { access.makePublic(t, "PRIV") }
		}},
		{"by the session's socket", func(t *testing.T) (*expiryRig, *sessionStandIn, uint64, func()) {
			t.Helper()
			rig, standIn, withheld := socketWithheldUnsaved(t)
			return rig, standIn, withheld, func() {}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, withheld, permit := row.withhold(t)
			standIn.close()
			rig.endRelay(t)
			rig.removeConsumer(t)
			permit()
			rig.comeBack(t, expiryReturn{resume: &rig.resume})
			if frame := rig.attach(t, answerReceived).receive(t, 1)[0]; frame.seq != withheld {
				t.Fatalf("UNKNOWN: the session was sent the message at %d, want the one at %d that was withheld before", frame.seq, withheld)
			}
			rig.awaitStartJudged(t)
			rig.pass(t, walkedAge+time.Hour)
			rig.requireOwed(t, "with the message shown and not answered", withheld)
			rig.ageOut(t, withheld)
			rig.requireLoss(t, "after the message left the stream with no answer", expiryReturn{}, withheld)
		})
	}
}

func TestAMessageShownInThePullThatWithheldItIsStillTold(t *testing.T) {
	t.Parallel()
	relay := expiryRelay(t)
	relay.deps.consumers.consumers.SetAckWait(answerRepeatWait)
	rig, _, frame := receivedRigOn(t, relay)
	streamID := rig.streamID(t)
	rig.relays.expirySettled(rig.sessionID, session.ExpiryKey{StreamID: streamID, Sequence: frame.seq})
	rig.relays.framesMu.Lock()
	for record := range rig.relays.expiryRecordsLocked(rig.sessionID, streamID) {
		record.settledOn(streamID).withheld.add(frame.seq)
	}
	rig.relays.framesMu.Unlock()
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return !rig.relays.answeredExpiry(rig.sessionID, streamID)(frame.seq) }) {
		t.Fatalf("%s after the listener withheld the message at %d, which comes again every %s, the message still counts as settled", answerSoon, frame.seq, answerRepeatWait)
	}
	rig.ageOut(t, frame.seq)
	rig.requireLoss(t, "after the message that came again left the stream with no answer", expiryReturn{}, frame.seq)
}

func TestAShownMessageStaysUnsettledWhereItsRelayEndsDuringTheJudgement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle func(rig *expiryRig, streamID string, sequence uint64)
	}{
		{"withheld before", func(rig *expiryRig, streamID string, sequence uint64) {
			rig.relays.framesMu.Lock()
			defer rig.relays.framesMu.Unlock()
			for record := range rig.relays.expiryRecordsLocked(rig.sessionID, streamID) {
				record.settledOn(streamID).all.add(sequence)
				rig.relays.withheldLocked(record, streamID, sequence)
			}
		}},
		{"taken for its role's lane before", func(rig *expiryRig, streamID string, sequence uint64) {
			rig.relays.takenElsewhere(rig.sessionID, streamID, sequence)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, frame := newReceivedRig(t)
			streamID := rig.streamID(t)
			row.settle(rig, streamID, frame.seq)
			settled := rig.relays.settledExpiry(rig.sessionID, streamID, frame.seq+1)
			if settled(frame.seq) {
				t.Fatalf("UNKNOWN: the message at %d counts as settled while its relay waits for the answer", frame.seq)
			}
			standIn.close()
			rig.endRelay(t)
			if settled(frame.seq) {
				t.Fatalf("the relay ended during the judgement, and the message at %d, which the session was shown and never answered, counts as settled", frame.seq)
			}
		})
	}
}

func TestAMessageThatAnotherListenerShowedAfterItWasWithheldIsTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{
		{"withheld while the relay took mail", false},
		{"withheld after the relay's pull had ended", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig, standIn, frame := newReceivedRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
			if row.ended {
				rig.removeConsumer(t)
				testwait.Eventually(t, "the run of the session's relay to end", func() bool {
					rig.relays.runs.mu.Lock()
					defer rig.relays.runs.mu.Unlock()
					return rig.relays.runs.n == 0
				})
			}
			rig.settleUnsaved(t, probe, frame.seq, func() { standIn.withhold(frame) })
			standIn.close()
			rig.endRelay(t)
			if !row.ended {
				rig.removeConsumer(t)
			}

			next := rig.nextListener(t)
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			shown := next.attach(t, answerReceived)
			if again := shown.receive(t, 1)[0]; again.seq != frame.seq {
				t.Fatalf("UNKNOWN: the next listener showed the message at %d, want the one at %d that was withheld before", again.seq, frame.seq)
			}
			next.awaitStartJudged(t)
			shown.close()
			next.endRelay(t)
			rig.requireOwed(t, "with the message shown by the next listener and not answered", frame.seq)
			rig.ageOut(t, frame.seq)
			rig.requireLoss(t, "after the message that another listener showed left the stream with no answer", expiryReturn{}, frame.seq)
		})
	}
}

func TestARelayThatLosesItsConnectionForgetsWhatItWithheld(t *testing.T) {
	t.Parallel()
	rig, _, withheld := socketWithheldUnsaved(t)
	streamID := rig.streamID(t)
	settled := func() bool { return rig.relays.answeredExpiry(rig.sessionID, streamID)(withheld) }
	testwait.Eventually(t, "the message that the relay withheld to count as settled before the relay loses its connection", settled)
	after := make(chan bool, 1)
	rig.relays.beforeReconnectWait = func(string) {
		select {
		case after <- settled():
		default:
		}
	}
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	if testwait.Receive(t, "the relay to lose its connection", after) {
		t.Fatalf("the relay lost its connection, and the message at %d, which another listener can show from then on, still counts as settled", withheld)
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
	url = timedURL(t, url)
	listen := func() *expiryRig {
		t.Helper()
		return unwalkedExpiryRigOn(t, expiryRelayOn(t, url, bus.WithReplicas(copies)), session.WithKnownSessionReplicas(copies))
	}
	rig := &readingRig{agingRig: &agingRig{expiryRig: listen()}, listen: listen, back: expiryReturn{confirms: confirms}}
	rig.pass(t, 0)
	rig.join(t, expirySession)
	rig.standIn = rig.attach(t, answerDone)
	for range int(walkedAge / time.Hour) {
		rig.reads(t)
		rig.hourPasses(t)
	}
	rig.setClock(rig.now())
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
	r.heard = append(r.heard, fmt.Sprintf("%s after %s, with the record %s", how, r.now().Sub(r.mail[0].at).Round(time.Hour), mustJSON(t, r.readExpiry(t, r.sessionID))))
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
	r.pass(t, 0)
}

func (r *readingRig) hours(t *testing.T, hours int, each func(hour int)) {
	t.Helper()
	for hour := range hours {
		r.reads(t)
		r.hourPasses(t)
		r.setClock(r.now())
		each(hour)
		r.walks(t)
		r.registers(t)
	}
}

func (r *readingRig) quietHours(t *testing.T, hours int) {
	t.Helper()
	for range hours {
		r.hourPasses(t)
		r.setClock(r.now())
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
	next.setClock(r.now())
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
					rig.times.pass(listenerPresenceInterval)
					rig.setClock(rig.now())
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
					rig.setClock(rig.now())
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
	rig.setClock(rig.now())
	rig.requireLoss(t, "after the message that waited expired unread", rig.back, waits)
}

func answeredBothOnceGone(t *testing.T, cycleFirst bool) {
	t.Helper()
	rig := newExpiryRig(t)
	first := rig.store(t, rig.inbox())
	rig.storeBeside(t)
	second := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	standIn := rig.attach(t, answerReceived)
	frames := standIn.receive(t, 2)
	rig.awaitStartJudged(t)
	rig.ageOut(t, second)
	if cycleFirst {
		if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
			t.Fatalf("UNKNOWN: judge the record as the next cycle does: %v", err)
		}
	}
	for _, frame := range frames {
		standIn.reply(frame, bus.RelayReplyDone)
	}
	testwait.Eventually(t, "the record to owe neither message", func() bool {
		return len(expirySequences(rig.readExpiry(t, rig.sessionID).Owed)) == 0
	})
	testwait.Eventually(t, "the relay to have both answers", func() bool {
		answered := rig.relays.answeredExpiry(rig.sessionID, rig.streamID(t))
		return answered(first) && answered(second)
	})
	rig.awaitAnswersJudged(t)
	expiry := rig.readExpiry(t, rig.sessionID)
	t.Logf("zz after both answers the record has lost %+v and open sets %+v", expiry.Lost, expiry.Open)
	rig.requireNoLoss(t, "after the session answered both messages, which had left the stream", expiryReturn{})
}
