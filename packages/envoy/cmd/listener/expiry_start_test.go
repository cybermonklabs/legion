//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARelaysStartAsksNothingOfTheConsumerBeforeItsFirstMessage(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	back := expiryReturn{confirms: true}
	rig.requireNoLoss(t, "before any mail", back)
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	info := rig.calls.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
	t.Cleanup(info.Release)
	pull := rig.calls.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+fixedConsumerName(t, rig.sessionID), "")
	t.Cleanup(pull.Release)
	standIn := rig.attach(t, answerDone)
	rig.awaitReport(t)
	pull.Release()
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("UNKNOWN: the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	if sent := info.Requests(); sent > 0 {
		t.Fatalf("the relay sent %d requests for the info of its consumer before the first waiting message, want none", sent)
	}
	info.Release()
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.requireToldOnce(t, "after the session answered the waiting message", back, lost)
}

func TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysRestartMakesItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	judgement := rig.reads.Withhold(knownRecordReads, rig.recordRead())
	t.Cleanup(judgement.Release)
	silent := rig.attach(t, answerReceived)
	testwait.Receive(t, "the judgement beside the relay's first start to read the record", judgement.Held())
	requireFrameWithoutGap(t, silent.receive(t, 1)[0])
	judgement.Release()
	rig.awaitStartJudged(t)
	consumer := fixedConsumerName(t, rig.sessionID)
	create := rig.calls.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, "")
	t.Cleanup(create.Release)
	back := expiryReturn{epoch: "epoch-2", confirms: true}
	rig.comeBack(t, back)
	if _, made := testwait.Within(create.Held(), 20*time.Second); !made {
		t.Fatal("UNKNOWN: a new host beside a frame that waits for its answer makes the relay's restart make no consumer")
	}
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
	if sent := info.Requests(); sent > 0 {
		t.Errorf("the listener's judgement sent %d requests for the info of the consumer before the waiting message came, want none", sent)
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
	rig.awaitReport(t)
	later := rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	if gap := frame.msg.Header.Get(bus.RelayHeaderGap); frame.seq != later || gap != "true" {
		t.Fatalf("the relay judged the loss at its start, and its first frame, of %d, has the gap mark %q, want the message at %d with the mark", frame.seq, gap, later)
	}
}
