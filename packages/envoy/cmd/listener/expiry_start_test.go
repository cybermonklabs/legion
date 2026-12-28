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
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	info := rig.reads.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
	t.Cleanup(info.Release)
	standIn := rig.attach(t, answerDone)
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("UNKNOWN: the first frame is of %d, want the waiting message at %d", frame.seq, next)
	}
	if sent := info.Requests(); sent > 0 {
		t.Fatalf("the relay sent %d requests for the info of its consumer before the first waiting message, want none", sent)
	}
	info.Release()
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.requireToldOnce(t, "after the session answered the waiting message", expiryReturn{confirms: true}, lost)
}

func TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysStartMakesItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	lost, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	rig.removeConsumer(t)
	consumer := fixedConsumerName(t, rig.sessionID)
	create := rig.calls.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, "")
	info := rig.reads.Withhold(causeInfoSubject(consumer), "")
	t.Cleanup(func() {
		info.Release()
		create.Release()
	})
	standIn := rig.attach(t, answerDone)
	testwait.Receive(t, "the relay's create to leave the listener", create.Held())
	back := expiryReturn{confirms: true}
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

func TestAStartsProofBeginsAtTheConsumersOwnStart(t *testing.T) {
	t.Parallel()
	at := time.Now()
	for _, row := range []struct {
		name  string
		start bus.SessionConsumerStart
		want  bus.SessionPosition
	}{
		{"a consumer that is kept", bus.SessionConsumerStart{StartSeq: 8, AckFloor: 7, Position: bus.SessionPosition{Start: 3, Stream: 9, Consumer: 4, Floor: 7, FloorConsumer: 3, At: at}},
			bus.SessionPosition{Start: 3, Stream: 9, Consumer: 4, Floor: 7, FloorConsumer: 3, At: at}},
		{"a consumer that is made again at the old one's floor", bus.SessionConsumerStart{Created: true, StartSeq: 8, AckFloor: 7, Position: bus.SessionPosition{Start: 3, Stream: 9, Consumer: 4, Floor: 7, FloorConsumer: 3, At: at}},
			bus.SessionPosition{Start: 3, Floor: 7, At: at}},
		{"a consumer with none before it", bus.SessionConsumerStart{Created: true, StartSeq: 8, AckFloor: 7},
			bus.SessionPosition{Start: 8, Floor: 7}},
	} {
		if got := expiryStartOf(row.start); got != row.want {
			t.Errorf("%s starts at %+v, want %+v", row.name, got, row.want)
		}
	}
}
