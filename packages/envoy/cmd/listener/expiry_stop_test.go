//go:build testhooks

package main

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type expiryStopRig struct {
	*expiryRig
	known   *bucketWriteProbe
	stream  string
	standIn *sessionStandIn
}

func newExpiryStopRig(t *testing.T) *expiryStopRig {
	t.Helper()
	return newExpiryStopRigOver(t, expiryRelay(t))
}

func newExpiryStopRigOver(t *testing.T, relay *relayRig) *expiryStopRig {
	t.Helper()
	r := &expiryStopRig{known: &bucketWriteProbe{}}
	r.expiryRig = expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(r.known.wrap))
	r.join(t, expirySession)
	r.stream = r.streamID(t)
	return r
}

func (r *expiryStopRig) handOver(t *testing.T, owed ...uint64) []relayedFrame {
	t.Helper()
	r.pass(t, walkedAge)
	r.requireOwed(t, "before its relay starts", owed...)
	r.standIn = r.attach(t, answerReceived)
	frames := r.standIn.receive(t, 2)
	r.awaitStartJudged(t)
	return frames
}

func (r *expiryStopRig) answerUnrecorded(t testing.TB, frame relayedFrame) {
	t.Helper()
	held := hookOf(r.known, &r.known.beforeSend)
	var refused atomic.Bool
	r.known.set(func() {
		r.known.beforeSend = func(_, key string) error {
			if key == r.sessionID && refused.CompareAndSwap(false, true) {
				return errWalkEnded
			}
			return nil
		}
	})
	r.standIn.reply(frame, bus.RelayReplyDone)
	testwait.Eventually(t, "the write of the session's answer to fail", refused.Load)
	r.known.set(func() { r.known.beforeSend = held })
}

func (r *expiryStopRig) endRelay(t testing.TB) {
	t.Helper()
	r.relays.setOwned(false)
	testwait.Eventually(t, "the session's relay to end", func() bool { return r.relays.expiryRelay(r.sessionID, r.stream) == nil })
}

func (r *expiryStopRig) awaitRecords(t *testing.T, want ...*relayRecord) {
	t.Helper()
	testwait.Eventually(t, "only the relays of the test's own to stand", func() bool {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		for record := range r.relays.records {
			if !slices.Contains(want, record) {
				return false
			}
		}
		return len(r.relays.records) == len(want)
	})
}

func (r *expiryStopRig) unregister(t testing.TB) {
	t.Helper()
	if err := r.deps.sessions.Delete(testwait.Context(t), r.sessionID); err != nil {
		t.Fatalf("delete the session's registration: %v", err)
	}
}

func (r *expiryStopRig) atTheQuestion(t *testing.T, step func(t testing.TB)) (reached func() bool) {
	t.Helper()
	var asked atomic.Bool
	r.deps.consumers.consumers.SetInfoFault(func(string) error {
		if asked.CompareAndSwap(false, true) {
			return callbackStep(t, step)
		}
		return nil
	})
	return asked.Load
}

func (r *expiryStopRig) relayBeside(t *testing.T, waiting ...uint64) *relayRecord {
	t.Helper()
	info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	progress := session.StartExpiryProgress(bus.SessionPosition{StreamID: r.stream, Created: info.Created, Start: info.Config.OptStartSeq}, time.Time{}, nil)
	record := &relayRecord{id: "relay-beside", sessionID: r.sessionID, ending: true, expiry: relayExpiry{streamID: r.stream, progress: progress}}
	r.take(t, record, waiting...)
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	if r.relays.records == nil {
		r.relays.records = map[*relayRecord]struct{}{}
	}
	r.relays.records[record] = struct{}{}
	return record
}

