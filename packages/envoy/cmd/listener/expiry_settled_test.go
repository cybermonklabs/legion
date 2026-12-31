//go:build testhooks

package main

import (
	"fmt"
	"math"
	"slices"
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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func newSilentRig(t *testing.T, options ...session.KnownSessionsOption) (*expiryRig, *sessionStandIn, relayedFrame) {
	t.Helper()
	return silentRigOn(t, expiryRelay(t), options...)
}

func silentRigOn(t *testing.T, relay *relayRig, options ...session.KnownSessionsOption) (*expiryRig, *sessionStandIn, relayedFrame) {
	t.Helper()
	rig := expiryRigOn(t, relay, options...)
	rig.join(t, expirySession)
	waits := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", waits)
	rig.storeBeside(t)
	rig.relays.receiptWait = time.Minute
	standIn := rig.attach(t, nil)
	frame := standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	return rig, standIn, frame
}

// nextShown has the session answer frame and take its next message, which expires unread like that one. From an answer on
// the relay's pull holds a request open while a frame waits, so it hears of what happens to the consumer.
func (r *expiryRig) nextShown(t *testing.T, standIn *sessionStandIn, frame relayedFrame) relayedFrame {
	t.Helper()
	standIn.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, r.consumers, r.sessionID, frame.seq)
	r.resume = frame.seq
	waits := r.store(t, r.inbox())
	next := standIn.receive(t, 1)[0]
	if next.seq != waits {
		t.Fatalf("UNKNOWN: the session is sent the message at %d, want the new one at %d", next.seq, waits)
	}
	r.pass(t, walkedAge)
	r.requireOwed(t, "after the walk of its next message", waits)
	return next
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

func (r *expiryRig) knownNow(t *testing.T) relayRead {
	t.Helper()
	look, err := r.relays.lookAtOneExpiry(testwait.Context(t), r.sessionID)
	if err != nil {
		t.Fatalf("ask where the consumer of %s stands: %v", r.sessionID, err)
	}
	return r.relays.expiryReadOf(r.sessionID, look)
}

func answeredOnceGone(t *testing.T, then func(t *testing.T, rig *expiryRig, read relayRead)) {
	t.Helper()
	probe := &bucketWriteProbe{}
	rig, standIn, frame := newReceivedRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.expireInACycle(t, frame.seq)
	read := rig.knownNow(t)
	rig.settleUnsaved(t, probe, frame.seq, func() { standIn.reply(frame, bus.RelayReplyDone) })
	then(t, rig, read)
	rig.requireNoLoss(t, "after the session answered the message", expiryReturn{})
}

func nothingFirst(*testing.T, *expiryRig, relayRead) {}

func writeLateJudgement(t *testing.T, rig *expiryRig, read relayRead) {
	t.Helper()
	if err := rig.relays.reconcileExpiry(testwait.Context(t), rig.sessionID, read); err != nil {
		t.Fatalf("write the judgement that read before the answer came: %v", err)
	}
}

func endRelayFirst(t *testing.T, rig *expiryRig, _ relayRead) {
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

func endRelayUnserved(t *testing.T, rig *expiryRig, _ relayRead) {
	t.Helper()
	serve := rig.closeRecords(t)
	rig.endRelay(t)
	serve()
}

// closeRecords has the listener's known-session store serve nothing until serve is called.
func (r *expiryRig) closeRecords(t *testing.T) (serve func()) {
	t.Helper()
	release := make(chan struct{})
	complete := sync.OnceFunc(func() { close(release) })
	t.Cleanup(complete)
	replaceWatcher(t, r.deps.known, "watcher", "known session store", func(kv jetstream.KeyValue) jetstream.KeyValue {
		return heldScanKV{KeyValue: kv, release: release}
	})
	if r.deps.known.Opened() {
		t.Fatal("UNKNOWN: the known-session store serves before its first read has completed")
	}
	return func() {
		t.Helper()
		complete()
		testwait.Eventually(t, "the known-session store to serve again", r.deps.known.Opened)
	}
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
	moved := rig.storeRoleMail(t)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", moved)
	return rig, moved
}

func (r *expiryRig) storeRoleMail(t *testing.T) uint64 {
	t.Helper()
	return r.storeRaw(t, r.inbox(), marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleTopicPrefix+expiryMovedRole, expiryMovedRole)))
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
	for held := range r.relays.records {
		if held.sessionID == r.sessionID {
			record = held
		}
	}
	if record == nil {
		r.relays.framesMu.Unlock()
		t.Fatalf("UNKNOWN: the listener runs no relay of %s", r.sessionID)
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

func withheldWord(frame relayedFrame) *natsgo.Msg {
	done := natsgo.NewMsg(frame.msg.Reply)
	done.Data = []byte(bus.RelayReplyDone)
	done.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
	done.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
	done.Header.Set(relayHeaderWithheld, "true")
	return done
}

func (s *sessionStandIn) withhold(frame relayedFrame) {
	s.t.Helper()
	if err := s.conn.PublishMsg(withheldWord(frame)); err != nil {
		s.t.Fatalf("answer the message at %d done, withheld: %v", frame.seq, err)
	}
}

func socketWithheldUnsaved(t *testing.T) (*expiryRig, *sessionStandIn, uint64) {
	t.Helper()
	probe := &bucketWriteProbe{}
	rig, standIn, frame := newSilentRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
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
		return rig.relays.answeredExpiry(rig.sessionID, rig.streamID(t))(session.ExpiryCandidate{Sequence: frame.seq})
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

func TestAnAnswerThatTheListenerHasNoRoomToRememberIsNotOwedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		left bool
	}{
		{"while the stream holds the messages", false},
		{"where the judgement saw that they had left the stream", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			rig.relays.doneRangesBound = 1
			first := rig.store(t, rig.inbox())
			rig.storeBeside(t)
			second := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			standIn := rig.attach(t, answerReceived)
			frames := standIn.receive(t, 2)
			rig.awaitStartJudged(t)
			rig.setClock(rig.storedAt(t, second).Add(walkedAge))
			look, err := rig.relays.lookAtOneExpiry(testwait.Context(t), rig.sessionID)
			if err != nil {
				t.Fatalf("look at the consumer: %v", err)
			}
			read := rig.relays.expiryReadOf(rig.sessionID, look)
			if waiting := expirySequences(read.Unanswered); len(waiting) != 2 {
				t.Fatalf("UNKNOWN: before the answers %v wait for one, want the messages at %d and %d", waiting, first, second)
			}
			if row.left {
				read.First = second + 1
			}
			for _, frame := range frames {
				standIn.reply(frame, bus.RelayReplyDone)
			}
			awaitAcked(t, rig.consumers, rig.sessionID, second)
			rig.awaitAnswersJudged(t)
			rig.requireOwed(t, "once the session has answered both messages")
			if rig.relays.answeredExpiry(rig.sessionID, rig.streamID(t))(session.ExpiryCandidate{Sequence: second}) {
				t.Fatalf("UNKNOWN: with room for one range the listener remembers the answer to the message at %d too", second)
			}
			if err := rig.relays.reconcileExpiry(testwait.Context(t), rig.sessionID, read); err != nil {
				t.Fatalf("write the judgement that began before the answers: %v", err)
			}
			rig.requireOwed(t, "after the judgement that began before the answers")
			if lost := expirySequences(rig.readExpiry(t, rig.sessionID).Lost); len(lost) > 0 {
				t.Fatalf("the judgement that began before the answers records %v as lost, and the session has answered both messages", lost)
			}
		})
	}
}

