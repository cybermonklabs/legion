//go:build testhooks

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const (
	slowCreate       = 5 * time.Second
	knownRecordReads = "$JS.API.STREAM.MSG.GET.KV_" + bus.KnownSessionBucket
)

type slowCreateRig struct {
	*expiryRig
	fake    *clocktest.Fake
	reads   *testnats.Proxy
	calls   *testnats.Proxy
	tap     *natsgo.Conn
	records *natsgo.Subscription
}

type slowReturn struct {
	raw    *httptest.ResponseRecorder
	answer expiryAnswer
	began  time.Time
	create *testnats.Withheld
	called *testnats.Withheld
	reads  int
}

func newSlowCreateRig(t *testing.T, options ...session.KnownSessionsOption) *slowCreateRig {
	t.Helper()
	url := expiryURL(t)
	rig := &slowCreateRig{
		fake: clocktest.New(time.Now()), tap: testnats.Connect(t, url),
		reads: testnats.StartProxy(t, url), calls: testnats.StartProxy(t, url),
	}
	client := relayRigClient(t, rig.reads.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, rig.calls.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	relay.deps.clock, relay.deps.consumers.clock, relay.relays.clock = rig.fake, rig.fake, rig.fake
	relay.deps.consumers.registrationCallBudget = 2 * slowCreate
	records, err := rig.tap.SubscribeSync(knownRecordReads)
	if err != nil {
		t.Fatalf("follow the leader reads of the known-session records: %v", err)
	}
	rig.records = records
	rig.expiryRig = expiryRigOn(t, relay, options...)
	rig.join(t, expirySession)
	return rig
}

func (r *slowCreateRig) recordReads(t *testing.T) int {
	t.Helper()
	if err := r.tap.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("read the leader reads that the server has had: %v", err)
	}
	pending, _, err := r.records.Pending()
	if err != nil {
		t.Fatalf("count the leader reads that the server has had: %v", err)
	}
	reads := 0
	for range pending {
		msg, err := r.records.NextMsg(0)
		if err != nil {
			t.Fatalf("take a leader read that the flush brought: %v", err)
		}
		if bytes.Contains(msg.Data, []byte(r.recordRead())) {
			reads++
		}
	}
	return reads
}

func (r *expiryRig) removeConsumer(t *testing.T) {
	t.Helper()
	if err := deleteStoredConsumer(t, testnats.Connect(t, r.url), fixedConsumerName(t, r.sessionID)); err != nil {
		t.Fatalf("remove the consumer of %s with no word to the listener: %v", r.sessionID, err)
	}
}

func (r *slowCreateRig) loseWhileAway(t *testing.T) uint64 {
	t.Helper()
	r.leave(t)
	lost := r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.requireOwed(t, "before it expires", lost)
	r.ageOut(t, lost)
	return lost
}

func (r *slowCreateRig) loseOneOfTwo(t *testing.T) uint64 {
	t.Helper()
	lost := r.store(t, r.inbox())
	r.store(t, r.inbox())
	r.pass(t, walkedAge)
	r.ageOut(t, lost)
	return lost
}

func (r *slowCreateRig) comeBackSlowly(t *testing.T, back expiryReturn) slowReturn {
	t.Helper()
	held := r.sendSlowly(t, back)
	held.answer = expiryAnswerOf(t, held.raw)
	return held
}

func (r *slowCreateRig) sendSlowly(t *testing.T, back expiryReturn) slowReturn {
	t.Helper()
	r.recordReads(t)
	consumer := fixedConsumerName(t, r.sessionID)
	held := slowReturn{
		began:  r.fake.Now(),
		create: r.calls.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, ""),
	}
	t.Cleanup(held.create.Release)
	body, answers := r.registration(t, back), make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- r.send(t, body) }()
	testwait.Receive(t, "the registration's create to leave the listener", held.create.Held())
	held.called = r.calls.Withhold(causeInfoSubject(consumer), "")
	t.Cleanup(held.called.Release)
	grace := held.began.Add(consumerCreateGrace)
	r.fake.AwaitArmedAt(t, "the registration's grace for its create", grace)
	r.fake.Set(grace)
	testwait.Eventually(t, "the registration to answer, or to ask for the consumer that the server still makes", func() bool {
		select {
		case held.raw = <-answers:
		default:
		}
		return held.raw != nil || held.called.Requests() > 0
	})
	held.requireNoRequest(t, "before the registration's answer")
	held.reads = r.recordReads(t)
	return held
}