func (r *expiryStopRig) take(t *testing.T, record *relayRecord, waiting ...uint64) {
	t.Helper()
	known, _ := r.deps.known.Get(r.sessionID)
	if known.Expiry == nil || len(known.Expiry.Owed) == 0 {
		t.Fatalf("UNKNOWN: the session's record owes nothing: %+v", known.Expiry)
	}
	message := known.Expiry.Owed[0]
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for i, sequence := range waiting {
		message.Sequence = sequence
		record.expiry.progress.Take(message, uint64(i+1))
	}
}

func (r *expiryStopRig) answer(record *relayRecord, sequence uint64) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	r.relays.settleLocked(record, &relayIdentity{key: relayIdentityKey{streamID: r.stream, seq: sequence}})
	r.relays.expiryAnsweredLocked(record, session.ExpiryKey{StreamID: r.stream, Sequence: sequence})
}

func (r *expiryStopRig) answersAndEnds(record *relayRecord, sequence uint64) {
	r.answer(record, sequence)
	r.finishBeside(record)
}

func (r *expiryStopRig) whileTheStopWrites(t *testing.T, step func()) (wrote bool) {
	t.Helper()
	var writes atomic.Bool
	reached, stepped, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.known.set(func() {
		r.known.beforeSend = func(_, key string) error {
			if key == r.sessionID && writes.CompareAndSwap(false, true) {
				close(reached)
				<-stepped
			}
			return nil
		}
	})
	go func() {
		defer close(stopped)
		r.judgeStop(t)
	}()
	defer func() {
		close(stepped)
		testwait.Receive(t, "the stop's judgement to end", stopped)
	}()
	select {
	case <-reached:
		step()
		return true
	case <-stopped:
		writes.Store(true)
		return false
	}
}

func (r *expiryStopRig) damageRecord(t testing.TB) {
	t.Helper()
	bucket, err := r.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if _, err := bucket.Put(r.sessionID, []byte(`{"chunked":{}}`)); err != nil {
		t.Fatalf("damage the session's record: %v", err)
	}
}

func (r *expiryStopRig) finishBeside(record *relayRecord) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	r.relays.finishLocked(record)
}

func (r *expiryStopRig) requireRecord(t *testing.T, when string, stopped bool, owed ...uint64) {
	t.Helper()
	record := r.readExpiry(t, r.sessionID)
	got := expirySequences(record.Owed)
	slices.Sort(got)
	if record.Stopped != stopped || !slices.Equal(got, owed) {
		t.Fatalf("%s: the session is owed %v with a stop recorded: %t, want %v and %t: %+v", when, got, record.Stopped, owed, stopped, record)
	}
}

func (r *expiryStopRig) requireAnswerTaken(t *testing.T, answered uint64) {
	t.Helper()
	if record := r.readExpiry(t, r.sessionID); !record.Stopped || slices.Contains(expirySequences(record.Owed), answered) {
		t.Fatalf("the session answered the message at %d, and its record has a stop: %t, and owes it %v", answered, record.Stopped, expirySequences(record.Owed))
	}
}

func (r *expiryStopRig) requireToldOf(t *testing.T, lost, answered uint64) {
	t.Helper()
	r.ageOut(t, max(lost, answered))
	answer := r.comeBack(t, expiryReturn{resume: &r.resume, confirms: true})
	if !answer.gap || answer.key == nil {
		t.Fatalf("after the message at %d is lost, the return tells no gap with a key: %s", lost, answer.raw)
	}
	named := r.reported(t, r.sessionID, *answer.key)
	if !slices.ContainsFunc(r.lossKeys(t, lost), func(want session.ExpiryKey) bool { return slices.Contains(named, want) }) {
		t.Fatalf("the notice names %+v, want the lost message at %d", named, lost)
	}
	if slices.Contains(named, session.ExpiryKey{StreamID: r.stream, Sequence: answered}) {
		t.Fatalf("the notice names %+v, and the session answered the message at %d", named, answered)
	}
}

