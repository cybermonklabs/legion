//go:build testhooks

package main

import (
	"cmp"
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
	_, err := rig.relays.judgeExpiryNotice(testwait.Context(t), rig.sessionID, rig.streamID(t), expiryAsk{confirmed: &confirmed})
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

func TestAYoungMessageThatSomebodyRemovesIsToldOnce(t *testing.T) {
	t.Parallel()
	removed := func(t *testing.T, rig *expiryRig, sequence uint64) {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, sequence); err != nil {
			t.Fatalf("delete the message at %d: %v", sequence, err)
		}
	}
	for _, row := range []struct {
		name   string
		behind bool
		remove func(t *testing.T, rig *expiryRig, sequence uint64)
	}{
		{"deleted as the stream's first message", false, removed},
		{"deleted behind the stream's first message, which leaves later", true, removed},
		{"purged", true, func(t *testing.T, rig *expiryRig, sequence uint64) {
			if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: sequence + 1}); err != nil {
				t.Fatalf("purge the stream through %d: %v", sequence, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			if row.behind {
				rig.storeBeside(t)
			}
			standIn := rig.attach(t, answerReceived)
			waits := rig.store(t, rig.inbox())
			frame := standIn.receive(t, 1)[0]
			rig.awaitStartJudged(t)
			rig.storeBeside(t)
			back := expiryReturn{}
			rig.pass(t, 0)
			rig.requireNoLoss(t, "while the message waits", back)
			row.remove(t, rig, waits)
			info, err := rig.harness.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if info.State.FirstSeq < waits {
				rig.pass(t, 0)
				rig.requireNoLoss(t, "while an older message still stands before it", back)
				removed(t, rig, waits-1)
			}
			rig.pass(t, 0)
			told := rig.requireLoss(t, "after the message has left", back, waits)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
			rig.pass(t, 0)
			standIn.reply(frame, bus.RelayReplyDone)
			next := rig.store(t, rig.inbox())
			standIn.reply(standIn.receive(t, 1)[0], bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, next)
			rig.pass(t, 0)
			rig.requireNoLoss(t, "after the session has taken its next message", back)
		})
	}
}

