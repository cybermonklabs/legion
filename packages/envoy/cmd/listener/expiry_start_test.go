//go:build testhooks

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A read of the consumer sends its request again while no server answers, so the test counts the reads and not the
// requests.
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
	info, pull := rig.calls.Withhold(causeInfoSubject(consumer), ""), rig.calls.Withhold(causePullSubject(consumer), "")
	t.Cleanup(info.Release)
	t.Cleanup(pull.Release)
	var reads atomic.Int32
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		reads.Add(1)
		return nil
	})
	silent.close()
	standIn := startSessionStandIn(t, rig.url, rig.sessionID, answerDone)
	body, answers := rig.registration(t, back), make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- rig.send(t, body) }()
	create.Release()
	testwait.Receive(t, "the relay to ask for its first message", pull.Held())
	testwait.Receive(t, "the registration to read the consumer that the relay made", info.Held())
	pull.Release()
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	testwait.Eventually(t, "the judgement beside the relay's start to end, or a second read of the consumer", func() bool {
		return reads.Load() > 1 || rig.startsJudged(1)
	})
	if got := reads.Load(); got != 1 {
		t.Errorf("the listener read the consumer %d times by the end of the judgement beside the relay's start, want only the registration's read", got)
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