func TestAStopKeepsWhatARelaySawTheSessionAnswer(t *testing.T) {
	t.Parallel()
	t.Run("and the relay ends after the question", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
		r.answerUnrecorded(t, r.handOver(t, read)[0])
		awaitAckState(t, r.consumers, r.sessionID, 1, read)
		r.requireRecord(t, "before the stop", false, read)
		reached := r.atTheQuestion(t, func(t testing.TB) {
			r.unregister(t)
			r.endRelay(t)
		})
		r.judgeStop(t)
		if !reached() {
			t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
		}
		r.requireRecord(t, "after the stop", true, lost)
		r.requireToldOf(t, lost, read)
	})
	t.Run("above a message that still waits, and the relay ends after the question", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		lost, read := r.store(t, r.inbox()), r.storeProjectMail(t, "INFRA")
		r.answerUnrecorded(t, r.handOver(t, lost, read)[1])
		awaitAckState(t, r.consumers, r.sessionID, 1, 0)
		r.requireRecord(t, "before the stop", false, lost, read)
		reached := r.atTheQuestion(t, func(t testing.TB) {
			r.unregister(t)
			r.endRelay(t)
		})
		r.judgeStop(t)
		if !reached() {
			t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
		}
		r.requireRecord(t, "after the stop", true, lost)
		r.requireToldOf(t, lost, read)
	})
	t.Run("and an older relay still lists the message, and the one that saw the answer is gone", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
		r.pass(t, walkedAge)
		older := r.relayBeside(t, read, lost)
		r.answerUnrecorded(t, r.handOver(t, read)[0])
		awaitAckState(t, r.consumers, r.sessionID, 1, read)
		r.unregister(t)
		r.relays.setOwned(false)
		r.awaitRecords(t, older)
		r.requireRecord(t, "before the stop", false, read)
		r.judgeStop(t)
		r.requireRecord(t, "after the stop", true, lost)
		r.finishBeside(older)
		r.requireToldOf(t, lost, read)
	})
	t.Run("as the record is written, and the relay ends then", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
		r.pass(t, walkedAge)
		r.requireOwed(t, "before the stop", read)
		r.unregister(t)
		record := r.relayBeside(t, read, lost)
		var written atomic.Bool
		r.known.set(func() {
			r.known.beforeSend = func(_, key string) error {
				if key == r.sessionID && written.CompareAndSwap(false, true) {
					r.answersAndEnds(record, read)
				}
				return nil
			}
		})
		r.judgeStop(t)
		if !written.Load() {
			t.Fatal("UNKNOWN: the stop wrote no record")
		}
		r.requireAnswerTaken(t, read)
		r.requireToldOf(t, lost, read)
	})
	for _, row := range []struct {
		name     string
		err      error
		gone     bool
		repaired bool
	}{
		{"as the consumer is deleted", nil, true, false},
		{"as the consumer's delete fails", errWalkEnded, false, false},
		{"after the delete, while the listener looks for a new registration", nil, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", read)
			r.unregister(t)
			record := r.relayBeside(t, read, lost)
			var sent atomic.Bool
			var judged session.KnownSession
			r.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
				if sent.CompareAndSwap(false, true) {
					judged, _ = r.deps.known.Get(r.sessionID)
					if !row.repaired {
						r.answersAndEnds(record, read)
					}
				}
				return row.err
			})
			if row.repaired {
				r.deps.consumers.beforeDeleteRepair = func(string) { r.answersAndEnds(record, read) }
			}
			gone := r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil)
			if !sent.Load() || gone != row.gone {
				t.Fatalf("UNKNOWN: the consumer's delete was sent: %t, and the consumer is gone: %t, want %t", sent.Load(), gone, row.gone)
			}
			if judged.Expiry == nil || !judged.Expiry.Stopped || !slices.Contains(expirySequences(judged.Expiry.Owed), read) {
				t.Fatalf("UNKNOWN: before the delete the record was %+v, want a stop recorded and the message at %d owed", judged.Expiry, read)
			}
			r.deps.consumers.consumers.SetDeleteSendFault(nil)
			r.requireAnswerTaken(t, read)
			r.requireToldOf(t, lost, read)
		})
	}
	t.Run("in an attempt whose write failed", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
		r.pass(t, walkedAge)
		r.requireOwed(t, "before the stop", read)
		r.unregister(t)
		record := r.relayBeside(t, read, lost)
		var refused atomic.Bool
		r.known.set(func() {
			r.known.beforeSend = func(_, key string) error {
				if key != r.sessionID || !refused.CompareAndSwap(false, true) {
					return nil
				}
				r.answersAndEnds(record, read)
				return errWalkEnded
			}
		})
		evidence := r.relays.watchStop(r.sessionID)
		defer evidence.release()
		r.deps.consumers.keepSettledPosition(testwait.Context(t), r.sessionID, evidence)
		if !refused.Load() {
			t.Fatal("UNKNOWN: the first attempt wrote no record")
		}
		r.requireRecord(t, "after the first attempt", false, read)
		r.deps.consumers.keepSettledPosition(testwait.Context(t), r.sessionID, evidence)
		r.requireAnswerTaken(t, read)
		r.requireToldOf(t, lost, read)
	})
}

