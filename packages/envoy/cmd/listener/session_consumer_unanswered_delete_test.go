package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unansweredDelete struct {
	*sessionConsumerRig
	sessionID string
	relay     *testnats.UnansweredRelay
	fake      *clocktest.Fake
	start     time.Time
}

func newUnansweredDelete(t *testing.T, sessionID string, plant func(relay *testnats.UnansweredRelay, owner *bus.Client, consumer string)) *unansweredDelete {
	t.Helper()
	url := testnats.URL(t)
	owner, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(owner.Close)
	name, _ := bus.SessionConsumerName(sessionID)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+name)
	fake := clocktest.New(time.Now())
	rig := newSessionConsumerRigWithConnections(t, owner, url, relay.URL(), nil, []bus.ConnectOption{bus.WithClock(fake)})
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	plant(relay, owner, name)
	d := &unansweredDelete{rig, sessionID, relay, fake, fake.Now()}
	d.deregisterWithoutWaiting(t, sessionID, "")
	testwait.Until(t, "the consumer's delete, which no server answers", func() (int, bool) { sent := relay.Sent(); return sent, sent == 1 })
	return d
}

func (d *unansweredDelete) register(t *testing.T, epoch string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		d.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(d.sessionID, epoch))))
		answered <- recorder
	}()
	testwait.Until(t, "the registration to wait for the session's lock", func() (int, bool) {
		users := lockUsers(&d.deps.consumers.locks, d.sessionID)
		return users, users >= 2
	})
	return answered
}

// A session that stops and registers again at once waits for its consumer's delete. Where the
// server carried the delete out and its answer was lost, the listener learns that after 2 seconds,
// so the registration is accepted inside its budget of 3.5 seconds and makes a new consumer.
//
//nolint:paralleltest // every consumer read of the process shares the count of open repeats.
func TestARegistrationBehindADeleteWhoseAnswerWasLostIsAccepted(t *testing.T) {
	const unheard = "test.consumer.delete.unheard"
	d := newUnansweredDelete(t, "ses_delete_answer_lost", func(relay *testnats.UnansweredRelay, owner *bus.Client, consumer string) {
		if _, err := owner.Connection().Subscribe(unheard, func(*nats.Msg) {
			if err := owner.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
				t.Errorf("carry the delete out: %v", err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := owner.Connection().Flush(); err != nil {
			t.Fatal(err)
		}
		relay.Misdirect(0, 1, unheard)
	})
	d.awaitNoConsumer(t, d.sessionID)
	answered := d.register(t, "epoch-2")
	d.fake.AwaitArmedAt(t, "the read that follows an unanswered delete", d.start.Add(2*time.Second))
	d.fake.Set(d.start.Add(2 * time.Second))
	if recorder := testwait.Receive(t, "the registration's answer", answered); recorder.Code != http.StatusOK {
		t.Fatalf("the registration = %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	d.requireConsumer(t, d.sessionID)
}

// A delete that is only late holds the session's lock until the server answers it, so it can never
// take the consumer of a later registration: a registration whose budget ends first is refused, and
// one that still waits when the delete is carried out makes a consumer that stays.
//
//nolint:paralleltest // every consumer read of the process shares the count of open repeats.
func TestALateConsumerDeleteNeverTakesTheConsumerOfALaterRegistration(t *testing.T) {
	release := make(chan struct{})
	d := newUnansweredDelete(t, "ses_delete_late", func(relay *testnats.UnansweredRelay, _ *bus.Client, _ string) { relay.HoldNext(release) })
	first := d.register(t, "epoch-2")
	d.fake.AwaitArmedAt(t, "the read that follows an unanswered delete", d.start.Add(2*time.Second))
	d.fake.Set(d.start.Add(2 * time.Second))
	d.fake.AwaitArmedAt(t, "the first registration's budget", d.start.Add(sendRequestBudget))
	d.fake.Set(d.start.Add(sendRequestBudget))
	if recorder := testwait.Receive(t, "the first registration's answer", first); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the registration = %d %s, want 503 while the delete can still arrive", recorder.Code, recorder.Body.String())
	}
	second := d.register(t, "epoch-3")
	close(release)
	if recorder := testwait.Receive(t, "the second registration's answer", second); recorder.Code != http.StatusOK {
		t.Fatalf("the registration = %d %s, want 200 once the delete was carried out", recorder.Code, recorder.Body.String())
	}
	d.requireConsumer(t, d.sessionID)
	if sent := d.relay.Sent(); sent != 1 {
		t.Errorf("%d deletes sent, want one", sent)
	}
}
