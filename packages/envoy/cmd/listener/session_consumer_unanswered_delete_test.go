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
	t.Cleanup(func() { fake.Advance(sessionConsumerCallTimeout) })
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
	carriedOut := make(chan error, 1)
	d := newUnansweredDelete(t, "ses_delete_answer_lost", func(relay *testnats.UnansweredRelay, owner *bus.Client, consumer string) {
		if _, err := owner.Connection().Subscribe(unheard, func(*nats.Msg) {
			carriedOut <- owner.JS().DeleteConsumer(bus.Stream, consumer)
		}); err != nil {
			t.Fatal(err)
		}
		if err := owner.Connection().Flush(); err != nil {
			t.Fatal(err)
		}
		relay.Misdirect(0, 1, unheard)
	})
	if err := testwait.Receive(t, "the delete to be carried out", carriedOut); err != nil {
		t.Fatalf("carry the delete out: %v", err)
	}
	answered := d.register(t, "epoch-2")
	d.fake.AwaitArmedAt(t, "the read that follows an unanswered delete", d.start.Add(2*time.Second))
	d.fake.Set(d.start.Add(2 * time.Second))
	if recorder := testwait.Receive(t, "the registration's answer", answered); recorder.Code != http.StatusOK {
		t.Fatalf("the registration = %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	d.requireConsumer(t, d.sessionID)
}

// A delete that is only late holds the session's lock until the server answers it or its 5 seconds
// end. Here the answer comes inside them: a registration whose own budget ends first is refused, and
// one that still waits when the delete is carried out makes a consumer that stays.
//
//nolint:paralleltest // every consumer read of the process shares the count of open repeats.
func TestALateConsumerDeleteHoldsTheSessionsLockUntilItIsAnswered(t *testing.T) {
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

// Where the consumer is gone by another delete, this listener's own can still arrive and take the
// consumer that the session's restart made. The listener looks again when its delete is answered, and
// at the latest when the delete's 5 seconds end, and gives the session a consumer again.
//
//nolint:paralleltest // every consumer read of the process shares the count of open repeats.
func TestADeleteThatArrivesAfterTheRestartLeavesTheSessionAConsumer(t *testing.T) {
	const elsewhere = "test.consumer.delete.elsewhere"
	for _, row := range []struct {
		name   string
		plant  func(relay *testnats.UnansweredRelay, release <-chan struct{})
		arrive func(t *testing.T, d *unansweredDelete, release chan struct{}, other *bus.Client, consumer string)
	}{
		{"and is answered", func(relay *testnats.UnansweredRelay, release <-chan struct{}) { relay.HoldNext(release) },
			func(_ *testing.T, _ *unansweredDelete, release chan struct{}, _ *bus.Client, _ string) {
				close(release)
			}},
		{"and its answer is lost", func(relay *testnats.UnansweredRelay, _ <-chan struct{}) { relay.Misdirect(0, 1, elsewhere) },
			func(t *testing.T, d *unansweredDelete, _ chan struct{}, other *bus.Client, consumer string) {
				if err := other.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
					t.Fatalf("carry the late delete out: %v", err)
				}
				d.fake.AwaitArmedAt(t, "the end of the delete's 5 seconds", d.start.Add(sessionConsumerCallTimeout))
				d.fake.Set(d.start.Add(sessionConsumerCallTimeout))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			release := make(chan struct{})
			var other *bus.Client
			var consumer string
			d := newUnansweredDelete(t, "ses_delete_after_restart", func(relay *testnats.UnansweredRelay, owner *bus.Client, name string) {
				other, consumer = owner, name
				if _, err := owner.Connection().Subscribe(elsewhere, func(*nats.Msg) {}); err != nil {
					t.Fatal(err)
				}
				if err := owner.Connection().Flush(); err != nil {
					t.Fatal(err)
				}
				row.plant(relay, release)
			})
			if err := other.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
				t.Fatalf("delete the consumer as another listener does: %v", err)
			}
			answered := d.register(t, "epoch-2")
			d.fake.AwaitArmedAt(t, "the read that follows an unanswered delete", d.start.Add(2*time.Second))
			d.fake.Set(d.start.Add(2 * time.Second))
			if recorder := testwait.Receive(t, "the registration's answer", answered); recorder.Code != http.StatusOK {
				t.Fatalf("the registration = %d %s, want 200", recorder.Code, recorder.Body.String())
			}
			restarted, err := other.JS().ConsumerInfo(bus.Stream, consumer)
			if err != nil {
				t.Fatalf("read the consumer of the restarted session: %v", err)
			}
			row.arrive(t, d, release, other, consumer)
			testwait.Until(t, "a consumer of the session made after the late delete", func() (string, bool) {
				info, err := other.JS().ConsumerInfo(bus.Stream, consumer)
				if err != nil {
					return err.Error(), false
				}
				return "made at " + info.Created.Format(time.RFC3339Nano), !info.Created.Equal(restarted.Created)
			})
		})
	}
}