func TestAStopKeepsWhatTheListenerWithheldBeforeIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		settles bool
	}{{"and settles after it began", true}, {"and settles in no other way", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			withheld, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", withheld)
			r.unregister(t)
			record := r.relayBeside(t, withheld, lost)
			r.known.set(func() { r.known.beforeSend = func(string, string) error { return errWalkEnded } })
			r.relays.settleWithheld(r.sessionID, r.stream, withheld)
			r.known.set(func() { r.known.beforeSend = nil })
			r.requireRecord(t, "after the failed write", false, withheld)
			evidence := r.relays.watchStop(r.sessionID)
			defer evidence.release()
			if row.settles {
				r.relays.framesMu.Lock()
				r.relays.settleLocked(record, &relayIdentity{key: relayIdentityKey{streamID: r.stream, seq: withheld}})
				r.relays.framesMu.Unlock()
			}
			r.finishBeside(record)
			r.deps.consumers.keepSettledPosition(testwait.Context(t), r.sessionID, evidence)
			r.requireRecord(t, "after the stop", true, lost)
			r.requireToldOf(t, lost, withheld)
		})
	}
}

func TestAWithheldMessageThatIsHandedOutWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		answered bool
	}{{"withheld before", false}, {"answered before", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			again, waiting := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", again)
			r.unregister(t)
			record := r.relayBeside(t, again, waiting)
			if row.answered {
				r.answer(record, again)
			} else {
				r.known.set(func() { r.known.beforeSend = func(string, string) error { return errWalkEnded } })
				r.relays.settleWithheld(r.sessionID, r.stream, again)
				r.known.set(func() { r.known.beforeSend = nil })
			}
			r.requireRecord(t, "before it is handed out again", false, again)
			stored, err := r.harness.client.JS().GetMsg(bus.Stream, again)
			if err != nil {
				t.Fatalf("read message %d: %v", again, err)
			}
			r.relays.takeExpiry(&relayRun{sessionID: r.sessionID, relay: record}, r.stream, bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data,
				StreamSeq: again, ConsumerSeq: 3, Delivered: 2, StoredAt: stored.Time})
			r.judgeStop(t)
			r.finishBeside(record)
			if row.answered {
				r.requireToldOf(t, waiting, again)
				return
			}
			r.requireToldOf(t, again, 0)
		})
	}
}