func TestAMessageShownInThePullThatWithheldItIsStillTold(t *testing.T) {
	t.Parallel()
	relay := expiryRelay(t)
	relay.deps.consumers.consumers.SetAckWait(answerRepeatWait)
	rig, _, frame := receivedRigOn(t, relay)
	streamID := rig.streamID(t)
	if _, last := rig.relays.expiryWithheld(rig.sessionID, session.ExpiryKey{StreamID: streamID, Sequence: frame.seq}, 1); !last {
		t.Fatalf("UNKNOWN: the message at %d came again before the listener withheld its first delivery", frame.seq)
	}
	rig.relays.framesMu.Lock()
	for record := range rig.relays.expiryRecordsLocked(rig.sessionID, streamID) {
		record.settledOn(streamID).all.add(frame.seq)
		rig.relays.withheldLocked(record, streamID, frame.seq)
	}
	rig.relays.framesMu.Unlock()
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool {
		return !rig.relays.answeredExpiry(rig.sessionID, streamID)(session.ExpiryCandidate{Sequence: frame.seq})
	}) {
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
			if settled(session.ExpiryCandidate{Sequence: frame.seq}) {
				t.Fatalf("UNKNOWN: the message at %d counts as settled while its relay waits for the answer", frame.seq)
			}
			standIn.close()
			rig.endRelay(t)
			if settled(session.ExpiryCandidate{Sequence: frame.seq}) {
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
			rig, standIn, frame := newSilentRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
			if row.ended {
				frame = rig.nextShown(t, standIn, frame)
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

func TestAWithheldMessageWhoseAcknowledgementWasLostIsToldAfterAnotherListenerShowedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		during, late bool
	}{
		{name: "with no cycle before its relay ends"},
		{name: "with a cycle before its relay ends", during: true},
		{name: "where the acknowledgement comes while the message is shown, before another listener takes over", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := expiryURL(t)
			proxy := testnats.StartProxy(t, url)
			rig, standIn, frame := silentRigOn(t, expiryRelayOn(t, before(t, url, proxy.URL())))
			acknowledgement := proxy.Withhold("", "+ACK")
			t.Cleanup(acknowledgement.Release)
			standIn.withhold(frame)
			testwait.Receive(t, "the acknowledgement of the withheld message to stand behind the proxy", acknowledgement.Held())
			rig.awaitAnswersJudged(t)
			if expiry := rig.readExpiry(t, rig.sessionID); expiry.Unsettled() {
				t.Fatalf("UNKNOWN: with the message at %d withheld and its acknowledgement lost, the record still waits for something: %s", frame.seq, mustJSON(t, expiry))
			}
			standIn.close()
			rig.endRelay(t)

			next := rig.nextListener(t)
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			shown := next.attach(t, answerReceived)
			if again := shown.receive(t, 1)[0]; again.seq != frame.seq {
				t.Fatalf("UNKNOWN: the next listener showed the message at %d, want the one at %d that was withheld before", again.seq, frame.seq)
			}
			if row.during {
				next.cycle(t, func() {})
			}
			if row.late {
				next.awaitStartJudged(t)
				acknowledgement.Release()
				awaitAcked(t, next.consumers, next.sessionID, frame.seq)
			}
			shown.close()
			next.endRelay(t)
			if row.late {
				next = next.nextListener(t)
				next.attach(t, answerReceived)
				next.awaitStartJudged(t)
			}
			next.ageOut(t, frame.seq)
			next.requireLoss(t, "after the withheld message was shown and left the stream with no answer", expiryReturn{}, frame.seq)
		})
	}
}

