//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *slowCreateRig) requireStartAsksNothing(t *testing.T, info *testnats.Withheld) {
	t.Helper()
	testwait.Eventually(t, "the judgement beside the relay's start to end, or to ask for the consumer", func() bool {
		return r.startsJudged(1) || info.Requests() > 0
	})
	if sent := info.Requests(); sent > 0 {
		t.Fatalf("the relay's start sent %d requests for the info of its consumer, want none", sent)
	}
}

func TestARelaysStartAsksNothingOfTheConsumerBeforeItsFirstMessage(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	rig.requireNoLoss(t, "at its first host, which confirms", expiryReturn{})
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	info := rig.calls.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
	t.Cleanup(info.Release)
	standIn := rig.attach(t, answerDone)
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("UNKNOWN: the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	rig.requireStartAsksNothing(t, info)
	info.Release()
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.requireToldOnce(t, "after the session answered the waiting message", expiryReturn{confirms: true}, lost)
}

func TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysRestartMakesItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	rig.requireNoLoss(t, "at its first host, which confirms", expiryReturn{})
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
	info := rig.calls.Withhold(causeInfoSubject(consumer), "")
	t.Cleanup(info.Release)
	silent.close()
	standIn := startSessionStandIn(t, rig.url, rig.sessionID, answerDone)
	counted := make(chan struct{})
	register := sync.OnceFunc(func() { close(counted) })
	t.Cleanup(register)
	rig.deps.consumers.beforeRegister = func() { <-counted }
	body, answers := rig.registration(t, back), make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- rig.send(t, body) }()
	create.Release()
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	rig.requireStartAsksNothing(t, info)
	info.Release()
	register()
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