// Mail that was handed out twice and never answered is lost when it leaves the stream, and one notice tells it. A purge
// of such mail also leaves the consumer's acknowledgement floor behind the messages that the session answers next, which
// mail that leaves by its age does not. The listener reads that floor as mail that it cannot vouch for, so it can tell of
// one more loss, which was none.
func TestAPurgeUnderMailHandedOutTwiceTellsThatMailOnce(t *testing.T) {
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
			rig.requireNoLoss(t, "before any mail", expiryReturn{})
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
			rig.times.pass(time.Hour)
			rig.setClock(rig.now())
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
			rig.awaitStartJudged(t)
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
			lost := session.ExpiryKey{StreamID: rig.streamID(t), Sequence: mail[0]}
			told, heard := 0, 0
			back := expiryReturn{confirms: true}
			for hours := range 6 {
				rig.pass(t, walkedAge+time.Duration(hours)*time.Hour)
				answer := rig.comeBack(t, back)
				switch {
				case answer.key != nil && slices.Contains(rig.reported(t, rig.sessionID, *answer.key), lost):
					told++
				case answer.gap:
					heard++
				}
				back = back.confirming(answer.key)
			}
			if told != 1 || heard > row.unanswered {
				t.Fatalf("the session is told %d times of the messages through %d, which it lost, and %d times of later mail, want once and at most %d", told, mail[2], heard, row.unanswered)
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
	r.keepBeside(t)
	r.passes(t, time.Hour)
}

func (r *agingRig) keepBeside(t *testing.T) {
	t.Helper()
	r.keep(t, contracts.LegacyAgentSubject("ses_expiry_bystander"))
}

func (r *agingRig) passes(t *testing.T, d time.Duration) {
	t.Helper()
	r.times.pass(d)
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
	if selectedControl == "order-judged" {
		TestAJudgementThatTheMachineSleptThroughLeavesTheSetOpenControlOrderJudged(t)
		return
	}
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
// expired before its relay ran, the record says that nothing else of it waited.
// The first message expires at 72 hours. The relay starts at 49 hours, or at that expiry in the last row, so the single
// steps look at each hour from 71 to 74, around the expiry; the other single steps stand next to a long quiet time.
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
		{"after a last message that expired before its relay ran", false, false, false, 1},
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

type readingRig struct {
	*agingRig
	listen  func() *expiryRig
	standIn *sessionStandIn
	back    expiryReturn
	epochs  int
	keys    []lossKey
	heard   []string

	registersFirst bool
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
		{"while its relay restarts ten times and the stream's front moves", func(t *testing.T, rig *readingRig, hour int) {
			const moves = int((agedMailLife-walkedAge)/time.Hour) - 1
			if hour < moves || hour >= moves+10 {
				return
			}
			if age := rig.now().Sub(rig.mail[0].at); age < agedMailLife-90*time.Minute {
				t.Fatalf("UNKNOWN: the stream's first message is %s old, want the front to move in this hour", age)
			}
			if (hour-moves)%2 == 0 {
				rig.reconnects(t)
			} else {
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
	}{
		{"once a new listener takes over, on one server", 1, false},
		{"where its record holds an open place, on one server", 1, true},
		{"where its record holds an open place, on three servers", 3, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireQuietHearsNothing(t, row.copies, row.planted)
		})
	}
}

// requireQuietHearsNothing lets a session that lost nothing stay quiet until all its mail has expired, then take more.
// planted has its record hold an open place behind its first message.
func requireQuietHearsNothing(t *testing.T, copies int, planted bool) {
	t.Helper()
	forEachHost(t, func(t *testing.T, confirms bool) {
		url := testnats.URL(t)
		if copies > 1 {
			url = testnats.StartCluster(t, copies).URLs()[0]
		}
		rig := newReadingRigOn(t, confirms, url, copies)
		first, streamID := rig.mail[0], rig.streamID(t)
		for range int((agedMailLife-walkedAge)/time.Hour) - 1 {
			rig.hourPasses(t)
		}
		rig.nextListens(t, func(*expiryRig) {
			if planted {
				rig.changesRecord(t, func(expiry *session.KnownExpiry) {
					expiry.Open = []session.ExpiryOpenSet{{StreamID: streamID, Sequence: first.sequence, StoredAt: first.at.UnixMilli()}}
				})
			}
		})
		rig.walksBesideTheStart(t)
		if planted {
			rig.times.pass(listenerPresenceInterval)
			rig.setClock(rig.now())
			rig.walks(t)
		}
		rig.quietHours(t, int(agedMailLife/time.Hour))
		quiet := len(rig.heard)
		rig.hours(t, 3, func(int) {})
		if len(rig.heard) > 0 {
			t.Fatalf("the session has lost nothing and hears of missing messages %d times while it is quiet and %d times after its next message, want none:\n%s",
				quiet, len(rig.heard)-quiet, strings.Join(rig.heard, "\n"))
		}
	})
}

func TestAPlaceStaysWhereTheMessageAfterItLeavesBetweenTheReads(t *testing.T) {
	t.Parallel()
	deleted := func(js natsgo.JetStreamContext, next, _ uint64) error { return js.DeleteMsg(bus.Stream, next) }
	for _, row := range []struct {
		name   string
		remove func(js natsgo.JetStreamContext, next, later uint64) error
		// readOf is the stream that the listener read before, where that is not the one it asks now.
		readOf string
		moves  bool
	}{
		{name: "it left with the stream's front", remove: func(js natsgo.JetStreamContext, _, later uint64) error {
			return js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: later})
		}},
		{name: "it was deleted behind a message that still stands", remove: deleted, moves: true},
		{name: "it was deleted, and the stream is another one by now", remove: deleted, readOf: "an-earlier-stream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			place, next, later := rig.storeBeside(t), rig.storeBeside(t), rig.storeBeside(t)
			young, err := rig.harness.client.NextStoredMessage(testwait.Context(t), ">", later)
			if err != nil {
				t.Fatalf("read the message at %d: %v", later, err)
			}
			const maxAge = 72 * time.Hour
			streamID := cmp.Or(row.readOf, rig.streamID(t))
			read := relayRead{ExpiryRead: session.ExpiryRead{
				StreamID: streamID, First: place, MaxAge: maxAge, Now: young.Time,
				Proof: session.ExpiryProof{From: 1, Through: later, At: young.Time},
			}}
			expiry := &session.KnownExpiry{StreamID: streamID, Open: []session.ExpiryOpenSet{
				{StreamID: streamID, Sequence: place, StoredAt: young.Time.Add(-maxAge).UnixMilli()},
			}}
			if err := row.remove(rig.harness.client.JS(), next, later); err != nil {
				t.Fatalf("remove the message at %d: %v", next, err)
			}

			expiry.Reconcile(rig.relays.writtenExpiry(testwait.Context(t), rig.sessionID, read))
			want := place
			if row.moves {
				want = later
			}
			if len(expiry.Open) != 1 || expiry.Open[0].Sequence != want {
				t.Fatalf("the record holds the open sets %+v, want one at %d", expiry.Open, want)
			}
			if row.moves {
				return
			}
			read.First, read.Proof = later, session.ExpiryProof{}
			expiry.Reconcile(rig.relays.writtenExpiry(testwait.Context(t), rig.sessionID, read))
			if len(expiry.Lost) != 1 {
				t.Fatalf("the message at %d left behind the place, and the record holds the losses %+v, want one", next, expiry.Lost)
			}
		})
	}
}

