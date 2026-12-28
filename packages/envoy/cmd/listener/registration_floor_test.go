package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

const floorTopic = "notifications.team.floor"

func answeredFloor(t *testing.T, raw string) *uint64 {
	t.Helper()
	var answer struct {
		Delivery struct {
			AckFloor *uint64 `json:"ack_floor"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(raw), &answer); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", raw, err)
	}
	return answer.Delivery.AckFloor
}

func requireFloor(t *testing.T, raw, what string, want uint64) {
	t.Helper()
	if floor := answeredFloor(t, raw); floor == nil || *floor != want {
		t.Errorf("%s was answered %s, want ack_floor %d", what, raw, want)
	}
}

func requireNoFloor(t *testing.T, raw, what string) {
	t.Helper()
	if answeredFloor(t, raw) != nil {
		t.Errorf("%s was answered %s, want no ack_floor", what, raw)
	}
}

type floorCase struct {
	*causeCase
	s *causeSession
}

func newFloorCase(t *testing.T) *floorCase {
	t.Helper()
	c := &floorCase{newCauseCase(t, causeRigConfig{}), newCauseSession(t, "floor", floorTopic)}
	c.a.relays.nakDelay = 20 * time.Millisecond
	return c
}

func (c *floorCase) asking() causeBody { return c.s.body.with("delivery.wants_floor", true) }

func (c *floorCase) heartbeat(t *testing.T, what string, body causeBody) string {
	t.Helper()
	full, unchanged := c.a.registrations(t)
	recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", c.s.encoded(t, body), c.s.caller)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s was answered %d %s, want 200", what, recorder.Code, recorder.Body.String())
	}
	fullAfter, unchangedAfter := c.a.registrations(t)
	if fullAfter != full || unchangedAfter != unchanged+1 {
		t.Fatalf("%s moved the full registrations by %d and the unchanged ones by %d, want it on the unchanged path", what, fullAfter-full, unchangedAfter-unchanged)
	}
	return recorder.Body.String()
}

func TestAHeartbeatThatAsksIsToldTheFloorBelowAMessageGivenBack(t *testing.T) {
	t.Parallel()
	c := newFloorCase(t)
	c.keep(t, c.s)
	var refused atomic.Uint64
	var taking atomic.Bool
	standIn := startSessionStandIn(t, c.url, c.s.id, func(frame relayedFrame) []string {
		refused.CompareAndSwap(0, frame.seq)
		if frame.seq == refused.Load() && !taking.Load() {
			return []string{bus.RelayReplyNak}
		}
		return answerDone(frame)
	})
	first := c.a.store(t, floorTopic)
	c.a.store(t, floorTopic)
	last := c.a.store(t, floorTopic)
	for standIn.receive(t, 1)[0].seq != last {
	}
	testwait.Eventually(t, "the later messages to be answered and the first one to stay owed", func() bool {
		info, err := c.a.consumers.Info(testwait.Context(t), c.s.id)
		return err == nil && info.Delivered.Stream >= last && info.NumAckPending == 1
	})

	below := c.heartbeat(t, "a heartbeat that asks while the first message is given back", c.asking())
	if floor := answeredFloor(t, below); floor == nil || *floor >= first {
		t.Errorf("a heartbeat that asks was answered %s, want ack_floor below %d, which the session gave back, though it answered through %d", below, first, last)
	}

	taking.Store(true)
	awaitAcked(t, c.a.consumers, c.s.id, last)
	requireFloor(t, c.heartbeat(t, "a heartbeat that asks after each message was answered", c.asking()), "a heartbeat that asks after each message was answered", last)
	requireNoFloor(t, c.heartbeat(t, "a heartbeat that does not ask", c.s.body), "a heartbeat that does not ask")
}

func TestAFullRegistrationThatAsksIsToldItsConsumersFloor(t *testing.T) {
	t.Parallel()
	c := newFloorCase(t)
	startSessionStandIn(t, c.url, c.s.id, answerDone)
	created := c.registerBody(t, c.s, c.asking(), "the first registration, which asks", wantFullPath)
	requireFloor(t, created.raw, "the first registration, which asks", created.Delivery.ConsumerStart-1)
	awaitPulled(t, c.a.consumers, []string{c.s.id})
	requireNoFloor(t, c.heartbeat(t, "a heartbeat that does not ask", c.s.body), "a heartbeat that does not ask")

	last := c.a.store(t, floorTopic)
	awaitAcked(t, c.a.consumers, c.s.id, last)
	c.s.body = c.s.body.with("title", "another title")
	renamed := c.registerBody(t, c.s, c.asking(), "a full registration that asks and finds its consumer", wantFullPath)
	requireFloor(t, renamed.raw, "a full registration that asks and finds its consumer", last)
	c.s.body = c.s.body.with("title", "a third title")
	requireNoFloor(t, c.register(t, c.s, "a full registration that does not ask", wantFullPath).raw, "a full registration that does not ask")
}

func TestARegistrationAnsweredBeforeItsCreateLandsIsToldNoFloor(t *testing.T) {
	t.Parallel()
	rig, clock, _, start := heldCreateRig(t)
	const sessionID = "ses_floor_create_held"
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
			"delivery":{"consumer":true,"epoch":"epoch-1","wants_floor":true}}`))
		answers <- recorder
	}()
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	requireNoFloor(t, answer.raw, "a registration whose consumer another call can still create at a lower start")
	held.let()
	testwait.Eventually(t, "the create to land", func() bool {
		_, err := rig.consumers.Info(testwait.Context(t), sessionID)
		return err == nil
	})
}

func TestAHeartbeatWhoseFloorIsNotKnownIsAnsweredWithoutOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plant func(t *testing.T, c *floorCase) (remove func())
	}{
		{"the read of the consumer fails", func(t *testing.T, c *floorCase) func() {
			consumers := c.a.deps.consumers.consumers
			consumers.SetInfoFault(func(string) error { return errors.New("the read that this case refuses") })
			return func() { consumers.SetInfoFault(nil) }
		}},
		{"the consumer is on another stream than the kept answer names", func(t *testing.T, c *floorCase) func() {
			answer := func(streamID string) (named string) {
				kept, _ := c.a.deps.consumers.registrations.get(c.s.id)
				if kept == nil {
					t.Fatalf("the listener keeps no registration of %s", c.s.id)
				}
				replaced := *kept.registered.delivery.answer
				named, replaced.StreamID = replaced.StreamID, streamID
				kept.registered.delivery.answer = &replaced
				return named
			}
			held := answer("a-stream-since-replaced")
			return func() { answer(held) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newFloorCase(t)
			c.keep(t, c.s)
			remove := row.plant(t, c)
			requireNoFloor(t, c.heartbeat(t, "a heartbeat whose floor is not known", c.asking()), "a heartbeat whose floor is not known")
			remove()
			if raw := c.heartbeat(t, "the heartbeat after it", c.asking()); answeredFloor(t, raw) == nil {
				t.Errorf("the heartbeat after it was answered %s, want an ack_floor", raw)
			}
		})
	}
}
