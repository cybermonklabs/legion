//go:build testhooks

package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type expiryStopRig struct {
	*expiryRig
	known   *bucketWriteProbe
	stream  string
	standIn *sessionStandIn
}

func newExpiryStopRig(t *testing.T, topics ...string) *expiryStopRig {
	t.Helper()
	return newExpiryStopRigOver(t, expiryRelay(t), topics...)
}

func newExpiryStopRigOver(t *testing.T, relay *relayRig, topics ...string) *expiryStopRig {
	t.Helper()
	r := &expiryStopRig{known: &bucketWriteProbe{}}
	r.expiryRig = expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(r.known.wrap))
	r.join(t, expirySession, topics...)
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

func (r *expiryStopRig) refusingRecordWrites(step func()) {
	r.known.set(func() { r.known.beforeSend = func(string, string) error { return errWalkEnded } })
	defer r.known.set(func() { r.known.beforeSend = nil })
	step()
}

func (r *expiryStopRig) awaitFloorRead(t *testing.T, record *relayRecord) {
	t.Helper()
	testwait.Eventually(t, "the relay to end any read of its consumer's floor", func() bool {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		return record.endFloorRead == nil
	})
}

func (r *expiryStopRig) endRelay(t testing.TB) {
	t.Helper()
	r.relays.clearOwned(nil)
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
	record := &relayRecord{id: "relay-beside", sessionID: r.sessionID, owner: &relayRun{sessionID: r.sessionID}, looks: &relayLooks{id: "relay-beside"}, ending: true, expiry: relayExpiry{streamID: r.stream, progress: progress}}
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
	r.relays.expiryAnsweredLocked(record, session.ExpiryKey{StreamID: r.stream, Sequence: sequence}, nil)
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

func (r *expiryStopRig) relayStarts(t *testing.T) *relayRecord {
	t.Helper()
	return r.relayStartsOf(t, r.sessionID)
}

func (r *expiryStopRig) relayStartsOf(t *testing.T, sessionID string) *relayRecord {
	t.Helper()
	info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	run := &relayRun{sessionID: sessionID}
	r.relays.relayFor(sessionID, nil, run, relayStartRegistration)
	r.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: r.stream, Name: info.Name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq})
	return run.relay
}

func (r *expiryStopRig) finishBeside(record *relayRecord) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	r.relays.finishLocked(record)
}

func (r *expiryStopRig) requireRecord(t testing.TB, when string, stopped bool, owed ...uint64) {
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
			gone := r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil, nil)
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
		r.saveAtStop(t, evidence)
		if !refused.Load() {
			t.Fatal("UNKNOWN: the first attempt wrote no record")
		}
		r.requireRecord(t, "after the first attempt", false, read)
		r.saveAtStop(t, evidence)
		r.requireAnswerTaken(t, read)
		r.requireToldOf(t, lost, read)
	})
}

func TestAStopCountsWhatAStandingRelayWithheld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		withhold settling
		earlier  bool
	}{
		{"by the listener", withheldByTheListener, false},
		{"by the listener, after an earlier relay was handed it", withheldByTheListener, true},
		{"by the session's socket", replies(true, false), false},
		{"by the session's socket, and that repeated by the listener", repliesAndIsRepeated(true), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			withheld, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", withheld)
			r.unregister(t)
			h := r.handedOut(t, withheld, lost, nil)
			var earlier *relayRecord
			if row.earlier {
				earlier = r.relayBeside(t, withheld, lost)
				earlier.superseded = true
			}
			evidence := r.relays.watchStop(r.sessionID)
			defer evidence.release()
			if row.earlier {
				r.finishBeside(earlier)
			}
			row.withhold(t, h, lost)
			r.saveAtStop(t, evidence)
			r.finishBeside(h.relay)
			r.requireRecord(t, "after the stop", true, lost)
			r.requireToldOf(t, lost, withheld)
		})
	}
}

type stubAcker struct {
	acks atomic.Int32
	held chan struct{}
	err  error
}

func (a *stubAcker) Ack() error {
	a.acks.Add(1)
	if a.held != nil {
		<-a.held
	}
	return a.err
}
func (a *stubAcker) InProgress() error                { return a.err }
func (a *stubAcker) NakWithDelay(time.Duration) error { return a.err }

type handedOut struct {
	*expiryStopRig
	relay  *relayRecord
	msg    bus.SessionMessage
	acker  *stubAcker
	copies int
}

type settling func(t *testing.T, h *handedOut, waiting uint64)

func (r *expiryStopRig) handedOut(t *testing.T, sequence, waiting uint64, ackErr error) *handedOut {
	t.Helper()
	stored, err := r.harness.client.JS().GetMsg(bus.Stream, sequence)
	if err != nil {
		t.Fatalf("read message %d: %v", sequence, err)
	}
	r.relays.replyPrefix = bus.RelayReplyPrefix + "expiry.n."
	h := &handedOut{expiryStopRig: r, relay: r.relayBeside(t, sequence, waiting), acker: &stubAcker{err: ackErr}}
	h.msg = bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data, StreamSeq: sequence, ConsumerSeq: 3, Delivered: 2, StoredAt: stored.Time, SessionAcker: h.acker}
	return h
}

