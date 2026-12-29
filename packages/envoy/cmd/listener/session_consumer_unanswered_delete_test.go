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
	"github.com/sjawhar/envoy/internal/contracts"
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

func (d *unansweredDelete) register(t *testing.T, body string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		d.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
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
	answered := d.register(t, consumerRegistration(d.sessionID, "epoch-2"))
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
	first := d.register(t, consumerRegistration(d.sessionID, "epoch-2"))
	d.fake.AwaitArmedAt(t, "the read that follows an unanswered delete", d.start.Add(2*time.Second))
	d.fake.Set(d.start.Add(2 * time.Second))
	d.fake.AwaitArmedAt(t, "the first registration's budget", d.start.Add(sendRequestBudget))
	d.fake.Set(d.start.Add(sendRequestBudget))
	if recorder := testwait.Receive(t, "the first registration's answer", first); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the registration = %d %s, want 503 while the delete can still arrive", recorder.Code, recorder.Body.String())
	}
	second := d.register(t, consumerRegistration(d.sessionID, "epoch-3"))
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
// consumer that the session has by then. The listener looks again when its delete is answered, and at
// the latest when the delete's 5 seconds end, and gives the session a consumer again. That one starts
// where the one that was taken stood, so the session misses nothing of what it asked for, and is not
// sent again what the consumer of before had settled.
//
//nolint:paralleltest // every consumer read of the process shares the count of open repeats.
func TestADeleteThatArrivesAfterTheRestartLeavesTheSessionAConsumer(t *testing.T) {
	const sessionID, elsewhere = "ses_delete_after_restart", "test.consumer.delete.elsewhere"
	const stored, resume = 4, 2
	below := func(t *testing.T, d *unansweredDelete, epoch string) string {
		return consumerResumeRegistration(sessionID, epoch, d.streamID(t), resume)
	}
	type restart func(t *testing.T, d *unansweredDelete, other *sessionConsumerRig, deleteFirst func()) <-chan *httptest.ResponseRecorder
	here := func(t *testing.T, d *unansweredDelete, _ *sessionConsumerRig, deleteFirst func()) <-chan *httptest.ResponseRecorder {
		deleteFirst()
		return d.register(t, below(t, d, "epoch-2"))
	}
	madeByOther := func(t *testing.T, d *unansweredDelete, other *sessionConsumerRig, deleteFirst func()) <-chan *httptest.ResponseRecorder {
		deleteFirst()
		d.deps.consumers.beforeDeleteRepair = func(string) { other.subscribe(t, below(t, d, "epoch-2")) }
		return nil
	}
	foundByOther := func(t *testing.T, _ *unansweredDelete, other *sessionConsumerRig, deleteFirst func()) <-chan *httptest.ResponseRecorder {
		other.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
		deleteFirst()
		return nil
	}
	repairedByOther := func(t *testing.T, d *unansweredDelete, other *sessionConsumerRig, deleteFirst func()) <-chan *httptest.ResponseRecorder {
		d.deps.consumers.beforeDeleteRepair = func(string) {
			other.deps.consumers.repairRegistered(testwait.Context(t), other.deps, sessionID, repairFloor{seq: stored}, repairAfterRegistration)
		}
		return foundByOther(t, d, other, deleteFirst)
	}
	for _, row := range []struct {
		name       string
		restart    restart
		again      bool
		answerLost bool
		start      uint64
	}{
		{name: "restarted here, below the old consumer's floor", restart: here, start: resume + 1},
		{name: "restarted here, and the late delete's answer lost", restart: here, answerLost: true, start: resume + 1},
		{name: "restarted on another listener, below the old consumer's floor", restart: madeByOther, start: resume + 1},
		{name: "restarted on another listener, which found the old consumer", restart: foundByOther, start: stored + 1},
		{name: "restarted on another listener, which found the old consumer and made it again", restart: repairedByOther, start: stored + 1},
		{name: "restarted on another listener twice, the second time below the floor", restart: foundByOther, again: true, start: resume + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			release := make(chan struct{})
			var owner *bus.Client
			var consumer string
			deleteElsewhere := func() {
				if err := owner.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
					t.Fatalf("delete the consumer as another listener does: %v", err)
				}
			}
			d := newUnansweredDelete(t, sessionID, func(relay *testnats.UnansweredRelay, client *bus.Client, name string) {
				owner, consumer = client, name
				settleOwnMessages(t, client, name, sessionID, stored)
				if !row.answerLost {
					relay.HoldNext(release)
					return
				}
				if _, err := client.Connection().Subscribe(elsewhere, func(*nats.Msg) {}); err != nil {
					t.Fatal(err)
				}
				if err := client.Connection().Flush(); err != nil {
					t.Fatal(err)
				}
				relay.Misdirect(0, 1, elsewhere)
			})
			looks := make(chan struct{}, 2)
			d.deps.consumers.afterDeleteRepairFence = func(string) { looks <- struct{}{} }
			url := owner.Connection().ConnectedUrl()
			other := newSessionConsumerRigWithConnections(t, owner, url, url, nil, nil)
			answered := row.restart(t, d, other, deleteElsewhere)
			d.fake.AwaitArmedAt(t, "the read that follows an unanswered delete", d.start.Add(2*time.Second))
			d.fake.Set(d.start.Add(2 * time.Second))
			testwait.Receive(t, "the first look", looks)
			if answered != nil {
				if recorder := testwait.Receive(t, "the registration's answer", answered); recorder.Code != http.StatusOK {
					t.Fatalf("the registration = %d %s, want 200", recorder.Code, recorder.Body.String())
				}
			}
			if row.again {
				other.deregister(t, sessionID, "")
				other.subscribe(t, below(t, d, "epoch-3"))
			}
			if start := d.startSeq(t, sessionID); start != row.start {
				t.Fatalf("the restarted session's consumer starts at %d, want %d", start, row.start)
			}
			if row.answerLost {
				deleteElsewhere()
				d.fake.AwaitArmedAt(t, "the end of the delete's 5 seconds", d.start.Add(sessionConsumerCallTimeout))
				d.fake.Set(d.start.Add(sessionConsumerCallTimeout))
			} else {
				close(release)
			}
			testwait.Receive(t, "the second look", looks)
			if start := d.startSeq(t, sessionID); start != row.start {
				t.Errorf("the consumer made after the late delete starts at %d, want %d", start, row.start)
			}
		})
	}
}

func settleOwnMessages(t *testing.T, client *bus.Client, consumer, sessionID string, count int) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	for range count {
		if _, err := client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "settled-"+subject))); err != nil {
			t.Fatalf("store a message of the session: %v", err)
		}
	}
	pull, err := client.JS().PullSubscribe("", "", nats.Bind(bus.Stream, consumer))
	if err != nil {
		t.Fatalf("pull from the session's consumer: %v", err)
	}
	messages, err := pull.Fetch(count, nats.Context(testwait.Context(t)))
	if err != nil || len(messages) != count {
		t.Fatalf("%d messages of the session, %v; want %d", len(messages), err, count)
	}
	for _, message := range messages {
		if err := message.AckSync(); err != nil {
			t.Fatalf("settle a message of the session: %v", err)
		}
	}
}