func (held slowReturn) requireNoRequest(t *testing.T, when string) {
	t.Helper()
	if sent := held.called.Requests(); sent > 0 {
		t.Fatalf("%s the listener sent %d requests for the info of the consumer that the server still made, want none", when, sent)
	}
}

func (held slowReturn) requireSilent(t *testing.T) {
	t.Helper()
	if held.answer.gap || held.answer.key != nil {
		t.Fatalf("the answer during the consumer's create tells a gap, want it told later: %s", held.answer.raw)
	}
}

func (r *slowCreateRig) land(t *testing.T, held slowReturn) {
	t.Helper()
	held.called.Release()
	held.create.Release()
	testwait.Until(t, "the create of "+r.sessionID+" to end", func() (bool, bool) {
		ended := r.deps.consumers.inFlight(r.sessionID) == nil
		return ended, ended
	})
}

func (r *slowCreateRig) recordRead() string {
	return `$KV.` + bus.KnownSessionBucket + `.` + r.sessionID + `"`
}

func (r *slowCreateRig) holdJudgement(t *testing.T) *testnats.Withheld {
	t.Helper()
	judgement := r.reads.Withhold(knownRecordReads, r.recordRead())
	t.Cleanup(judgement.Release)
	return judgement
}

func (r *slowCreateRig) anotherListener(t *testing.T) *expiryRig {
	t.Helper()
	client := relayRigClient(t, r.url, bus.WithKeepInterval(backgroundReadsHeld))
	other := unwalkedExpiryRigOn(t, newRelayRigUnownedOn(t, client, r.url, relayPauseFirst, relayPauseMax))
	other.sessionID, other.resume = r.sessionID, r.resume
	return other
}

func (r *expiryRig) requireToldOnce(t *testing.T, when string, back expiryReturn, lost uint64) {
	t.Helper()
	told := r.requireLoss(t, when, back, lost)
	r.requireNoLoss(t, when+", at the confirmation", back.confirming(told))
	r.requireNoLoss(t, when+", at the next registration", back)
}

func TestARegistrationAsksNothingOfAConsumerThatTheServerStillMakes(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	quiet := *rig
	quiet.expiryRig = rig.as("ses_expiry_quiet")
	quiet.join(t, quiet.sessionID)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	quiet.removeConsumer(t)
	rig.removeConsumer(t)
	rig.ageOut(t, lost)

	back := expiryReturn{epoch: "epoch-2", confirms: true}
	without := quiet.comeBackSlowly(t, back)
	without.requireSilent(t)
	if without.reads == 0 {
		t.Fatal("UNKNOWN: the server saw no leader read of a registration's known-session record")
	}
	quiet.land(t, without)

	standIn := rig.attach(t, answerDone)
	held := rig.comeBackSlowly(t, back)
	held.requireSilent(t)
	if held.answer.start <= lost {
		t.Fatalf("UNKNOWN: the new consumer starts at %d, want it past the lost message at %d", held.answer.start, lost)
	}
	if held.reads != without.reads {
		t.Errorf("the registration read its known-session record %d times, want the %d reads of a session that lost nothing", held.reads, without.reads)
	}
	if again := rig.comeBack(t, back); again.gap || again.key != nil {
		t.Errorf("a second registration during the create tells a gap, want it told later: %s", again.raw)
	}
	testwait.Span(t, slowCreate, "the server makes the consumer for this long, and no state says that no request will follow; a read that is sent again each second falls into the span")
	rig.fake.Set(held.began.Add(slowCreate))
	held.requireNoRequest(t, "in the 5 s of the create")

	rig.land(t, held)
	rig.awaitReport(t, 2)
	rig.requireToldOnce(t, "once the consumer is made", back, lost)
	rig.store(t, rig.inbox())
	requireFrameWithoutGap(t, standIn.receive(t, 1)[0])
}