func (h *handedOut) sent(t *testing.T) (pull *natsgo.Subscription, first *natsgo.Msg) {
	t.Helper()
	info, err := h.consumers.Info(testwait.Context(t), h.sessionID)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	pull, err = h.harness.client.JS().PullSubscribe("", "", natsgo.Bind(bus.Stream, info.Name))
	if err != nil {
		t.Fatalf("pull on the session's consumer: %v", err)
	}
	sent, err := pull.Fetch(2, natsgo.Context(testwait.Context(t)))
	if err != nil || len(sent) != 2 {
		t.Fatalf("pulled %d messages: %v, want the two that the relay has taken", len(sent), err)
	}
	return pull, sent[0]
}

func (h *handedOut) sentAgain(t *testing.T) {
	t.Helper()
	pull, first := h.sent(t)
	if err := first.Nak(); err != nil {
		t.Fatalf("give the first message back: %v", err)
	}
	again, err := pull.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(again) != 1 {
		t.Fatalf("pulled %d messages: %v, want the first one again", len(again), err)
	}
	if at, err := again[0].Metadata(); err != nil || at.Sequence.Stream != h.msg.StreamSeq || at.Sequence.Consumer != h.msg.ConsumerSeq {
		t.Fatalf("UNKNOWN: the server delivered %+v again: %v, want message %d as delivery %d", at, err, h.msg.StreamSeq, h.msg.ConsumerSeq)
	}
}

func (h *handedOut) deliveredAgain() { takeStoredExpiry(h.relays, h.run(), h.stream, h.msg, true) }

func takeStoredExpiry(relays *sessionRelays, run *relayRun, stream string, msg bus.SessionMessage, again bool) {
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	relays.takeExpiry(run, stream, msg, checked, refusal, again)
}

func (h *handedOut) run() *relayRun {
	return &relayRun{sessionID: h.sessionID, relay: h.relay, outstanding: map[string]*relayFrame{}}
}

func (h *handedOut) copyLocked() (token string, frame *relayFrame) {
	h.copies++
	token = fmt.Sprintf("TOKENOFTHEMESSAGECOPY%05d", h.copies)
	run := h.run()
	progress := run.relay.expiry.progress
	frame = &relayFrame{run: run, relay: run.relay, streamID: h.stream, streamSeq: h.msg.StreamSeq, storedAt: h.msg.StoredAt, delivered: 1, sending: 1, acker: h.acker,
		delivery: progress.Delivery(h.msg.ConsumerSeq), mail: progress.Unsettled(h.msg.StreamSeq), handedOut: progress.HandedOutBefore(h.msg.StreamSeq, h.msg.StoredAt),
		identity: h.relays.identityLocked(run.relay, relayIdentityKey{streamID: h.stream, seq: h.msg.StreamSeq}),
		whole:    &relayToken{name: token, state: relayTokenPublished}}
	h.relays.frames[token], run.outstanding[token] = frame, frame
	return token, frame
}

func (h *handedOut) receivesEarlierCopy() (answer func(reply string)) {
	h.relays.framesMu.Lock()
	token, _ := h.copyLocked()
	h.relays.framesMu.Unlock()
	answer = func(reply string) {
		h.relays.onReply(&natsgo.Msg{Subject: h.relays.replyPrefix + h.sessionID + "." + token, Data: []byte(reply)})
	}
	answer(bus.RelayReplyReceived)
	return answer
}

func (h *handedOut) forgetsCopy() (token string) {
	h.relays.framesMu.Lock()
	defer h.relays.framesMu.Unlock()
	token, frame := h.copyLocked()
	h.relays.forgetFrameLocked(token, frame)
	return token
}

func (h *handedOut) doneTo(token string, withheld bool) *natsgo.Msg {
	reply := &natsgo.Msg{Subject: h.relays.replyPrefix + h.sessionID + "." + token, Header: natsgo.Header{}, Data: []byte(bus.RelayReplyDone)}
	if withheld {
		reply.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
		reply.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
		reply.Header.Set(relayHeaderWithheld, "true")
	}
	return reply
}

func (h *handedOut) done(withheld, notice bool) {
	const noticeToken = "TOKENOFTHENOTICEOFITSSIZE2"
	h.relays.framesMu.Lock()
	token, frame := h.copyLocked()
	reply := h.doneTo(token, withheld)
	if notice {
		frame.noticeReply = h.relays.replyPrefix + h.sessionID + "." + noticeToken
		frame.notice = &relayToken{name: noticeToken, notice: true, state: relayTokenPublished}
		h.relays.noticeFrames[noticeToken] = token
		reply.Subject = frame.noticeReply
	}
	h.relays.framesMu.Unlock()
	h.relays.onReply(reply)
}