func TestARelayThatLosesItsConnectionForgetsWhatItWithheld(t *testing.T) {
	t.Parallel()
	rig, _, withheld := socketWithheldUnsaved(t)
	streamID := rig.streamID(t)
	settled := func() bool {
		return rig.relays.answeredExpiry(rig.sessionID, streamID)(session.ExpiryCandidate{Sequence: withheld})
	}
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

func holdRecordWrite(t *testing.T, probe *bucketWriteProbe, sessionID string) (begun <-chan struct{}, finish func()) {
	t.Helper()
	entered, writing := make(chan struct{}), make(chan struct{})
	finish = sync.OnceFunc(func() { close(writing) })
	t.Cleanup(finish)
	var held atomic.Bool
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == sessionID && held.CompareAndSwap(false, true) {
				close(entered)
				<-writing
			}
			return nil
		}
	})
	return entered, finish
}

func (r *expiryRig) awaitWorkAfterReplies(t *testing.T) {
	t.Helper()
	if !r.relays.lines.wait(testwait.Context(t)) {
		t.Fatal("UNKNOWN: the listener's work after the session's replies did not end")
	}
}

func TestAnAnswerWrittenOnceAnotherListenerHasShownTheMessage(t *testing.T) {
	t.Parallel()
	expires := func(t *testing.T, next *expiryRig, sequence uint64) {
		t.Helper()
		next.ageOut(t, sequence)
		next.requireLoss(t, "after the message that the next listener showed left the stream with no answer", expiryReturn{}, sequence)
	}
	for _, row := range []struct {
		name   string
		remade bool
		answer func(standIn *sessionStandIn, frame relayedFrame)
		then   func(t *testing.T, next *expiryRig, sequence uint64)
	}{
		{"withheld, and the message expires", false, (*sessionStandIn).withhold, expires},
		{"withheld, and the message expires on a consumer that was made again", true, (*sessionStandIn).withhold, expires},
		{"withheld, and the message comes once more", false, (*sessionStandIn).withhold, func(t *testing.T, next *expiryRig, sequence uint64) {
			t.Helper()
			last := next.nextListener(t)
			last.comeBack(t, expiryReturn{resume: &last.resume})
			if again := last.attach(t, answerReceived).collect(t, 1, answerSoon)[0]; again.seq != sequence {
				t.Fatalf("the last listener showed the message at %d, want the one at %d, which has no answer", again.seq, sequence)
			}
		}},
		{"answered, and the message expires", false, func(standIn *sessionStandIn, frame relayedFrame) { standIn.reply(frame, bus.RelayReplyDone) }, func(t *testing.T, next *expiryRig, sequence uint64) {
			t.Helper()
			next.ageOut(t, sequence)
			next.requireNoLoss(t, "after the session answered the message to the first listener", expiryReturn{})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay, probe := expiryRelay(t), &bucketWriteProbe{}
			relay.relays.clock = clocktest.New(time.Now())
			rig, standIn, frame := silentRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
			begun, finish := holdRecordWrite(t, probe, rig.sessionID)
			row.answer(standIn, frame)
			testwait.Receive(t, "the first listener's write to begin", begun)
			standIn.close()
			rig.endRelay(t)
			if row.remade {
				rig.removeConsumer(t)
			}

			next := rig.nextListener(t)
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			shown := next.attach(t, answerReceived)
			if again := shown.receive(t, 1)[0]; again.seq != frame.seq {
				t.Fatalf("UNKNOWN: the next listener showed the message at %d, want the one at %d", again.seq, frame.seq)
			}
			next.awaitStartJudged(t)
			finish()
			rig.awaitWorkAfterReplies(t)
			shown.close()
			next.endRelay(t)
			row.then(t, next, frame.seq)
		})
	}
}

func deliveredTwice(t *testing.T, options ...session.KnownSessionsOption) (rig *expiryRig, standIn *sessionStandIn, first, second relayedFrame) {
	t.Helper()
	rig = expiryRigOn(t, expiryRelay(t), options...)
	rig.join(t, expirySession)
	mail := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before the first delivery", mail)
	rig.setClock(rig.storedAt(t, mail).Add(agedMailLife - time.Second))
	rig.storeBeside(t)
	rig.relays.receiptWait = time.Minute
	standIn = rig.attach(t, nil)
	first = standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, rig.sessionID)
	rig.comeBack(t, expiryReturn{epoch: "epoch-2"})
	second = standIn.receive(t, 1)[0]
	if first.seq != mail || second.seq != mail || first.msg.Reply == second.msg.Reply {
		t.Fatalf("UNKNOWN: the session was sent the messages at %d and %d for the replies %s and %s, want two deliveries of the one at %d", first.seq, second.seq, first.msg.Reply, second.msg.Reply, mail)
	}
	return rig, standIn, first, second
}