func TestAWalkBesideASlowCreateOwesWhatLiesAfterItsStart(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	read := rig.store(t, rig.inbox())
	rig.removeConsumer(t)
	waits := rig.store(t, rig.inbox())
	rig.setClock(rig.aged(t, walkedAge))
	rig.attach(t, answerDone)
	held := rig.comeBackSlowly(t, expiryReturn{epoch: "epoch-2", resume: &read, confirms: true})
	if held.answer.start != read+1 {
		t.Fatalf("UNKNOWN: the new consumer starts at %d, want it after the message at %d that the session has read", held.answer.start, read)
	}
	rig.pass(t, walkedAge)
	held.requireNoRequest(t, "while the walk passes the session's mail")
	rig.requireOwed(t, "beside the create of its consumer", waits)
}

func TestALossIsToldWhereTheSessionAnswersNewMailBeforeTheJudgementAfterItsSlowCreate(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	lost := rig.loseWhileAway(t)
	standIn := rig.attach(t, answerDone)
	back := expiryReturn{epoch: "epoch-2", confirms: true}
	held := rig.comeBackSlowly(t, back)
	held.requireSilent(t)
	next := rig.store(t, rig.inbox())
	judgement := rig.holdJudgement(t)
	rig.land(t, held)
	testwait.Receive(t, "the judgement after the create to read the session's record", judgement.Held())
	frame := standIn.receive(t, 1)[0]
	if frame.seq != next {
		t.Fatalf("UNKNOWN: the first frame is of %d, want the new message at %d", frame.seq, next)
	}
	requireFrameWithoutGap(t, frame)
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.fake.Advance(relayRestartCallBudget())
	testwait.Eventually(t, "the judgement to give up its read of the session's record", func() bool {
		return strings.Contains(rig.harness.logs.String(), "session relay could not judge the session's expired mail")
	})
	judgement.Release()
	rig.requireToldOnce(t, "after the session answered new mail", back, lost)
}

func TestALossIsToldWhereTheSessionStopsAfterItsCreatePassedItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		slowAgain bool
	}{
		{name: "and the server makes the consumer after the stop"},
		{name: "and the create at its next return is slow too", slowAgain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSlowCreateRig(t)
			landed := make(chan string, 2)
			rig.deps.consumers.afterLand = func(id string) { landed <- id }
			lost := rig.loseWhileAway(t)
			rig.attach(t, answerDone)
			given := rig.comeBackSlowly(t, expiryReturn{epoch: "epoch-2", confirms: true})
			given.requireSilent(t)
			given.called.Release()
			rig.fake.Set(given.began.Add(rig.deps.consumers.createBound()))
			testwait.Receive(t, "the listener to give the create up", landed)
			serverMakesIt := func() {
				t.Helper()
				given.create.Release()
				testwait.Until(t, "the server to make the consumer that the listener gave up", func() (string, bool) {
					info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
					return fmt.Sprintf("%+v, %v", info, err), err == nil
				})
			}
			back := expiryReturn{epoch: "epoch-3", confirms: true}
			if row.slowAgain {
				serverMakesIt()
				rig.leave(t)
				held := rig.comeBackSlowly(t, back)
				held.requireSilent(t)
				rig.land(t, held)
				rig.awaitReport(t, 1)
			} else {
				rig.deregister(t, rig.sessionID, "")
				serverMakesIt()
			}
			rig.requireToldOnce(t, "at the next return", back, lost)
		})
	}
}