func (h *handedOut) awaitAcknowledgement(t testing.TB) {
	t.Helper()
	testwait.Eventually(t, "the acknowledgement of the message to end", func() bool {
		return h.acker.acks.Load() == 1 && (h.acker.err != nil || h.relays.answeredExpiry(h.sessionID, h.stream)(session.ExpiryCandidate{Sequence: h.msg.StreamSeq}))
	})
}

func replies(withheld, notice bool) settling {
	return func(t *testing.T, h *handedOut, _ uint64) {
		h.refusingRecordWrites(func() {
			h.done(withheld, notice)
			h.awaitAcknowledgement(t)
		})
	}
}

func repliesAndIsRepeated(withheld bool) settling {
	return func(t *testing.T, h *handedOut, waiting uint64) {
		if err := h.deps.known.UpdateExpiry(testwait.Context(t), h.sessionID, func(record *session.KnownSession, _ uint64) error {
			record.Expiry.Told = true
			return nil
		}); err != nil {
			t.Fatalf("record that the session was told of a gap: %v", err)
		}
		key := session.ExpiryKey{StreamID: h.stream, Sequence: h.msg.StreamSeq}
		h.refusingRecordWrites(func() {
			h.done(withheld, false)
			testwait.Eventually(t, "the listener to hold the acknowledgement", func() bool {
				h.relays.framesMu.Lock()
				defer h.relays.framesMu.Unlock()
				held := h.relays.heldAnswers[h.sessionID][key]
				return held != nil && held.frame != nil
			})
		})
		h.finishBeside(h.relay)
		h.relay = h.relayStarts(t)
		h.take(t, h.relay, h.msg.StreamSeq, waiting)
		run := h.run()
		takeStoredExpiry(h.relays, run, h.stream, h.msg, true)
		if !h.relays.answersRepeat(run, h.relays.messageHeld(run, h.stream, h.msg.StreamSeq), h.msg) {
			t.Fatal("UNKNOWN: the new relay did not answer the message from memory")
		}
		testwait.Eventually(t, "the acknowledgement of the message to end", func() bool { return h.acker.acks.Load() == 1 })
	}
}

func TestADeliveryEndsAWithholdingAndNoAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		settle           settling
		ackErr           error
		withheld, during bool
	}{
		{"withheld by the listener, and the acknowledgement fails", withheldByTheListener, errWalkEnded, true, false},
		{"withheld by the listener, and the acknowledgement is lost", withheldByTheListener, nil, true, false},
		{"withheld by the listener, the acknowledgement is lost, and a stop judges by then", withheldByTheListener, nil, true, true},
		{"withheld for its role's lane, and the acknowledgement is lost", takenToItsRolesLane, nil, true, false},
		{"withheld by the session's socket, and the acknowledgement fails", replies(true, false), errWalkEnded, true, false},
		{"withheld by the session's socket, and the acknowledgement is lost", replies(true, false), nil, true, false},
		{"withheld by the session's socket, that repeated by the listener, and the acknowledgement is lost", repliesAndIsRepeated(true), nil, true, false},
		{"answered by the session", replies(false, false), errWalkEnded, false, false},
		{"answered by the session, and a stop judges by then", replies(false, false), errWalkEnded, false, true},
		{"answered by the session's done to the notice of its size", replies(false, true), errWalkEnded, false, false},
		{"answered by the session, and that repeated by the listener", repliesAndIsRepeated(false), errWalkEnded, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			again, waiting := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", again)
			r.unregister(t)
			h := r.handedOut(t, again, waiting, row.ackErr)
			row.settle(t, h, waiting)
			if row.during {
				reached := r.atTheQuestion(t, func(testing.TB) { h.deliveredAgain() })
				r.judgeStop(t)
				if !reached() {
					t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
				}
			} else {
				h.deliveredAgain()
				r.judgeStop(t)
			}
			r.finishBeside(h.relay)
			if row.withheld {
				r.requireRecord(t, "after the stop", true, again)
				r.requireToldOf(t, again, 0)
				return
			}
			r.requireRecord(t, "after the stop", true, waiting)
			r.requireToldOf(t, waiting, again)
		})
	}
}

func withheldByTheListener(_ *testing.T, h *handedOut, _ uint64) {
	h.refusingRecordWrites(func() {
		run := h.run()
		held := h.relays.messageHeld(run, h.stream, h.msg.StreamSeq)
		h.relays.refuse(run, h.stream, h.msg, "", withheldProjectNotHeld, h.relays.acknowledgeWithheld(h.sessionID, h.stream, h.msg, frameDrops(withheldProjectNotHeld)), held)
	})
}

func aCopyOfCIThatIsGone(_ *testing.T, h *handedOut, _ uint64) {
	h.refusingRecordWrites(func() {
		if h.relays.acknowledgeWithheld(h.sessionID, h.stream, h.msg, frameDrops("ci_copy_absent")) {
			h.relays.takenElsewhere(h.sessionID, h.stream, h.msg.StreamSeq)
		}
	})
}