func twiceShown(t *testing.T, options ...session.KnownSessionsOption) (rig *expiryRig, standIn *sessionStandIn, first, second relayedFrame) {
	t.Helper()
	rig, standIn, first, second = deliveredTwice(t, options...)
	standIn.reply(second, bus.RelayReplyReceived)
	rig.awaitStartJudged(t)
	return rig, standIn, first, second
}

func (r *expiryRig) takeWord(t *testing.T, word *natsgo.Msg) {
	t.Helper()
	r.relays.onReply(word)
	r.awaitWorkAfterReplies(t)
}

func TestALateWordOnAnEarlierDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		word func(first relayedFrame) *natsgo.Msg
		told bool
	}{
		{"none", nil, true},
		{"withheld", withheldWord, true},
		{"answered", doneWord, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _, first, _ := twiceShown(t)
			if row.word != nil {
				rig.takeWord(t, row.word(first))
			}
			rig.ageOut(t, first.seq)
			awaitAcked(t, rig.consumers, rig.sessionID, first.seq)
			if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
				t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
			}
			back := expiryReturn{epoch: "epoch-2"}
			if row.told {
				rig.requireLoss(t, "after the second delivery expired with no answer", back, first.seq)
			} else {
				rig.requireNoLoss(t, "after the session answered the first delivery", back)
			}
		})
	}
}

func TestALateWithholdingIsNoAnswerForAJudgementUnderWay(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig, _, first, _ := twiceShown(t, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.ageOut(t, first.seq)
	read := rig.knownNow(t)
	if len(read.Unanswered) != 1 || read.Unanswered[0].Sequence != first.seq || read.First <= first.seq {
		t.Fatalf("UNKNOWN: the listener knows %+v, want the message at %d gone with no answer", read, first.seq)
	}
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				return errAnswerNotStored
			}
			return nil
		}
	})
	rig.takeWord(t, withheldWord(first))
	probe.set(func() { probe.beforeSend = nil })
	rig.requireOwed(t, "before the judgement is written", first.seq)
	writeLateJudgement(t, rig, read)
	rig.requireLoss(t, "after the second delivery expired with no answer", expiryReturn{epoch: "epoch-2"}, first.seq)
}

func TestAMessageWithheldAtItsLastDeliveryIsNoLoss(t *testing.T) {
	t.Parallel()
	rig, standIn, _, second := deliveredTwice(t)
	rig.awaitStartJudged(t)
	standIn.withhold(second)
	awaitAcked(t, rig.consumers, rig.sessionID, second.seq)
	rig.requireOwed(t, "with the last delivery withheld")
	rig.ageOut(t, second.seq)
	rig.requireNoLoss(t, "after the message left the stream", expiryReturn{epoch: "epoch-2"})
}

func withheldLate(t *testing.T, behindOwed bool) (rig *expiryRig, mail []uint64, acknowledgement *testnats.Withheld) {
	t.Helper()
	url := expiryURL(t)
	proxy := testnats.StartProxy(t, url)
	rig = expiryRigOn(t, expiryRelayOn(t, before(t, url, proxy.URL())))
	rig.join(t, expirySession)
	if behindOwed {
		mail = append(mail, rig.store(t, rig.inbox()))
		rig.pass(t, walkedAge)
		rig.requireOwed(t, "after the walk", mail...)
	}
	rig.relays.receiptWait = time.Minute
	standIn := rig.attach(t, nil)
	if behindOwed {
		standIn.reply(standIn.receive(t, 1)[0], bus.RelayReplyReceived)
	}
	mail = append(mail, rig.store(t, rig.inbox()))
	withheld := standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	acknowledgement = proxy.Withhold("", "+ACK")
	t.Cleanup(acknowledgement.Release)
	standIn.withhold(withheld)
	testwait.Receive(t, "the acknowledgement of the withheld message to stand behind the proxy", acknowledgement.Held())
	standIn.close()
	rig.endRelay(t)
	return rig, mail, acknowledgement
}

func (r *expiryRig) makeConsumerAgain(t *testing.T) {
	t.Helper()
	if _, err := r.deps.consumers.consumers.Delete(testwait.Context(t), r.sessionID, nil); err != nil {
		t.Fatalf("remove the consumer of %s as a listener does: %v", r.sessionID, err)
	}
}

func (r *expiryRig) attachAgain(t *testing.T, handedOut ...uint64) (*sessionStandIn, []relayedFrame) {
	t.Helper()
	shown := r.attach(t, answerReceived)
	frames := shown.receive(t, len(handedOut))
	requireSequences(t, frames, handedOut...)
	r.awaitStartJudged(t)
	return shown, frames
}

func refuseWritesOf(sessionID string) func(kind, key string) error {
	return func(_, key string) error {
		if key == sessionID {
			return errAnswerNotStored
		}
		return nil
	}
}