func TestALossIsToldOnceWhereTheListenerRestartsBeforeTheJudgementAfterASlowCreate(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	lost := rig.loseWhileAway(t)
	standIn := rig.attach(t, answerDone)
	back := expiryReturn{epoch: "epoch-2", confirms: true}
	held := rig.comeBackSlowly(t, back)
	held.requireSilent(t)
	judgement := rig.holdJudgement(t)
	rig.land(t, held)
	testwait.Receive(t, "the judgement after the create to read the session's record", judgement.Held())
	testwait.Returns(t, "the listener's relays to stop", func() { rig.relays.stop(testwait.Context(t)) })

	started := rig.anotherListener(t)
	started.relays.setOwned(endlessTerm())
	started.requireToldOnce(t, "by the listener that started", back, lost)
	started.store(t, started.inbox())
	requireFrameWithoutGap(t, standIn.receive(t, 1)[0])
}

func TestAConfirmationDuringASlowCreateCounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		tell func(t *testing.T, rig *slowCreateRig, lost uint64) *lossKey
	}{
		{"of a notice that this listener told", func(t *testing.T, rig *slowCreateRig, lost uint64) *lossKey {
			return rig.requireLoss(t, "before the consumer goes", expiryReturn{}, lost)
		}},
		{"of a notice that another listener told and this one's copy does not hold", func(t *testing.T, rig *slowCreateRig, lost uint64) *lossKey {
			rig.deps.known.StopWatch()
			return rig.anotherListener(t).requireLoss(t, "by the other listener", expiryReturn{}, lost)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSlowCreateRig(t)
			told := row.tell(t, rig, rig.loseOneOfTwo(t))
			rig.removeConsumer(t)
			back := expiryReturn{epoch: "epoch-2", confirms: true}
			held := rig.comeBackSlowly(t, back.confirming(told))
			held.requireSilent(t)
			if named := rig.reported(t, rig.sessionID, *told); named != nil {
				t.Errorf("after the registration that confirmed %+v the record still holds its notice of %+v", *told, named)
			}
			rig.land(t, held)
			rig.requireNoLoss(t, "once the consumer is made", back)
		})
	}
}

func TestAConfirmationOfNoNoticeDuringASlowCreateEndsNone(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	lost := rig.loseOneOfTwo(t)
	told := rig.requireLoss(t, "before the consumer goes", expiryReturn{}, lost)
	rig.removeConsumer(t)
	back := expiryReturn{epoch: "epoch-2", confirms: true}
	held := rig.comeBackSlowly(t, back.confirming(&lossKey{StreamID: told.StreamID, Sequence: told.Sequence + 100}))
	held.requireSilent(t)
	rig.land(t, held)
	if again := rig.requireLoss(t, "once the consumer is made", back, lost); *again != *told {
		t.Errorf("the loss is told under %+v, want the key %+v that the session has not confirmed", *again, *told)
	}
}

func TestAConfirmationWhoseWriteFailsDuringASlowCreateCountsAtTheNextRegistration(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := newSlowCreateRig(t, session.WithKnownSessionBucketWrap(probe.wrap))
	lost := rig.loseOneOfTwo(t)
	told := rig.requireLoss(t, "before the consumer goes", expiryReturn{}, lost)
	rig.removeConsumer(t)
	back := expiryReturn{epoch: "epoch-2", confirms: true}
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				return errWalkEnded
			}
			return nil
		}
	})
	held := rig.sendSlowly(t, back.confirming(told))
	probe.set(func() { probe.beforeSend = nil })
	if held.raw.Code != http.StatusServiceUnavailable {
		t.Fatalf("the registration whose confirmation could not be written answers %d %s, want a 503, after which its host confirms again", held.raw.Code, held.raw.Body)
	}
	if copied, _ := rig.deps.known.Get(rig.sessionID); copied.Expiry == nil || !slices.ContainsFunc(copied.Expiry.Reports, func(report session.ExpiryReport) bool {
		return report.Key == session.ExpiryKey(*told)
	}) {
		t.Errorf("a write that failed took the notice %+v out of the listener's own copy of the record", *told)
	}
	if named := rig.reported(t, rig.sessionID, *told); named == nil {
		t.Fatalf("UNKNOWN: the record holds no notice under %+v after the write that failed", *told)
	}
	rig.requireNoLoss(t, "at the next registration during the create, which confirms again", back.confirming(told))
	if named := rig.reported(t, rig.sessionID, *told); named != nil {
		t.Errorf("after the registration that confirmed %+v again the record still holds its notice of %+v", *told, named)
	}
	held.requireNoRequest(t, "until the second registration's answer")
	rig.land(t, held)
	rig.requireNoLoss(t, "once the consumer is made", back)
}