func takenToItsRolesLane(t *testing.T, h *handedOut, _ uint64) {
	msg := h.msg
	msg.Data = marshalListenerEnvelope(t, contracts.Envelope{EventID: "expiry-stop-role", Topic: contracts.RoleTopicPrefix + "expiry-stop-role", Role: "expiry-stop-role",
		PayloadSummary: "for a role that no session holds"})
	frame := checkedStoredFrame(t, msg.Subject, msg.Data)
	h.refusingRecordWrites(func() {
		if taken := h.relays.takeOverCheckedFrame(testwait.Context(t), h.sessionID, h.stream, msg, frame, nil); !taken.handled || taken.ended != (h.acker.err == nil) {
			t.Fatalf("UNKNOWN: the takeover ended with %+v, want the message taken to its role's lane", taken)
		}
	})
}

func TestAMessageOnItsWayAgainDuringAStopStaysOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle settling
		ackErr error
	}{
		{"withheld by the listener, and the acknowledgement failed", withheldByTheListener, errWalkEnded},
		{"withheld by the session's socket, and the acknowledgement failed", replies(true, false), errWalkEnded},
		{"withheld for its role's lane, and the acknowledgement was lost", takenToItsRolesLane, nil},
		{"a copy of CI that is gone, and the acknowledgement was lost", aCopyOfCIThatIsGone, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			again, waiting := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", again)
			r.unregister(t)
			h := r.handedOut(t, again, waiting, row.ackErr)
			row.settle(t, h, waiting)
			h.sentAgain(t)
			if !r.whileTheStopWrites(t, h.deliveredAgain) {
				t.Fatal("UNKNOWN: the stop wrote no record")
			}
			r.finishBeside(h.relay)
			r.requireToldOf(t, again, 0)
		})
	}
}

func TestAWithheldMessageThatOnlyTheServerStillHoldsStaysOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle settling
		ackErr error
		starts bool
		during bool
	}{
		{"withheld by the listener, the acknowledgement failed, and the relay has ended", withheldByTheListener, errWalkEnded, false, false},
		{"the same, and the relay ends only as the stop judges", withheldByTheListener, errWalkEnded, false, true},
		{"the same, and another relay has started since", withheldByTheListener, errWalkEnded, true, false},
		{"withheld for its role's lane, the acknowledgement was lost, and the relay has ended", takenToItsRolesLane, nil, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			again, waiting := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", again)
			r.unregister(t)
			h := r.handedOut(t, again, waiting, row.ackErr)
			h.sent(t)
			evidence := r.relays.watchStop(r.sessionID)
			defer evidence.release()
			row.settle(t, h, waiting)
			reached := func() bool { return true }
			if row.during {
				reached = r.atTheQuestion(t, func(testing.TB) { r.finishBeside(h.relay) })
			} else {
				r.finishBeside(h.relay)
			}
			if row.starts {
				defer r.finishBeside(r.relayStarts(t))
			}
			r.saveAtStop(t, evidence)
			if !reached() {
				t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
			}
			r.requireToldOf(t, again, 0)
		})
	}
}

