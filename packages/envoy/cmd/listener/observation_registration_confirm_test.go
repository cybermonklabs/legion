package main

import (
	"net/http"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// registration-before-confirm holds one session's registration after its entry write and before
// its confirm, in a listener of the observation build on the test's own NATS account, as the
// repair maker drives it: armed for a session whose relay delivers, the barrier reports the
// session's registration reached, a registration of another session passes it and is answered,
// and the held one is not answered. The test deletes the session's consumer and releases the
// barrier: the held registration is answered 200, the consumer stands again, made by the confirm's
// repair, so envoy_session_consumer_restarts_total{reason="repair"} grows by one and no other reason
// moves, and the relay, which waited for the registration's lock, found the consumer, so
// envoy_session_consumer_missing_total does not grow, and it delivers the session's next message.
// A listener of the normal build answers 404 on the control route that arms the barrier.
func TestTheRegistrationBeforeConfirmBarrierHoldsOneRegistration(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, held, other = "confirm-barrier", "ses_confirm_barrier_held", "ses_confirm_barrier_other"
	publisher := connectPublisher(t, uri)
	observed := startMoveListener(t, uri, machine, false)
	heldIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), held, listenertest.Done)
	listenertest.StartStandIn(t, testnats.Connect(t, uri), other, listenertest.Done)
	registerMoveSession(t, observed, held)
	requireFrameOf(t, heldIn, publisher, held, "before the barrier is armed")
	before := readConsumerSeries(t, observed.Port)

	hold := observed.Control.Arm(t, listenertest.BarrierRegistrationBeforeConfirm, listenertest.Selector{SessionID: held})
	seq := observed.Control.Seq(t)
	type answer struct {
		status int
		err    error
	}
	answered := make(chan answer, 1)
	client := newListenerTestHTTPClient(t)
	ctx := testwait.Context(t)
	go func() {
		status, err := beatRegistration(ctx, client, observed.Port, consumerRegistration(held, "epoch-1"))
		answered <- answer{status, err}
	}()
	if reached := observed.Control.AwaitReached(t, seq, hold); reached.SessionID != held || reached.Barrier != listenertest.BarrierRegistrationBeforeConfirm {
		t.Fatalf("the hold caught %+v at %s, want %s's registration at %s", reached.Point, reached.Barrier, held, listenertest.BarrierRegistrationBeforeConfirm)
	}
	registerMoveSession(t, observed, other)
	select {
	case got := <-answered:
		t.Fatalf("the held registration of %s was answered %d (%v) before its release", held, got.status, got.err)
	default:
	}

	name, _ := bus.SessionConsumerName(held)
	if err := publisher.JS().DeleteConsumer(bus.Stream, name, natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete %s's consumer %s while its registration is held: %v", held, name, err)
	}
	observed.Control.Release(t, hold.ID)
	if got := testwait.Receive(t, "the held registration's answer", answered); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the held registration of %s was answered %d (%v), want 200", held, got.status, got.err)
	}
	sessionConsumerInfo(t, publisher, held)
	requireFrameOf(t, heldIn, publisher, held, "after the repair")
	after := readConsumerSeries(t, observed.Port)
	want := map[string]float64{}
	for reason, count := range before.restarts {
		want[reason] = count
	}
	want[consumerRestartRepair]++
	requireRestarts(t, "after the release", after, want)
	if after.missing != before.missing {
		t.Errorf("%s reads %g after the release, want %g as before it: the relay found the consumer the repair made", consumerMissingMetric, after.missing, before.missing)
	}

	normal := startListenerProcess(t, listenertest.Binary(t, listenertest.Build{}), uri, "confirm-barrier-normal")
	normal.WaitForOutput(t, readyLine)
	body := `{"barrier":"` + listenertest.BarrierRegistrationBeforeConfirm + `","session_id":"` + held + `"}`
	if status, reply := callListener(t, normal.port, http.MethodPost, "/test/holds", body); status != http.StatusNotFound {
		t.Errorf("POST /test/holds for %s on the normal build answered %d, want 404: %s", listenertest.BarrierRegistrationBeforeConfirm, status, reply)
	}
}