func TestAStopKeepsWhatARelaySawBeforeTheFirstRead(t *testing.T) {
	t.Parallel()
	r := newExpiryStopRig(t)
	read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the stop", read)
	r.unregister(t)
	record := r.relayBeside(t, read, lost)
	r.answer(record, read)
	creating := &consumerCreate{done: make(chan struct{})}
	delivery := r.deps.consumers
	delivery.createsMu.Lock()
	if delivery.creates == nil {
		delivery.creates = map[string]*consumerCreate{}
	}
	delivery.creates[r.sessionID] = creating
	delivery.createsMu.Unlock()
	deleted := make(chan bool, 1)
	go func() { deleted <- delivery.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil) }()
	testwait.Eventually(t, "the delete to wait for the create in flight", func() bool {
		return strings.Contains(r.harness.logs.String(), "session consumer delete waits for the create")
	})
	r.finishBeside(record)
	delivery.createsMu.Lock()
	delete(delivery.creates, r.sessionID)
	delivery.createsMu.Unlock()
	close(creating.done)
	if !testwait.Receive(t, "the delete to end", deleted) {
		t.Fatal("UNKNOWN: the delete did not take the consumer")
	}
	r.requireRecord(t, "after the delete", true, lost)
	r.requireToldOf(t, lost, read)
}

func TestEachStopOfASessionHearsOfItsAnswers(t *testing.T) {
	t.Parallel()
	rig := newFloorRig(presenceStart)
	first, second := rig.relays.watchStop(rig.run.sessionID), rig.relays.watchStop(rig.run.sessionID)
	first.release()
	rig.complete(floorStream, 5)
	key := session.ExpiryKey{StreamID: floorStream, Sequence: 5}
	if first.hasAnswered(key) || !second.hasAnswered(key) {
		t.Fatalf("the stop that ended knows of the answer: %t, and the one that goes on: %t, want only the second", first.hasAnswered(key), second.hasAnswered(key))
	}
	second.release()
	if left := len(rig.relays.stops); left != 0 {
		t.Fatalf("%d sessions still have a stop once both have ended", left)
	}
}

func TestAStopKeepsWhatARelaySawWhileTheConnectionWasDown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		starts bool
	}{{"and the relay ended then", false}, {"and the relay started and ended then", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			hold := testnats.StartReplyHold(t, url)
			client := setupPublishTestClientOn(t, hold.URL(), bus.WithKeepInterval(backgroundReadsHeld))
			r := newExpiryStopRigOver(t, relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, url, nil, nil), url, relayPauseFirst, relayPauseMax, nil))
			read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", read)
			r.unregister(t)
			record := r.relayBeside(t, read, lost)
			if row.starts {
				r.finishBeside(record)
			} else {
				r.answer(record, read)
			}
			info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
			if err != nil {
				t.Fatalf("read the session's consumer: %v", err)
			}
			cutMainConnection(t, hold, client)
			gone := false
			returned := sessionLockLetGo(t, &r.deps.consumers.locks, client, r.sessionID, func() {
				gone = r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil)
			})
			if row.starts {
				run := &relayRun{sessionID: r.sessionID}
				r.relays.relayFor(r.sessionID, nil, run, relayStartRegistration)
				r.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: r.stream, Name: info.Name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq})
				record = run.relay
				r.take(t, record, read, lost)
				r.answer(record, read)
			}
			r.finishBeside(record)
			hold.Restore()
			testwait.Receive(t, "the delete to return once the connection is back", returned)
			if !gone {
				t.Fatal("UNKNOWN: the delete did not take the consumer once the connection was back")
			}
			r.requireRecord(t, "after the delete", true, lost)
			r.requireToldOf(t, lost, read)
		})
	}
}