func TestAWithholdingAcknowledgedAfterItsRelayStartedAgainStaysOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		received                bool
		withheld                int
		forgottenToo, nextLower bool
	}{
		{"withheld from a session that has no copy", false, 1, false, false},
		{"withheld from a session that received an earlier copy", true, 1, false, false},
		{"withheld twice from a session that received an earlier copy", true, 2, false, false},
		{"withheld from a session that received an earlier copy, and again by a done to a copy that the relay forgot", true, 1, true, false},
		{"withheld from a session that received an earlier copy, and the next consumer starts lower", true, 1, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, met := newExpiryStopRig(t), metrics.New()
			r.deps.consumers.outcomes = newDeliveryOutcomes(met)
			again, waiting := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the relay starts again", again)
			h := r.handedOut(t, again, waiting, nil)
			h.sent(t)
			answer := func(string) {}
			if row.received {
				answer = h.receivesEarlierCopy()
			}
			var acknowledge []func()
			h.refusingRecordWrites(func() {
				for range row.withheld {
					h.acker = &stubAcker{held: make(chan struct{})}
					held := h.acker.held
					end := sync.OnceFunc(func() { close(held) })
					acknowledge = append(acknowledge, end)
					t.Cleanup(end)
					h.done(true, false)
					testwait.Eventually(t, "the acknowledgement of the message to begin", func() bool { return h.acker.acks.Load() == 1 })
				}
			})
			var forgotten string
			if row.forgottenToo {
				forgotten = h.forgetsCopy()
			}
			h.deliveredAgain()
			r.ageOut(t, again)
			awaitAckState(t, r.consumers, r.sessionID, 1, again)
			info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
			if err != nil {
				t.Fatalf("read the session's consumer: %v", err)
			}
			r.relays.relayStarted(h.run(), bus.SessionConsumerStart{StreamID: r.stream, Name: info.Name, CreatedAt: info.Created, StartSeq: info.Config.OptStartSeq, AckFloor: again})
			if row.nextLower {
				r.relays.relayStarted(h.run(), bus.SessionConsumerStart{StreamID: r.stream, Name: info.Name, CreatedAt: info.Created.Add(time.Minute), StartSeq: again, AckFloor: again - 1})
			}
			awaitLines := func(what string, want int) {
				t.Helper()
				testwait.Eventually(t, what, func() bool {
					r.relays.lines.mu.Lock()
					defer r.relays.lines.mu.Unlock()
					return r.relays.lines.n == want
				})
			}
			if row.forgottenToo {
				h.refusingRecordWrites(func() {
					h.relays.onReply(h.doneTo(forgotten, true))
					awaitLines("the late withholding's write to end", len(acknowledge))
				})
			}
			for i, end := range acknowledge {
				end()
				awaitLines("the listener to end its answer to the consumer", len(acknowledge)-1-i)
			}
			if err := r.relays.judgeExpiry(testwait.Context(t), r.sessionID); err != nil {
				t.Fatalf("judge the session's record: %v", err)
			}
			if lost := expirySequences(r.readExpiry(t, r.sessionID).Lost); !slices.Equal(lost, []uint64{again}) {
				t.Fatalf("after the late acknowledgement the record holds the lost messages %v, want the withheld one at %d", lost, again)
			}
			if row.received {
				answer(bus.RelayReplyDone)
				awaitCounts(t, met, outcomeCounts{outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeRefused): 1, outcomeSeries(outcomeDone): 1})
				return
			}
			r.finishBeside(h.relay)
			r.requireToldOf(t, again, 0)
		})
	}
}

func TestAWithheldMessageThatWaitsAgainStaysOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		settle   settling
		ackErr   error
		withheld bool
	}{
		{"withheld by the listener", withheldByTheListener, nil, true},
		{"withheld by the session's socket", replies(true, false), nil, true},
		{"answered by the session", replies(false, false), errWalkEnded, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			again, waiting := r.store(t, r.inbox()), r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the judgement", again)
			h := r.handedOut(t, again, waiting, row.ackErr)
			row.settle(t, h, waiting)
			h.sentAgain(t)
			h.deliveredAgain()
			if err := r.relays.judgeExpiry(testwait.Context(t), r.sessionID); err != nil {
				t.Fatalf("judge the session's record: %v", err)
			}
			r.finishBeside(h.relay)
			if row.withheld {
				r.requireToldOf(t, again, 0)
				return
			}
			r.requireRecord(t, "after the judgement", false, waiting)
			r.ageOut(t, again)
			r.requireNoLoss(t, "after the answered message has left the stream", expiryReturn{resume: &r.resume})
		})
	}
}