func TestOneNoticeEndsWhatARecordOwesOfMailBeforeItsConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		begin func(t *testing.T, rig *readingRig)
	}{
		{"with a loss that is due, and a registration first", func(t *testing.T, rig *readingRig) {
			rig.nextListens(t, func(*expiryRig) { rig.plantFalseRecord(t, true) })
			rig.awaitStarting(t)
			rig.registers(t)
		}},
		{"with no loss yet, and the walk first", func(t *testing.T, rig *readingRig) {
			rig.nextListens(t, func(*expiryRig) { rig.plantFalseRecord(t, false) })
			rig.awaitStarting(t)
			rig.walks(t)
		}},
		{"with a loss that is due and mail that was shown again, at its return after a stop", func(t *testing.T, rig *readingRig) {
			rig.leave(t)
			rig.plantFalseRecord(t, true)
			rig.changesRecord(t, func(expiry *session.KnownExpiry) {
				for i := range expiry.Owed {
					// The message after each that the session took is another session's, so no answer settles it.
					expiry.Owed[i].Sequence++
					expiry.Owed[i].Shown = &session.ExpiryDelivery{Created: rig.now().Add(-time.Hour), Number: 1}
				}
			})
			// A relay that starts beside the registration can tell the loss first, and it names its consumer itself.
			rig.stopsListening(t)
			rig.registers(t)
			if len(rig.heard) != 1 {
				t.Fatalf("UNKNOWN: at its return, before its relay, the session has heard of missing messages %d times, want once", len(rig.heard))
			}
			rig.relays.setOwned(true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachHost(t, func(t *testing.T, confirms bool) {
				rig := newReadingRig(t, confirms)
				row.begin(t, rig)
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

// The session comes back between the expiry of the lost message and that of the next ones, which are not its own.
func TestALossFromWhileTheSessionWasAwayIsToldOnceAtItsReturn(t *testing.T) {
	t.Parallel()
	forEachHost(t, func(t *testing.T, confirms bool) {
		const apart, besides = 10 * time.Second, 3
		rig := newReadingRig(t, confirms)
		rig.leave(t)
		lost := rig.keep(t, rig.inbox())
		for range besides {
			rig.times.pass(apart)
			rig.keepBeside(t)
		}
		for range int(agedMailLife/time.Hour) - 1 {
			rig.hourPasses(t)
			rig.setClock(rig.now())
			rig.walks(t)
		}
		rig.requireOwed(t, "before it expires", lost)
		rig.reachesAge(t, lost, agedMailLife+apart/2)
		if first := rig.mail[0].sequence; first != lost+1 {
			t.Fatalf("UNKNOWN: the stream begins at %d, want the message after the lost one at %d", first, lost)
		}
		rig.registers(t)
		if len(rig.heard) != 1 {
			t.Fatalf("at its return the session has heard of missing messages %d times, want once:\n%s", len(rig.heard), strings.Join(rig.heard, "\n"))
		}
		rig.awaitLook(t)
		for range besides {
			rig.passes(t, apart)
			rig.setClock(rig.now())
			rig.walks(t)
			rig.registers(t)
		}
		if first := rig.mail[0].sequence; first <= lost+besides {
			t.Fatalf("UNKNOWN: the stream begins at %d, want the front past the messages through %d", first, lost+besides)
		}
		rig.hours(t, 3, func(int) {})
		if len(rig.heard) != 1 {
			t.Fatalf("one message, %d, expired while the session was away and it hears of missing messages %d times, want once:\n%s", lost, len(rig.heard), strings.Join(rig.heard, "\n"))
		}
	})
}

// aMinuteApart is between two messages of a rig's stream that leave it one by one. Each leaves soonToGo before the next
// step: no position speaks for a message that is so near its end (session.ExpiryFrontMargin).
const aMinuteApart, soonToGo = time.Minute, 2 * time.Second

// waitsBeforeItsRelay leaves a message unread while no relay runs, with one of each of behind a minute after the one
// before, until it is about to leave the stream.
func (r *readingRig) waitsBeforeItsRelay(t *testing.T, behind ...string) (waits uint64) {
	t.Helper()
	const step = 6 * time.Hour
	r.stopsListening(t)
	waits = r.keep(t, r.inbox())
	for _, subject := range behind {
		r.times.pass(aMinuteApart)
		r.keep(t, subject)
	}
	for range int(agedMailLife/step) - 1 {
		r.passesQuietly(t, step)
	}
	r.reachesAge(t, waits, agedMailLife-soonToGo)
	r.requireOwed(t, "before it expires", waits)
	return waits
}

// leavesAlone takes the message at sequence, the stream's first, off the stream, and the next one is then about to leave.
func (r *readingRig) leavesAlone(t *testing.T, sequence uint64) {
	t.Helper()
	r.reachesAge(t, sequence, agedMailLife+aMinuteApart-soonToGo)
	if first := r.mail[0].sequence; first != sequence+1 {
		t.Fatalf("UNKNOWN: the stream begins at %d, want the message after the one at %d", first, sequence)
	}
}

func (r *readingRig) reachesAge(t *testing.T, sequence uint64, age time.Duration) {
	t.Helper()
	at := slices.IndexFunc(r.mail, func(message agedMessage) bool { return message.sequence == sequence })
	if at < 0 {
		t.Fatalf("UNKNOWN: the stream holds no message at %d", sequence)
	}
	r.passes(t, age-r.now().Sub(r.mail[at].at))
	r.setClock(r.now())
}

func (r *readingRig) losesBeforeItsRelay(t *testing.T, behind ...string) (lost uint64) {
	t.Helper()
	lost = r.waitsBeforeItsRelay(t, behind...)
	r.losesWhatWaits(t, lost)
	return lost
}

func (r *readingRig) losesWhatWaits(t *testing.T, waits uint64) {
	t.Helper()
	r.leavesAlone(t, waits)
	r.judges(t)
	if len(r.heard) != 1 {
		t.Fatalf("after message %d left the stream unread the session has heard of missing messages %d times, want once:\n%s", waits, len(r.heard), strings.Join(r.heard, "\n"))
	}
}

// nextLooksOften has a new listener take the session over whose pulls say several times a second how far they have looked.
func (r *readingRig) nextLooksOften(t *testing.T) {
	t.Helper()
	url := r.url
	r.listen = func() *expiryRig {
		t.Helper()
		consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), url, url, nil,
			[]bus.ConnectOption{bus.WithPullExpires(600 * time.Millisecond)})
		return unwalkedExpiryRigOn(t, relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	}
	r.nextListens(t, func(*expiryRig) {})
	r.awaitLook(t)
	r.walks(t)
}

func (r *readingRig) passesQuietly(t *testing.T, d time.Duration) {
	t.Helper()
	r.keepBeside(t)
	r.passes(t, d)
	r.setClock(r.now())
	r.judges(t)
}

// judges has both writers of the session's record look at it, in the order that the test chose.
func (r *readingRig) judges(t *testing.T) {
	t.Helper()
	if r.registersFirst {
		r.registers(t)
		r.walks(t)
		return
	}
	r.walks(t)
	r.registers(t)
}

func TestALossIsToldAgainOnlyWithAnotherOne(t *testing.T) {
	t.Parallel()
	bystander, own := contracts.LegacyAgentSubject("ses_expiry_bystander"), contracts.LegacyAgentSubject(expirySession)
	for _, row := range []struct {
		name   string
		behind []string
		want   int
	}{
		{"with only the messages of others behind it", []string{bystander, bystander, bystander}, 1},
		{"with another message of the session among those", []string{bystander, own, bystander}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachHost(t, func(t *testing.T, confirms bool) {
				rig := newReadingRig(t, confirms)
				last := rig.losesBeforeItsRelay(t, row.behind...) + uint64(len(row.behind))
				rig.passesQuietly(t, 10*time.Minute)
				if first := rig.mail[0].sequence; first <= last {
					t.Fatalf("UNKNOWN: the stream begins at %d, want the front past the messages through %d", first, last)
				}
				if len(rig.heard) != 1 {
					t.Fatalf("before it answers a message the session has heard of missing messages %d times, want once:\n%s", len(rig.heard), strings.Join(rig.heard, "\n"))
				}
				rig.nextLooksOften(t)
				rig.hours(t, 3, func(int) {})
				if len(rig.heard) != row.want {
					t.Fatalf("once it has answered again the session has heard of missing messages %d times, want %d:\n%s\nits record: %s",
						len(rig.heard), row.want, strings.Join(rig.heard, "\n"), mustJSON(t, rig.readExpiry(t, rig.sessionID)))
				}
			})
		})
	}
}

func TestALossIsToldOnceHoweverOftenItsSessionAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		registersFirst, older bool
		most                  int
	}{
		{"the walk judges first", false, false, 1},
		{"a registration judges first", true, false, 1},
		{"an older listener recorded the message, and the walk judges first", false, true, 2},
		{"an older listener recorded the message, and a registration judges first", true, true, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachHost(t, func(t *testing.T, confirms bool) {
				rig := newReadingRig(t, confirms)
				rig.registersFirst = row.registersFirst
				bystander := contracts.LegacyAgentSubject("ses_expiry_bystander")
				waits := rig.waitsBeforeItsRelay(t, bystander, bystander)
				if row.older {
					rig.changesRecord(t, func(expiry *session.KnownExpiry) {
						for i := range expiry.Owed {
							expiry.Owed[i].Noted, expiry.Owed[i].Behind = false, nil
						}
					})
				}
				rig.losesWhatWaits(t, waits)
				rig.nextLooksOften(t)
				rig.leavesAlone(t, waits+1)
				if row.registersFirst {
					rig.registers(t)
					rig.keepBeside(t)
					rig.awaitLook(t)
				}
				rig.judges(t)
				inTheFirst := rig.livesOn(t, 1)
				later := rig.livesOn(t, 2)
				if inTheFirst > row.most || later != inTheFirst {
					t.Fatalf("one message life after its loss the session has heard of missing messages %d times and two lives later %d times, want %d at most and none after the first life:\n%s",
						inTheFirst, later, row.most, strings.Join(rig.heard, "\n"))
				}
				rig.reads(t)
				rig.judges(t)
				if expiry := rig.readExpiry(t, rig.sessionID); len(expiry.Open) > 0 {
					t.Fatalf("the session has read all its mail since the loss and its record still holds an open place: %s", mustJSON(t, expiry))
				}
			})
		})
	}
}

// livesOn has the session answer a message every twelve hours for some message lives, and returns how often it has heard
// of missing messages by then.
func (r *readingRig) livesOn(t *testing.T, lives int) (heard int) {
	t.Helper()
	const step = 12 * time.Hour
	for range lives * int(agedMailLife/step) {
		r.reads(t)
		r.passesQuietly(t, step)
	}
	return len(r.heard)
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

func TestAJudgementThatTheMachineSleptThroughLeavesTheSetOpenControlOrderJudged(t *testing.T) {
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
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			heldJudgements.Store(rig.relays, held)
			standIn.reply(opened, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, old)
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
			release()
			rig.awaitAnswersJudged(t)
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