func TestAStopCountsNoRemovedMessageAsAnswered(t *testing.T) {
	t.Parallel()
	t.Run("swept from the stream's front", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		lost := r.store(t, r.inbox())
		r.store(t, r.inbox())
		r.handOver(t, lost)
		r.ageOut(t, lost)
		r.relays.presenceSweep(r.stream, lost+1)
		reached := r.atTheQuestion(t, r.unregister)
		r.judgeStop(t)
		if !reached() {
			t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
		}
		r.requireLoss(t, "after the stop", expiryReturn{resume: &r.resume}, lost)
	})
	for _, row := range []struct {
		name                        string
		older, gone, ended, noticed bool
	}{
		{name: "deleted from the stream's middle, under a relay that runs"},
		{name: "deleted from the stream's middle and found gone, under a relay that runs", noticed: true},
		{name: "deleted from the stream's middle, under a relay that is cancelled and has not ended", gone: true},
		{name: "deleted from the stream's middle, under a relay that ended since the stop began", ended: true},
		{name: "deleted from the stream's middle, beside an older relay that never saw it", older: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			r.storeBeside(t)
			lost := r.store(t, r.inbox())
			next := r.store(t, r.inbox())
			var beside *relayRecord
			if row.older {
				r.pass(t, walkedAge)
				beside = r.relayBeside(t)
			}
			r.handOver(t, lost)
			if err := r.harness.client.JS().DeleteMsg(bus.Stream, lost); err != nil {
				t.Fatalf("delete the message at %d from the stream: %v", lost, err)
			}
			awaitAckState(t, r.consumers, r.sessionID, 1, lost)
			if row.noticed {
				r.relays.presenceRemoved(r.stream, lost)
			}
			if row.gone {
				r.unregister(t)
				r.relays.setOwned(false)
				r.awaitRecords(t)
				beside = r.relayBeside(t, lost, next)
			}
			evidence := r.relays.watchStop(r.sessionID)
			defer evidence.release()
			if row.ended {
				r.unregister(t)
				r.relays.setOwned(false)
				r.awaitRecords(t)
			}
			if row.older {
				r.finishBeside(beside)
			}
			reached := r.atTheQuestion(t, r.unregister)
			r.deps.consumers.keepSettledPosition(testwait.Context(t), r.sessionID, evidence)
			if !reached() {
				t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
			}
			r.requireRecord(t, "after the stop", true, lost)
			if row.gone {
				r.finishBeside(beside)
			}
			r.ageOut(t, lost)
			r.requireLoss(t, "after the stream's front has passed it", expiryReturn{resume: &r.resume}, lost)
		})
	}
}

func TestAStopLeavesANewerRegistrationsNoticeAlone(t *testing.T) {
	t.Parallel()
	r := newExpiryStopRig(t)
	lost := r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the stop", lost)
	r.ageOut(t, lost)
	r.unregister(t)
	var told *lossKey
	if !r.whileTheStopWrites(t, func() {
		told = r.requireLoss(t, "at the return beside the stop", expiryReturn{resume: &r.resume}, lost)
	}) {
		t.Fatal("UNKNOWN: the stop wrote no record")
	}
	if record := r.readExpiry(t, r.sessionID); !record.Told || record.Stopped || len(record.Reports) != 1 {
		t.Fatalf("after the stop the record says that the session was told: %t, and that it stopped: %t, with the reports %+v; want the return's notice %+v to stand", record.Told, record.Stopped, record.Reports, told)
	}
}

func TestAStopSaysThatADamagedRecordKeepsAnAnswerItHeard(t *testing.T) {
	t.Parallel()
	const untaken = "listener could not take what a session answered during its stop off the session's record"
	r := newExpiryStopRig(t)
	read := r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the stop", read)
	r.unregister(t)
	record := r.relayBeside(t, read)
	var damaged atomic.Bool
	r.deps.consumers.beforeDeleteRepair = func(string) {
		if early := strings.Count(r.harness.logs.String(), untaken); early != 0 {
			t.Errorf("UNKNOWN: the log says %d times before the answer that it could not be taken off the record", early)
		}
		r.damageRecord(t)
		testwait.Eventually(t, "the listener's copy to drop the damaged record", func() bool {
			_, held := r.deps.known.Get(r.sessionID)
			return !held
		})
		r.answersAndEnds(record, read)
		damaged.Store(true)
	}
	if gone := r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil); !gone || !damaged.Load() {
		t.Fatalf("UNKNOWN: the consumer is gone: %t, and its session's record was damaged: %t", gone, damaged.Load())
	}
	if said := strings.Count(r.harness.logs.String(), untaken); said != 1 {
		t.Fatalf("the session answered the message at %d, which its damaged record still owes, and the log says so %d times, want once", read, said)
	}
}