func TestAWithheldMessageBehindTheFloorIsToldOf(t *testing.T) {
	t.Parallel()
	const bound = 2
	r := newExpiryStopRig(t)
	r.relays.doneRangesBound, r.relays.floorReadInterval = bound, time.Hour
	run := &relayRun{sessionID: r.sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
	r.relays.relayFor(r.sessionID, nil, run, relayStartRegistration)
	start, pull, _ := r.relays.restart(testwait.Context(t), run)
	if pull == nil {
		t.Fatal("UNKNOWN: the relay pulls no messages")
	}
	defer pull.Stop()
	take := func(sequence uint64) bus.SessionMessage {
		t.Helper()
		msg, err := pull.Next(testwait.Context(t))
		if err != nil || msg.StreamSeq != sequence {
			t.Fatalf("pulled message %d: %v, want %d", msg.StreamSeq, err, sequence)
		}
		takeStoredExpiry(r.relays, run, start.StreamID, msg, false)
		return msg
	}
	withhold := func(msg bus.SessionMessage) {
		held := r.relays.messageHeld(run, start.StreamID, msg.StreamSeq)
		r.relays.refuse(run, start.StreamID, msg, "", withheldProjectNotHeld, r.relays.acknowledgeWithheld(r.sessionID, start.StreamID, msg, frameDrops(withheldProjectNotHeld)), held)
	}
	lost := r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the listener withholds the message", lost)
	first := take(lost)
	first.SessionAcker = &stubAcker{}
	allowFloorRead := holdFloorReads(r.relays, run.relay)
	r.refusingRecordWrites(func() { withhold(first) })
	r.relays.framesMu.Lock()
	kept := run.relay.settledOn(start.StreamID).withheld.contains(lost)
	r.relays.framesMu.Unlock()
	if !kept {
		t.Fatalf("UNKNOWN: the relay does not hold the message at %d as withheld", lost)
	}
	var last uint64
	for range bound {
		answered := take(r.store(t, r.inbox()))
		r.answer(run.relay, answered.StreamSeq)
		if err := answered.Ack(); err != nil {
			t.Fatalf("acknowledge message %d: %v", answered.StreamSeq, err)
		}
		last = r.store(t, r.inbox())
		withhold(take(last))
	}
	r.ageOut(t, lost)
	awaitAckState(t, r.consumers, r.sessionID, 0, last)
	allowFloorRead()
	for range bound + 1 {
		r.storeBeside(t)
		last = r.store(t, r.inbox())
		withhold(take(last))
		awaitAckState(t, r.consumers, r.sessionID, 0, last)
		r.awaitFloorRead(t, run.relay)
	}
	if err := r.relays.judgeExpiry(testwait.Context(t), r.sessionID); err != nil {
		t.Fatalf("judge the session's record: %v", err)
	}
	r.finishBeside(run.relay)
	r.requireToldOf(t, lost, 0)
}

func TestAStopKeepsWhatWaitsBehindALateAnswer(t *testing.T) {
	t.Parallel()
	r := newExpiryStopRig(t)
	r.storeBeside(t)
	answered, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
	r.storeBeside(t)
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the stop", answered)
	r.unregister(t)
	h := r.handedOut(t, answered, lost, nil)
	h.sent(t)
	evidence := r.relays.watchStop(r.sessionID)
	defer evidence.release()
	r.finishBeside(h.relay)
	for _, sequence := range []uint64{answered, lost} {
		if err := r.harness.client.JS().DeleteMsg(bus.Stream, sequence); err != nil {
			t.Fatalf("delete the message at %d from the stream: %v", sequence, err)
		}
	}
	awaitAckState(t, r.consumers, r.sessionID, 0, lost)
	var late atomic.Bool
	r.known.set(func() {
		r.known.beforeSend = func(_, key string) error {
			if key == r.sessionID && late.CompareAndSwap(false, true) {
				r.answer(h.relay, answered)
			}
			return nil
		}
	})
	r.saveAtStop(t, evidence)
	if !late.Load() {
		t.Fatal("UNKNOWN: the stop wrote no record")
	}
	r.requireRecord(t, "after the stop", true)
	r.requireToldOf(t, lost, answered)
}

func TestAJudgementThatAStopOvertakesLeavesAWithheldMessageOwed(t *testing.T) {
	t.Parallel()
	r := newExpiryStopRig(t)
	again, read := r.store(t, r.inbox()), r.storeProjectMail(t, "INFRA")
	r.pass(t, walkedAge)
	r.requireRecord(t, "before the stop", false, again, read)
	r.unregister(t)
	h := r.handedOut(t, again, read, errWalkEnded)
	r.answer(h.relay, read)
	withheldByTheListener(t, h, read)
	var overtaken atomic.Bool
	r.known.set(func() {
		r.known.beforeSend = func(_, key string) error {
			if key == r.sessionID && overtaken.CompareAndSwap(false, true) {
				return callbackStep(t, func(t testing.TB) {
					h.deliveredAgain()
					r.judgeStop(t)
					r.requireRecord(t, "after the stop", true, again)
				})
			}
			return nil
		}
	})
	if _, err := r.relays.judgeExpiryNotice(testwait.Context(t), r.sessionID, r.stream, expiryAsk{}); err != nil {
		t.Fatalf("judge the record as a registration does: %v", err)
	}
	if !overtaken.Load() {
		t.Fatal("UNKNOWN: the registration's judgement wrote no record")
	}
	r.finishBeside(h.relay)
	r.requireToldOf(t, again, 0)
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
	go func() { deleted <- delivery.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil, nil) }()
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
	during, after := session.ExpiryKey{StreamID: floorStream, Sequence: 5}, session.ExpiryKey{StreamID: floorStream, Sequence: 7}
	rig.relays.repeatAnswered(rig.run.sessionID, during)
	first.release()
	rig.relays.repeatAnswered(rig.run.sessionID, after)
	for _, row := range []struct {
		name string
		stop *stopEvidence
		want [2]bool
	}{{"the stop that ended between them", first, [2]bool{true, false}}, {"the stop that goes on", second, [2]bool{true, true}}} {
		if got := [2]bool{row.stop.hasAnswered(during), row.stop.hasAnswered(after)}; got != row.want {
			t.Errorf("%s knows of the two answers: %v, want %v", row.name, got, row.want)
		}
	}
	second.release()
	const relayless = "ses_floor_without_relay"
	alone := rig.relays.watchStop(relayless)
	rig.relays.repeatAnswered(relayless, during)
	if !rig.relays.answeredExpiry(relayless, floorStream)(session.ExpiryCandidate{Sequence: during.Sequence}) {
		t.Error("a judgement during the stop of a session with no relay does not count what the session answered since the stop began")
	}
	alone.release()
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
			url := expiryURL(t)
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
				gone = r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil, nil)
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