func TestAYoungWithheldMessageAnotherListenerShowedIsTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		crashes, remade bool
	}{
		{name: "and its listener ended"},
		{name: "and its listener crashed", crashes: true},
		{name: "on a consumer that was made again", remade: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, mail, acknowledgement := withheldLate(t, false)
			probe := &bucketWriteProbe{}
			next := rig.nextListener(t, session.WithKnownSessionBucketWrap(probe.wrap))
			if row.remade {
				next.makeConsumerAgain(t)
			}
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			shown, _ := next.attachAgain(t, mail...)
			if row.crashes {
				probe.set(func() { probe.beforeSend = refuseWritesOf(next.sessionID) })
			}
			acknowledgement.Release()
			awaitAcked(t, next.consumers, next.sessionID, mail[0])
			shown.close()
			next.endRelay(t)
			if row.crashes {
				next = next.nextListener(t)
			}
			next.storeBeside(t)
			next.pass(t, walkedAge)
			next.ageOut(t, mail[0])
			next.requireLoss(t, "after the young message that was shown again left the stream with no answer", expiryReturn{}, mail[0])
		})
	}
}

func TestAWithheldMessageBehindAnOlderOneThatAnotherListenerShowedIsTold(t *testing.T) {
	t.Parallel()
	rig, mail, acknowledgement := withheldLate(t, true)
	older, withheld := mail[0], mail[1]
	next := rig.nextListener(t)
	next.comeBack(t, expiryReturn{resume: &rig.resume})
	shown, frames := next.attachAgain(t, mail...)
	next.requireOwed(t, "with both messages shown again", mail...)
	acknowledgement.Release()
	awaitAckState(t, next.consumers, next.sessionID, 1, older-1)
	shown.reply(frames[0], bus.RelayReplyDone)
	awaitAcked(t, next.consumers, next.sessionID, withheld)
	next.awaitWorkAfterReplies(t)
	shown.close()
	next.endRelay(t)
	next.requireOwed(t, "with the older message answered", withheld)
	next.storeBeside(t)
	next.ageOut(t, withheld)
	next.requireLoss(t, "after the message behind the answered one left the stream with no answer", expiryReturn{}, withheld)
}

func (r *expiryRig) attachReading(t *testing.T, handedOut uint64) *sessionStandIn {
	t.Helper()
	ctx, streamID := testwait.Context(t), r.streamID(t)
	return r.attach(t, func(frame relayedFrame) []string {
		if frame.seq <= handedOut {
			record, _, err := r.deps.known.Read(ctx, r.sessionID)
			if err != nil || !record.Expiry.Owes(session.ExpiryKey{StreamID: streamID, Sequence: frame.seq}) {
				t.Errorf("the session is shown the message at %d again, and its record does not owe it (%v)", frame.seq, err)
			}
		}
		return answerReceived(frame)
	})
}

func (p *bucketWriteProbe) stored(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	stored := 0
	for _, attempt := range p.attempts {
		if attempt.write.key == key && attempt.outcome == "answered" {
			stored++
		}
	}
	return stored
}

func TestAMessageHandedOutBeforeIsMarkedShownSettledAndAcknowledgedInThatOrder(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	standIn := rig.attach(t, answerReceived)
	handedOut := rig.store(t, rig.inbox())
	standIn.receive(t, 1)
	rig.awaitStartJudged(t)
	standIn.close()
	rig.endRelay(t)

	probe := &bucketWriteProbe{}
	next := rig.nextListener(t, session.WithKnownSessionBucketWrap(probe.wrap))
	next.comeBack(t, expiryReturn{resume: &rig.resume})
	before := probe.stored(next.sessionID)
	shown := next.attachReading(t, handedOut)
	frame := shown.receive(t, 1)[0]
	next.awaitStartJudged(t)
	if writes := probe.stored(next.sessionID) - before; frame.seq != handedOut || writes != 1 {
		t.Fatalf("with the message at %d shown the record was written %d times, want the one at %d and one mark", frame.seq, writes, handedOut)
	}
	ctx := testwait.Context(t)
	var waiting atomic.Int64
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key != next.sessionID {
				return nil
			}
			info, err := next.consumers.Info(ctx, next.sessionID)
			if err == nil {
				waiting.Store(int64(info.NumAckPending))
			}
			return err
		}
	})
	shown.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, next.consumers, next.sessionID, handedOut)
	next.awaitWorkAfterReplies(t)
	if writes := probe.stored(next.sessionID) - before; writes != 2 || waiting.Load() != 1 {
		t.Fatalf("with the message answered the record was written %d times, the last time with %d messages not acknowledged, want 2 and 1", writes, waiting.Load())
	}
	next.requireOwed(t, "with the message answered")
}