func TestAStopThatCannotReadTheRegistrationKeepsWhatWasRead(t *testing.T) {
	t.Parallel()
	const unsure, unsaved = "listener could not read whether a stopping session has registered again", "listener could not save a session's position before its consumer's delete"
	for _, row := range []struct {
		name             string
		refused, damaged bool
		unsure, unsaved  int
	}{
		{"in a write that is tried twice", false, false, 1, 0},
		{"and its write fails too", true, false, 0, 1},
		{"and the second try of its write meets a damaged record", false, true, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			var unread atomic.Bool
			var reads atomic.Int32
			unanswered := errors.New("the session bucket's read did not answer")
			faultSessionReads(t, r.deps.consumers, r.deps.sessions, func(key string) error {
				if !unread.Load() || key != r.sessionID {
					return nil
				}
				reads.Add(1)
				return unanswered
			})
			read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.answerUnrecorded(t, r.handOver(t, read)[0])
			awaitAckState(t, r.consumers, r.sessionID, 1, read)
			r.requireRecord(t, "before the stop", false, read)
			unread.Store(true)
			switch {
			case row.damaged:
				r.whileTheStopWrites(t, func() { r.damageRecord(t) })
			case row.refused:
				r.known.set(func() {
					r.known.beforeSend = func(_, key string) error {
						if key == r.sessionID {
							return errWalkEnded
						}
						return nil
					}
				})
				r.judgeStop(t)
			default:
				r.whileTheStopWrites(t, func() { r.saveSettled(t, lost+100, lost+100) })
				r.requireRecord(t, "after the stop", false, lost)
			}
			unread.Store(false)
			logs := r.harness.logs.String()
			if strings.Count(logs, unsure) != row.unsure || strings.Count(logs, unsaved) != row.unsaved {
				t.Fatalf("the log says %d times that the registration could not be read and %d times that the position could not be saved, want %d and %d:\n%s",
					strings.Count(logs, unsure), strings.Count(logs, unsaved), row.unsure, row.unsaved, logs)
			}
			if row.refused && (!strings.Contains(logs, unanswered.Error()) || !strings.Contains(logs, errWalkEnded.Error())) {
				t.Fatalf("the warning does not name both the read's error and the write's:\n%s", logs)
			}
			if tries := reads.Load(); tries == 0 || !row.refused && !row.damaged && tries < 2 {
				t.Fatalf("UNKNOWN: the stop read the registration %d times", tries)
			}
		})
	}
}

