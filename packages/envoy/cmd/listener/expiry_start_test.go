//go:build testhooks

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARelaysStartAsksNothingOfTheConsumerBeforeItsFirstMessage(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	// The first frame can carry the notice already. A host that confirms gets it there and at its registration under one key.
	back := expiryReturn{confirms: true}
	rig.requireNoLoss(t, "before any mail", back)
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	info := causeInfoSubject(fixedConsumerName(t, rig.sessionID))
	wire := watchCauseWire(t, rig.url, info, bus.DeliverSubject(rig.sessionID))
	standIn := rig.attach(t, answerDone)
	frame := standIn.receive(t, 1)[0]
	if frame.seq != next {
		t.Fatalf("UNKNOWN: the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	wire.syncRig(t, rig.sessionConsumerRig)
	first := slices.IndexFunc(wire.data, func(data []byte) bool { return bytes.Equal(data, frame.msg.Data) })
	if first < 0 {
		t.Fatalf("UNKNOWN: the server's traffic %v does not hold the first frame", wire.log)
	}
	if sent := wire.count(info, 0, first); sent > 0 {
		t.Fatalf("the listener asked the server %d times about the relay's consumer before the first waiting message, want none", sent)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.requireToldOnce(t, "after the session answered the waiting message", back, lost)
}

func TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysRestartMakesItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	requireNoLossIn(t, "at its first host, which confirms", rig.comeBack(t, expiryReturn{confirms: true}))
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	silent := rig.attach(t, answerReceived)
	silent.receive(t, 1)
	consumer := fixedConsumerName(t, rig.sessionID)
	create := rig.calls.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, "")
	t.Cleanup(create.Release)
	back := expiryReturn{epoch: "epoch-2", confirms: true}
	rig.comeBack(t, back)
	if _, made := testwait.Within(create.Held(), 20*time.Second); !made {
		t.Fatal("UNKNOWN: a new host beside a frame that waits for its answer makes the relay's restart make no consumer")
	}
	// The registration below can read the consumer's info itself, so the number of requests says nothing about the
	// judgement. None is answered before the first frame is here, so nothing waited for one.
	info := rig.calls.Withhold(causeInfoSubject(consumer), "")
	t.Cleanup(info.Release)
	silent.close()
	standIn := startSessionStandIn(t, rig.url, rig.sessionID, answerDone)
	body, answers := rig.registration(t, back), make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- rig.send(t, body) }()
	create.Release()
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	info.Release()
	requireStatus(t, testwait.Receive(t, "the registration beside the relay's create to answer", answers), http.StatusOK, "the registration beside the relay's create")
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.requireToldOnce(t, "after the registration beside the relay's create", back, lost)
}

func TestALossIsToldWithNoWaitingMessage(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	standIn := rig.attach(t, answerDone)
	rig.awaitReport(t, 1)
	later := rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	if gap := frame.msg.Header.Get(bus.RelayHeaderGap); frame.seq != later || gap != "true" {
		t.Fatalf("the relay judged the loss at its start, and its first frame, of %d, has the gap mark %q, want the message at %d with the mark", frame.seq, gap, later)
	}
}

const owedTopic = "notifications.team.expiry-owed"

func returnToOwedMail() expiryReturn {
	return expiryReturn{epoch: "epoch-2", topics: []string{owedTopic}, confirms: true}
}

func (r *expiryRig) requireSentFrom(t *testing.T, back expiryReturn, lost uint64, sent ...uint64) {
	t.Helper()
	answer := r.comeBackUntilItsConsumerIsMade(t, back)
	if answer.start != sent[0] {
		t.Fatalf("the session's new consumer starts at %d, want it at %d, the oldest message that the session is owed and that is still stored", answer.start, sent[0])
	}
	if lost == 0 {
		requireNoLossIn(t, "at its return", answer)
	} else {
		r.requireNoLoss(t, "at the confirmation", back.confirming(r.requireLossIn(t, "at its return", answer, lost)))
	}
	frames := r.attach(t, answerDone).receive(t, len(sent))
	requireSequences(t, frames, sent...)
	for _, frame := range frames {
		requireFrameWithoutGap(t, frame)
	}
	awaitAcked(t, r.consumers, r.sessionID, sent[len(sent)-1])
}