func TestOnlyMailHandedOutBeforeCostsAWrite(t *testing.T) {
	t.Parallel()
	const limit = 16
	for _, unanswered := range []int{0, 40} {
		t.Run(fmt.Sprintf("unanswered=%d", unanswered), func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			answer := answerReceived
			if unanswered == 0 {
				answer = answerDone
			}
			standIn := rig.attach(t, answer)
			var last uint64
			for range max(unanswered, 1) {
				last = rig.store(t, rig.inbox())
			}
			standIn.receive(t, max(unanswered, 1))
			if unanswered == 0 {
				awaitAcked(t, rig.consumers, rig.sessionID, last)
			}
			rig.awaitStartJudged(t)
			standIn.close()
			rig.endRelay(t)

			probe := &bucketWriteProbe{}
			next := rig.nextListener(t, session.WithKnownSessionBucketWrap(probe.wrap))
			if unanswered > 0 {
				next.deps.consumers.consumers.SetMaxAckPending(limit)
				next.makeConsumerAgain(t)
			}
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			before := probe.stored(next.sessionID)
			shown := next.attachReading(t, last)
			for left := unanswered; left > 0; left -= limit {
				frames := shown.receive(t, min(left, limit))
				if marks := probe.stored(next.sessionID) - before; left == unanswered && (marks < 1 || marks >= limit) {
					t.Errorf("before the session answers one of the first %d messages the record was written %d times, want at least 1 and fewer than one for each", limit, marks)
				}
				for _, frame := range frames {
					shown.reply(frame, bus.RelayReplyDone)
				}
			}
			awaitAcked(t, next.consumers, next.sessionID, last)
			next.awaitStartJudged(t)
			next.awaitWorkAfterReplies(t)
			settled := probe.stored(next.sessionID)
			if writes := settled - before; writes > 2*unanswered {
				t.Errorf("%d messages that were handed out before cost %d writes of the record, want at most one mark and one answer for each", unanswered, writes)
			}

			for range 3 {
				last = rig.store(t, rig.inbox())
			}
			for _, frame := range shown.receive(t, 3) {
				shown.reply(frame, bus.RelayReplyDone)
			}
			awaitAcked(t, next.consumers, next.sessionID, last)
			next.awaitWorkAfterReplies(t)
			if writes := probe.stored(next.sessionID) - settled; writes != 0 {
				t.Errorf("3 messages that were handed out for the first time cost %d writes of the record, want none", writes)
			}
		})
	}
}

func TestYoungMailCostsNoMark(t *testing.T) {
	t.Parallel()
	const young = 40
	for _, remade := range []bool{false, true} {
		t.Run(fmt.Sprintf("remade=%t", remade), func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			var last uint64
			for range young {
				last = rig.store(t, rig.inbox())
			}
			if remade {
				rig.makeConsumerAgain(t)
				rig.comeBack(t, expiryReturn{resume: &rig.resume})
			}
			before := probe.stored(rig.sessionID)
			rig.attach(t, answerDone).receive(t, young)
			awaitAcked(t, rig.consumers, rig.sessionID, last)
			rig.awaitStartJudged(t)
			rig.awaitWorkAfterReplies(t)
			if writes := probe.stored(rig.sessionID) - before; writes != 0 {
				t.Errorf("%d young messages that were handed out for the first time cost %d writes of the record, want none", young, writes)
			}
		})
	}
}

func failRecordWrites(t *testing.T, probe *bucketWriteProbe, sessionID string) (begun <-chan struct{}, finish func()) {
	t.Helper()
	failed, refuse := make(chan struct{}), refuseWritesOf(sessionID)
	fail := sync.OnceFunc(func() { close(failed) })
	probe.set(func() {
		probe.beforeSend = func(kind, key string) error {
			err := refuse(kind, key)
			if err != nil {
				fail()
			}
			return err
		}
	})
	return failed, func() { probe.set(func() { probe.beforeSend = nil }) }
}

func TestMailHandedOutBeforeWaitsForItsMark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(t *testing.T, probe *bucketWriteProbe, sessionID string) (begun <-chan struct{}, finish func())
	}{
		{"while its write is on its way", holdRecordWrite},
		{"while its write fails", failRecordWrites},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			standIn := rig.attach(t, answerReceived)
			mail := []uint64{rig.store(t, rig.inbox()), rig.store(t, rig.inbox())}
			standIn.receive(t, len(mail))
			rig.awaitStartJudged(t)
			standIn.close()
			rig.endRelay(t)
			behind := rig.store(t, rig.inbox())

			probe := &bucketWriteProbe{}
			next := rig.nextListener(t, session.WithKnownSessionBucketWrap(probe.wrap))
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			begun, finish := row.hold(t, probe, next.sessionID)
			shown := next.attachReading(t, mail[1])
			testwait.Receive(t, "the write of the marks to begin", begun)
			shown.none(t, 500*time.Millisecond)
			finish()
			requireSequences(t, shown.receive(t, len(mail)+1), append(mail, behind)...)
		})
	}
}

const unmarkedMailLine = "session relay could not record as owed to the session the messages that it is about to show again; restarting at the ack floor"

// shownUnserved has the session's next listener show it two messages that it was handed before and one behind them while
// the known-session store is not open. The session answers the first one. serve opens the store.
func shownUnserved(t *testing.T) (next *expiryRig, shown *sessionStandIn, frames []relayedFrame, serve func()) {
	t.Helper()
	rig := newExpiryRig(t)
	standIn := rig.attach(t, answerReceived)
	mail := []uint64{rig.store(t, rig.inbox()), rig.store(t, rig.inbox())}
	standIn.receive(t, len(mail))
	rig.awaitStartJudged(t)
	standIn.close()
	rig.endRelay(t)
	mail = append(mail, rig.store(t, rig.inbox()))

	next = rig.nextListener(t)
	next.relays.nakDelay = 20 * time.Millisecond
	next.comeBack(t, expiryReturn{resume: &rig.resume})
	serve = next.closeRecords(t)
	shown = next.attach(t, answerReceived)
	testwait.Eventually(t, "the session's mail to go out, or its relay to hold it back", func() bool {
		for len(shown.frames) > 0 {
			frames = append(frames, <-shown.frames)
		}
		return len(frames) >= len(mail) || len(linesIn(next.harness.logs.String(), unmarkedMailLine, nil)) > 0
	})
	requireSequences(t, frames, mail...)
	next.awaitStartJudged(t)
	shown.reply(frames[0], bus.RelayReplyDone)
	awaitAckState(t, next.consumers, next.sessionID, len(mail)-1, mail[0])
	return next, shown, frames, serve
}