func TestAStopLeavesOutWhatAnotherSessionAnswered(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.expiry-stop"
	r := newExpiryStopRig(t, topic)
	lost := r.store(t, topic)
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the stop", lost)
	reader := r.relayStartsOf(t, "ses_expiry_reader")
	r.take(t, reader, lost)
	r.answer(reader, lost)
	r.unregister(t)
	r.judgeStop(t)
	r.finishBeside(reader)
	r.requireRecord(t, "after the stop", true, lost)
	r.ageOut(t, lost)
	r.requireLoss(t, "after the stop", expiryReturn{topics: []string{topic}, resume: &r.resume}, lost)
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
		r.relays.presenceSweep(r.stream, lost+1, r.relays.presenceReadStarts())
		reached := r.atTheQuestion(t, r.unregister)
		r.judgeStop(t)
		if !reached() {
			t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
		}
		r.requireLoss(t, "after the stop", expiryReturn{resume: &r.resume}, lost)
	})
	for _, row := range []struct {
		name                               string
		older, gone, ended, noticed, other bool
	}{
		{name: "deleted from the stream's middle, under a relay that runs"},
		{name: "deleted from the stream's middle and found gone, under a relay that runs", noticed: true},
		{name: "deleted from the stream's middle, under a relay that is cancelled and has not ended", gone: true},
		{name: "deleted from the stream's middle, under a relay that ended since the stop began", ended: true},
		{name: "deleted from the stream's middle, under a relay that ended since the stop began, beside another session's later relay", ended: true, other: true},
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
				r.relays.clearOwned(nil)
				r.awaitRecords(t)
				beside = r.relayBeside(t, lost, next)
			}
			var others []*relayRecord
			if row.other {
				others = append(others, r.relayStartsOf(t, "ses_expiry_reader"))
			}
			evidence := r.relays.watchStop(r.sessionID)
			defer evidence.release()
			if row.ended {
				r.unregister(t)
				r.relays.clearOwned(nil)
				r.awaitRecords(t, others...)
			}
			if row.older {
				r.finishBeside(beside)
			}
			reached := r.atTheQuestion(t, r.unregister)
			r.saveAtStop(t, evidence)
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

func TestAStopKeepsWhatOnlyAReplacedRelayWaitedFor(t *testing.T) {
	t.Parallel()
	r := newExpiryStopRig(t)
	r.storeBeside(t)
	lost := r.store(t, r.inbox())
	r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the stop", lost)
	r.handOver(t, lost)
	evidence := r.relays.watchStop(r.sessionID)
	defer evidence.release()
	r.unregister(t)
	r.relays.clearOwned(nil)
	r.awaitRecords(t)
	later := r.relayStarts(t)
	if err := r.harness.client.JS().DeleteMsg(bus.Stream, lost); err != nil {
		t.Fatalf("delete the message at %d from the stream: %v", lost, err)
	}
	awaitAckState(t, r.consumers, r.sessionID, 1, lost)
	reached := r.atTheQuestion(t, func(testing.TB) { r.finishBeside(later) })
	r.saveAtStop(t, evidence)
	if !reached() {
		t.Fatal("UNKNOWN: the stop asked nothing about the consumer")
	}
	r.requireRecord(t, "after the stop", true, lost)
	r.ageOut(t, lost)
	r.requireLoss(t, "after the stream's front has passed it", expiryReturn{resume: &r.resume}, lost)
}

func (r *expiryStopRig) returnsDuringItsStop(t *testing.T) {
	t.Helper()
	registered, err := r.deps.sessions.Refresh(testwait.Context(t), r.sessionID)
	if err != nil {
		t.Fatalf("read the session's registration: %v", err)
	}
	awaitSessionConsumerStored(t, testnats.Connect(t, r.url), r.sessionID)
	r.unregister(t)
	var again atomic.Bool
	r.deps.consumers.beforeConsumerDelete = func(string) {
		if err := r.deps.sessions.Put(r.sessionID, registered); err != nil {
			t.Errorf("register the session after the delete's read: %v", err)
			return
		}
		again.Store(true)
	}
	if end := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, r.sessionID, nil, nil); end != consumerHeld || !again.Load() {
		t.Fatalf("UNKNOWN: the stop ended as %d, want %d, and the session registered again after the delete's read: %t", end, consumerHeld, again.Load())
	}
}