func TestTheFrontsGapDuringASlowCreateIsToldUnderItsKeyLater(t *testing.T) {
	t.Parallel()
	for _, confirms := range []bool{true, false} {
		t.Run(fmt.Sprintf("to a host that confirms: %t", confirms), func(t *testing.T) {
			t.Parallel()
			rig := newSlowCreateRig(t)
			rig.storeBeside(t)
			gone := rig.storeBeside(t)
			rig.leave(t)
			rig.ageOut(t, gone)
			back := expiryReturn{epoch: "epoch-2", confirms: confirms}
			held := rig.comeBackSlowly(t, back)
			if !confirms {
				if !held.answer.gap || held.answer.key != nil {
					t.Fatalf("the answer to a host that confirms nothing is %s, want a gap with no key", held.answer.raw)
				}
				return
			}
			held.requireSilent(t)
			if notices, want := rig.readExpiry(t, rig.sessionID).Notices, []session.ExpiryKey{rig.frontKey(t, gone)}; !slices.Equal(notices, want) {
				t.Fatalf("while the consumer is made the record holds the notices %+v, want %+v", notices, want)
			}
			rig.land(t, held)
			told := rig.requireFront(t, "once the consumer is made", back, gone)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		})
	}
}

func TestTheFrontsGapIsToldAtOnceWhereTheSlowCreateEndsBeforeItsRegistrationsNotice(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	rig.storeBeside(t)
	gone := rig.storeBeside(t)
	rig.leave(t)
	rig.ageOut(t, gone)
	create := rig.calls.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, rig.sessionID), "")
	t.Cleanup(create.Release)
	decided, release := make(chan struct{}), make(chan struct{})
	letAnswer := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letAnswer)
	rig.deps.consumers.beforeAnswer = sync.OnceFunc(func() {
		close(decided)
		<-release
	})
	grace, back := rig.fake.Now().Add(consumerCreateGrace), expiryReturn{epoch: "epoch-2", confirms: true}
	body, answers := rig.registration(t, back), make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- rig.send(t, body) }()
	testwait.Receive(t, "the registration's create to leave the listener", create.Held())
	rig.fake.AwaitArmedAt(t, "the registration's grace for its create", grace)
	rig.fake.Set(grace)
	testwait.Receive(t, "the registration to come to its record's write", decided)
	if rig.deps.consumers.inFlight(rig.sessionID) == nil {
		t.Fatal("control: the registration came to its record's write after its create had ended")
	}
	create.Release()
	testwait.Until(t, "the create of "+rig.sessionID+" to end", func() (bool, bool) {
		ended := rig.deps.consumers.inFlight(rig.sessionID) == nil
		return ended, ended
	})
	letAnswer()

	told := expiryAnswerOf(t, testwait.Receive(t, "the registration to answer", answers))
	if !told.gap || told.key == nil || session.ExpiryKey(*told.key) != rig.frontKey(t, gone) {
		t.Fatalf("the answer after the create's end is %s, want a gap under %+v", told.raw, rig.frontKey(t, gone))
	}
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told.key))
}