func TestASessionWhoseConsumerIsGoneIsSentWhatItIsOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		away func(t *testing.T, rig *expiryRig, oldest uint64, back *expiryReturn)
		lost bool
	}{
		{name: "where it names no resume point", away: func(*testing.T, *expiryRig, uint64, *expiryReturn) {}},
		{name: "where it names a resume point after its owed mail", away: func(t *testing.T, rig *expiryRig, _ uint64, back *expiryReturn) {
			t.Helper()
			back.resume = new(rig.storeBeside(t))
		}},
		{name: "where the oldest message has left the stream and the next is still stored", lost: true, away: func(t *testing.T, rig *expiryRig, oldest uint64, _ *expiryReturn) {
			t.Helper()
			rig.ageOut(t, oldest)
		}},
		{name: "where its interest row is gone", away: func(t *testing.T, rig *expiryRig, _ uint64, _ *expiryReturn) {
			t.Helper()
			interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatalf("open the interest bucket: %v", err)
			}
			if err := interests.Delete(rig.sessionID); err != nil {
				t.Fatalf("remove the interest row of %s: %v", rig.sessionID, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, owedTopic)
			rig.storeBeside(t)
			oldest, next := rig.store(t, owedTopic), rig.store(t, owedTopic)
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", oldest)
			back := returnToOwedMail()
			row.away(t, rig, oldest, &back)
			own := rig.store(t, rig.inbox())
			rig.removeConsumer(t)
			if row.lost {
				rig.requireSentFrom(t, back, oldest, next, own)
			} else {
				rig.requireSentFrom(t, back, 0, oldest, next, own)
			}
			rig.pass(t, walkedAge+time.Hour)
			rig.requireOwed(t, "after the session has answered all of it")
			rig.requireNoLoss(t, "after the session has answered all of it", back)
		})
	}
}

func TestASessionWhoseConsumerIsGoneIsSentWhatTheBucketsLeaderSaysItIsOwed(t *testing.T) {
	t.Parallel()
	watch := &heldWatch{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(watch.wrap))
	rig.join(t, expirySession, owedTopic)
	rig.storeBeside(t)
	watch.hold(t)
	owed := rig.store(t, owedTopic)
	rig.nextListener(t).pass(t, walkedAge)
	rig.requireOwed(t, "after another listener's walk", owed)
	rig.requireRecordBehind(t, owed)
	own := rig.store(t, rig.inbox())
	rig.removeConsumer(t)
	rig.requireSentFrom(t, returnToOwedMail(), 0, owed, own)
}

func TestMailOwedOfAnotherStreamMovesNoStart(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t, owedTopic)
	owed := rig.store(t, owedTopic)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", owed)
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		for i := range record.Expiry.Owed {
			record.Expiry.Owed[i].StreamID = "another stream"
		}
		return nil
	}); err != nil {
		t.Fatalf("write the record as one of another stream: %v", err)
	}
	own := rig.store(t, rig.inbox())
	rig.removeConsumer(t)
	if answer := rig.comeBackUntilItsConsumerIsMade(t, returnToOwedMail()); answer.start != own {
		t.Fatalf("the session's new consumer starts at %d, want it at %d, the first message to the session itself: the record's number %d is of another stream", answer.start, own, owed)
	}
}

func TestNoConsumerIsMadeWhileItIsUnknownWhatItsSessionIsOwed(t *testing.T) {
	t.Parallel()
	rig, reads := newExpiryRig(t, owedTopic), &knownLeaderReads{}
	reads.open(t, rig.url)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap)))
	rig.storeBeside(t)
	owed := rig.store(t, owedTopic)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", owed)
	own := rig.store(t, rig.inbox())
	rig.removeConsumer(t)
	rig.deps.consumers.beforeRegister = func() {
		reads.arm(rig.sessionID, func(context.Context, int) error { return errors.New("the bucket's leader answers nothing") }, nil)
	}
	recorder := rig.send(t, rig.registration(t, returnToOwedMail()))
	rig.deps.consumers.beforeRegister = nil
	reads.disarm()
	testwait.Eventually(t, "each create of the session's consumer to end", func() bool { return rig.deps.consumers.inFlight(rig.sessionID) == nil })
	switch info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID); {
	case err == nil:
		t.Fatalf("the leader gave no answer about the session's record, and its new consumer starts at %d, want none that could pass the owed message at %d", info.Config.OptStartSeq, owed)
	case !errors.Is(err, bus.ErrSessionConsumerNotFound):
		t.Fatalf("UNKNOWN: read whether the session has a consumer: %v", err)
	}
	requireStatus(t, recorder, http.StatusServiceUnavailable, "the registration whose session's record could not be read")
	rig.requireSentFrom(t, returnToOwedMail(), 0, owed, own)
}

func TestADamagedRecordKeepsNoSessionFromItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t, owedTopic)
	owed := rig.store(t, owedTopic)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before its record is damaged", owed)
	bucket, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if _, err := bucket.Put(rig.sessionID, []byte(`{`)); err != nil {
		t.Fatalf("damage the record of %s: %v", rig.sessionID, err)
	}
	rig.store(t, rig.inbox())
	rig.removeConsumer(t)
	rig.comeBack(t, returnToOwedMail())
	if answer := rig.comeBackUntilItsConsumerIsMade(t, returnToOwedMail()); !answer.gap || answer.key == nil {
		t.Fatalf("nobody can know what the damaged record named, and the answer tells no gap with a key: %s", answer.raw)
	}
}