func TestAStopLeavesNoLossUntoldWhereTheSessionReturnsMeanwhile(t *testing.T) {
	t.Parallel()
	t.Run("after an earlier notice", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		back := expiryReturn{resume: &r.resume}
		lose := func() uint64 {
			lost := r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.ageOut(t, lost)
			return lost
		}
		told := r.requireLoss(t, "after the first loss", back, lose())
		r.requireNoLoss(t, "at its confirmation", back.confirming(told))
		second := lose()
		r.requireNoLoss(t, "after the second loss, with nothing answered since the notice", back)
		r.returnsDuringItsStop(t)
		r.requireLoss(t, "at the return", back, second)
	})
	t.Run("of a message that only its relay knows of", func(t *testing.T) {
		t.Parallel()
		r := newExpiryStopRig(t)
		lost := r.store(t, r.inbox())
		stored, err := r.harness.client.JS().GetMsg(bus.Stream, lost)
		if err != nil {
			t.Fatalf("read message %d: %v", lost, err)
		}
		relay := r.relayStarts(t)
		takeStoredExpiry(r.relays, &relayRun{sessionID: r.sessionID, relay: relay}, r.stream,
			bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data, StreamSeq: lost, ConsumerSeq: 1, Delivered: 1, StoredAt: stored.Time}, false)
		waits := func() bool {
			return r.relays.expiryWaits(r.sessionID, session.ExpiryKey{StreamID: r.stream, Sequence: lost})
		}
		if !waits() {
			t.Fatalf("UNKNOWN: the relay does not wait for the answer to the message at %d", lost)
		}
		r.ageOut(t, lost)
		r.returnsDuringItsStop(t)
		if !waits() {
			t.Fatalf("the late delete made the relay of a session that has registered again forget the message at %d, which left the stream unanswered", lost)
		}
		if err := r.relays.judgeExpiry(testwait.Context(t), r.sessionID); err != nil {
			t.Fatalf("judge the session's record: %v", err)
		}
		r.finishBeside(relay)
		r.requireLoss(t, "at the return", expiryReturn{resume: &r.resume}, lost)
	})
}

func TestAStopKeepsWhatWasReadWhereAnotherWriteLandsFirst(t *testing.T) {
	t.Parallel()
	r := newExpiryStopRig(t)
	read, lost := r.store(t, r.inbox()), r.store(t, r.inbox())
	r.answerUnrecorded(t, r.handOver(t, read)[0])
	awaitAckState(t, r.consumers, r.sessionID, 1, read)
	r.requireRecord(t, "before the stop", false, read)
	if !r.whileTheStopWrites(t, func() { r.saveSettled(t, lost+100, lost+100) }) {
		t.Fatal("UNKNOWN: the stop wrote no record")
	}
	r.requireRecord(t, "after the stop", true, lost)
}

func TestAStopSaysThatItCouldNotWriteItsJudgement(t *testing.T) {
	t.Parallel()
	const unsaved = "listener could not save a session's position before its consumer's delete"
	for _, row := range []struct {
		name  string
		judge func(t *testing.T, r *expiryStopRig)
		err   error
	}{
		{"where the bucket refuses its write", func(t *testing.T, r *expiryStopRig) {
			r.refusingRecordWrites(func() { r.judgeStop(t) })
		}, errWalkEnded},
		{"where the record is damaged before its write", func(t *testing.T, r *expiryStopRig) {
			if !r.whileTheStopWrites(t, func() { r.damageRecord(t) }) {
				t.Fatal("UNKNOWN: the stop wrote no record")
			}
		}, kvchunk.ErrDamaged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryStopRig(t)
			owed := r.store(t, r.inbox())
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the stop", owed)
			row.judge(t, r)
			if logs := r.harness.logs.String(); strings.Count(logs, unsaved) != 1 || !strings.Contains(logs, row.err.Error()) {
				t.Fatalf("the log says %d times that the position could not be saved, want once, with %q:\n%s", strings.Count(logs, unsaved), row.err, logs)
			}
		})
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
	if gone := r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, r.sessionID, nil, nil); !gone || !damaged.Load() {
		t.Fatalf("UNKNOWN: the consumer is gone: %t, and its session's record was damaged: %t", gone, damaged.Load())
	}
	if said := strings.Count(r.harness.logs.String(), untaken); said != 1 {
		t.Fatalf("the session answered the message at %d, which its damaged record still owes, and the log says so %d times, want once", read, said)
	}
}

func TestAStopUnderARelayClosesTheSetThatOnlyYoungMailWaitsBehind(t *testing.T) {
	t.Parallel()
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expirySession)
	old := rig.store(t, rig.inbox())
	rig.times.pass(walkedAge)
	rig.pass(t, 0)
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
	rig.judgeStop(t)
	if record := rig.readExpiry(t, rig.sessionID); len(record.Open) != 0 || len(record.Owed) != 0 || len(record.Lost) != 0 {
		t.Fatalf("only the young message at %d waits, and the stop leaves the record %+v, want no open set, nothing owed and nothing lost", young, record)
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
				listed, _ := r.relays.listConsumers()
				run.listed = listed[r.sessionID]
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
			go func() { locked <- r.deps.consumers.locks.lock(r.sessionID) }()
			awaitLockUsers(t, &r.deps.consumers.locks, r.sessionID, 2)
			func() {
				r.relays.framesMu.Lock()
				defer r.relays.framesMu.Unlock()
				close(held)
				testwait.Eventually(t, "the restart to record its mark", func() bool { return run.restartedAt.Load() != 0 })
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