func TestMailShownWhileTheRecordsAreNotOpenIsOwedOnceTheyAre(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		writes func(t *testing.T, next *expiryRig, shown *sessionStandIn, frame relayedFrame)
	}{
		{"by its next delivery", func(t *testing.T, _ *expiryRig, shown *sessionStandIn, frame relayedFrame) {
			shown.reply(frame, bus.RelayReplyNak)
			requireSequences(t, shown.receive(t, 1), frame.seq)
		}},
		{"by the next cycle", func(t *testing.T, next *expiryRig, _ *sessionStandIn, _ relayedFrame) {
			next.pass(t, 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			next, shown, frames, serve := shownUnserved(t)
			waits := frames[1]
			serve()
			row.writes(t, next, shown, waits)
			if owed := next.readExpiry(t, next.sessionID).Owed; len(owed) != 1 || owed[0].Sequence != waits.seq || owed[0].Shown == nil {
				t.Fatalf("with the store open again the record owes %+v, want the message at %d alone, as one that was shown again", owed, waits.seq)
			}
			if late := next.lateMail(); len(late) != 0 {
				t.Fatalf("with its mark on the record the relay still has to write the marks of %v, want none", late)
			}
		})
	}
}

func (r *expiryRig) lateMail() []uint64 {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	var late []uint64
	for record := range r.relays.records {
		late = append(late, expirySequences(record.expiry.progress.Late())...)
	}
	return late
}

func TestAnAnswerTakesAMessageWithALateMarkOffForGood(t *testing.T) {
	t.Parallel()
	next, shown, frames, serve := shownUnserved(t)
	serve()
	next.pass(t, 0)
	next.requireOwed(t, "in the first cycle with the store open", frames[1].seq)
	shown.reply(frames[1], bus.RelayReplyDone)
	awaitAckState(t, next.consumers, next.sessionID, 1, frames[1].seq)
	next.requireOwed(t, "once the session has answered the message")
	next.pass(t, 0)
	next.requireOwed(t, "in the cycle after the answer")
}

func TestAnAnswerThatCameWhileTheRecordsWereNotOpenIsWrittenOnceTheyAre(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	standIn := rig.attach(t, answerReceived)
	mail := rig.store(t, rig.inbox())
	standIn.receive(t, 1)
	rig.awaitStartJudged(t)
	standIn.close()
	rig.endRelay(t)

	probe := &bucketWriteProbe{}
	next := rig.nextListener(t, session.WithKnownSessionBucketWrap(probe.wrap))
	next.comeBack(t, expiryReturn{resume: &rig.resume})
	shown, frames := next.attachAgain(t, mail)
	next.requireOwed(t, "with the message shown again", mail)
	serve := next.closeRecords(t)
	shown.reply(frames[0], bus.RelayReplyDone)
	awaitAcked(t, next.consumers, next.sessionID, mail)
	shown.close()
	next.endRelay(t)
	serve()
	next.requireOwed(t, "with the message answered while the records were not open", mail)
	before := probe.stored(next.sessionID)
	next.pass(t, 0)
	next.pass(t, 0)
	if writes := probe.stored(next.sessionID) - before; writes != 1 {
		t.Errorf("in two cycles with the records open again the record was written %d times, want once, for the answer", writes)
	}

	last := next.nextListener(t)
	last.storeBeside(t)
	last.ageOut(t, mail)
	last.requireNoLoss(t, "after the answered message left the stream", expiryReturn{})
}

func TestAMessageThatExpiresWhileTheRecordsAreNotOpenIsLostOnceTheyAre(t *testing.T) {
	t.Parallel()
	next, _, frames, serve := shownUnserved(t)
	expires := frames[1].seq
	next.ageOut(t, expires)
	serve()
	next.pass(t, 0)
	lost := expirySequences(next.readExpiry(t, next.sessionID).Lost)
	if slices.Sort(lost); !slices.Equal(slices.Compact(lost), []uint64{expires}) {
		t.Fatalf("with the store open again the record holds the losses at %v, want the message at %d alone", lost, expires)
	}
}

const shownAgainLine = "session relay does not acknowledge a message that the host withheld from the session, since it has been shown again; the answer to its last delivery settles it"