func TestAStopUnderARelayClosesTheSetThatOnlyYoungMailWaitsBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{{"which runs", false}, {"which ended after an attempt whose write failed", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := &bucketWriteProbe{}
			rig, passed := newShiftedExpiryRig(t, session.WithKnownSessionBucketWrap(known.wrap))
			old := rig.store(t, rig.inbox())
			passed.pass(walkedAge)
			rig.pass(t, time.Until(passed.now()))
			rig.requireOwed(t, "before the session reads it", old)
			owed := rig.readExpiry(t, rig.sessionID).Owed[0]
			young := rig.store(t, rig.inbox())
			standIn := rig.attach(t, func(frame relayedFrame) []string {
				if frame.seq == old {
					return answerDone(frame)
				}
				return answerReceived(frame)
			})
			standIn.receive(t, 2)
			awaitAckState(t, rig.consumers, rig.sessionID, 1, old)
			rig.awaitStartJudged(t)
			testwait.Eventually(t, "the relay's own judgement after the answer to end", func() bool {
				rig.relays.lines.mu.Lock()
				defer rig.relays.lines.mu.Unlock()
				return rig.relays.lines.n == 0
			})
			open := session.ExpiryOpenSet{StreamID: owed.StreamID, Sequence: old, StoredAt: owed.StoredAt, AccessFacts: owed.AccessFacts}
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				record.Expiry.Owed, record.Expiry.Open = nil, []session.ExpiryOpenSet{open}
				return nil
			}); err != nil {
				t.Fatalf("open a set at %d: %v", old, err)
			}
			evidence := rig.relays.watchStop(rig.sessionID)
			defer evidence.release()
			if row.ended {
				var refused atomic.Bool
				known.set(func() {
					known.beforeSend = func(_, key string) error {
						if key == rig.sessionID && refused.CompareAndSwap(false, true) {
							return errWalkEnded
						}
						return nil
					}
				})
				rig.deps.consumers.keepSettledPosition(testwait.Context(t), rig.sessionID, evidence)
				if record := rig.readExpiry(t, rig.sessionID); !refused.Load() || len(record.Open) != 1 {
					t.Fatalf("UNKNOWN: the first attempt's write was refused: %t, and left the record %+v, want the set still open", refused.Load(), record)
				}
				rig.relays.setOwned(false)
				testwait.Eventually(t, "the session's relay to end", func() bool { return rig.relays.expiryRelay(rig.sessionID, owed.StreamID) == nil })
			}
			rig.deps.consumers.keepSettledPosition(testwait.Context(t), rig.sessionID, evidence)
			if record := rig.readExpiry(t, rig.sessionID); len(record.Open) != 0 || len(record.Owed) != 0 || len(record.Lost) != 0 {
				t.Fatalf("only the young message at %d waits, and the stop leaves the record %+v, want no open set, nothing owed and nothing lost", young, record)
			}
		})
	}
}

func TestARelaysStartIsRememberedBeforeTheSessionsLockIsFree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		listed bool
	}{
		{"which asks about its consumer", false},
		{"on its consumer as it was listed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			run := &relayRun{sessionID: r.sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
			if row.listed {
				run.listedAt = r.deps.consumers.mark()
				run.listed = r.relays.listConsumers()[r.sessionID]
			}
			r.relays.relayFor(r.sessionID, nil, run, relayStartRegistration)
			reached, held := make(chan struct{}), make(chan struct{})
			r.deps.consumers.afterStoredRowRead = sync.OnceFunc(func() {
				close(reached)
				<-held
			})
			pulled := make(chan *bus.SessionPull, 1)
			go func() {
				_, pull, _ := r.relays.restart(testwait.Context(t), run)
				pulled <- pull
			}()
			testwait.Receive(t, "the restart to read the session's topics under its lock", reached)
			locked := make(chan func(), 1)
			func() {
				r.relays.framesMu.Lock()
				defer r.relays.framesMu.Unlock()
				close(held)
				testwait.Eventually(t, "the restart to record its mark", func() bool { return run.restartedAt.Load() != 0 })
				go func() { locked <- r.deps.consumers.locks.lock(r.sessionID) }()
				testwait.Quiet(t, "the session's lock", locked, time.Second, "the restart holds it until its memory stands, which waits for framesMu")
			}()
			unlock := testwait.Receive(t, "the session's lock", locked)
			remembered := r.relays.expiryRelay(r.sessionID, r.stream) != nil
			unlock()
			pull := testwait.Receive(t, "the restart to pull", pulled)
			if pull == nil || row.listed != (run.listedAt != 0 && run.restartedAt.Load() == run.listedAt) {
				t.Fatalf("UNKNOWN: the restart pulled: %t, and kept its consumer as it was listed: %t, want %t", pull != nil, !row.listed, row.listed)
			}
			pull.Stop()
			if !remembered {
				t.Fatal("the restart let go of the session's lock before its memory stood")
			}
		})
	}
}