func TestAWithholdingDoesNotAcknowledgeALaterDeliveryOfTheSamePull(t *testing.T) {
	t.Parallel()
	relay := expiryRelay(t)
	met := countOutcomes(relay)
	relay.deps.consumers.consumers.SetAckWait(answerRepeatWait)
	rig := expiryRigOn(t, relay)
	rig.join(t, expirySession)
	rig.relays.receiptWait = time.Minute
	standIn := rig.attach(t, nil)
	rig.store(t, rig.inbox())
	first := standIn.receive(t, 1)[0]
	standIn.reply(first, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, rig.sessionID, first.seq)
	young := rig.store(t, rig.inbox())
	frames := standIn.receive(t, 2)
	if frames[0].seq != young || frames[1].seq != young {
		t.Fatalf("UNKNOWN: the session was sent the messages at %d and %d, want two deliveries of the one at %d", frames[0].seq, frames[1].seq, young)
	}
	standIn.withhold(frames[0])
	if !testwait.Holds(answerSoon, testwait.Poll, func() bool {
		return len(linesIn(rig.harness.logs.String(), shownAgainLine, map[string]any{"stream_seq": float64(young)})) > 0 &&
			rig.sessionConsumer(t, rig.sessionID).NumAckPending == 1
	}) {
		t.Fatalf("%s after the host withheld the first of two deliveries, %d messages wait for an answer, want the one that was shown again", answerSoon, rig.sessionConsumer(t, rig.sessionID).NumAckPending)
	}
	rig.takeWord(t, doneWord(frames[1]))
	requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeRefused): 1, outcomeSeries(outcomeDone): 2})
}

func TestAWithholdingOnTheRecordOutlastsAnEarlierJudgement(t *testing.T) {
	t.Parallel()
	rig, standIn, frame := newSilentRig(t)
	disconnected, goesOn := make(chan struct{}, 1), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(goesOn) })
	t.Cleanup(goOn)
	rig.relays.beforeReconnectWait = func(string) {
		select {
		case disconnected <- struct{}{}:
		default:
		}
		<-goesOn
	}
	read := rig.knownNow(t)
	if len(read.Unanswered) != 1 || read.Unanswered[0].Sequence != frame.seq || read.First > frame.seq {
		t.Fatalf("UNKNOWN: the listener knows %+v, want the message at %d stored with no answer", read, frame.seq)
	}
	standIn.withhold(frame)
	awaitAcked(t, rig.consumers, rig.sessionID, frame.seq)
	rig.awaitAnswersJudged(t)
	rig.requireOwed(t, "with the withholding on the record")
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	testwait.Receive(t, "the relay to lose its connection", disconnected)
	writeLateJudgement(t, rig, read)
	rig.requireOwed(t, "once the judgement that read before the withholding is written")
	goOn()
	rig.ageOut(t, frame.seq)
	rig.requireNoLoss(t, "after the withheld message left the stream", expiryReturn{})
}

func TestTheAnswersOfASessionThatRunsHereNoMoreAreLetGo(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig, standIn, frame := newReceivedRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.settleUnsaved(t, probe, frame.seq, func() { standIn.reply(frame, bus.RelayReplyDone) })
	standIn.close()
	rig.endRelay(t)
	kept := func() int {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		return len(rig.relays.leftAnswers)
	}
	if kept() != 1 {
		t.Fatalf("UNKNOWN: with the answer's write failed the listener keeps the answers of %d sessions, want 1", kept())
	}
	next := rig.nextListener(t)
	next.attach(t, answerReceived)
	answered := session.ExpiryKey{StreamID: rig.streamID(t), Sequence: frame.seq}
	testwait.Eventually(t, "the listener that took over to judge the record by the consumer", func() bool {
		record, held := rig.deps.known.Get(rig.sessionID)
		return held && !record.Expiry.Owes(answered)
	})
	rig.requireOwed(t, "after the listener that took over judged the record")
	rig.cycle(t, func() {})
	if kept() != 0 {
		t.Errorf("with no relay and nothing owed the listener still keeps the answers of %d sessions, want none", kept())
	}
}

// A store that has not found its bucket names no session. That is not a record that owes nothing.
func TestAMissingRecordBucketLetsNoAnswerGo(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	missing, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, url), session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(missing.StopWatch)
	if !missing.BucketMissing() {
		t.Fatal("UNKNOWN: the store did not find its bucket missing")
	}
	const streamID, answered = "stream", uint64(3)
	relays := &sessionRelays{doneRangesBound: 1}
	relays.cfg.known = missing
	settled := seqRanges{{first: answered, last: answered}}
	record := &relayRecord{sessionID: expirySession, done: map[string]*settledRanges{
		streamID: {answered: slices.Clone(settled), taken: slices.Clone(settled)},
	}}
	relays.leaveAnswersLocked(record)
	if left := relays.leftAnswers[expirySession][streamID]; !left.contains(answered) {
		t.Errorf("as its relay ended the listener kept the answers %v, want the one at %d", left, answered)
	}
	relays.dropPassedLocked(record, streamID, answered)
	if taken := record.done[streamID].taken; !taken.contains(answered) {
		t.Errorf("once the consumer passed the message the relay holds the taken messages %v, want the one at %d", taken, answered)
	}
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
		return answered(session.ExpiryCandidate{Sequence: first}) && answered(session.ExpiryCandidate{Sequence: second})
	})
	rig.awaitAnswersJudged(t)
	expiry := rig.readExpiry(t, rig.sessionID)
	t.Logf("zz after both answers the record has lost %+v and open sets %+v", expiry.Lost, expiry.Open)
	rig.requireNoLoss(t, "after the session answered both messages, which had left the stream", expiryReturn{})
}
