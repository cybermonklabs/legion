//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARegistrationReadsItsConsumerAgainAfterALeaderlessAnswer(t *testing.T) {
	t.Parallel()
	t.Run("the next read is answered", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		holdRouteBounds(rig.deps)
		const sessionID = "ses_leaderless_once"
		consumer, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatal("the test session names no consumer")
		}
		consumers := rig.deps.consumers.consumers
		var reads atomic.Int32
		consumers.SetInfoFault(func(name string) error {
			if name == consumer && reads.Add(1) == 1 {
				return leaderlessRead(name)
			}
			return nil
		})
		t.Cleanup(func() { consumers.SetInfoFault(nil) })

		answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
			t.Fatalf("the registration whose first read was answered 10008 = %s; want consumer delivery", answer.raw)
		}
		if got := reads.Load(); got < 2 {
			t.Fatalf("the registration read its consumer %d time(s); want a read after the 10008 answer", got)
		}
		if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("the consumer of %s after the registration: %v", sessionID, err)
		}
	})
	t.Run("control: every read answered so until the budget ends", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		holdRouteBounds(rig.deps)
		const sessionID = "ses_leaderless_always"
		consumer, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatal("the test session names no consumer")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		consumers := rig.deps.consumers.consumers
		var reads atomic.Int32
		consumers.SetInfoFault(func(name string) error {
			if name != consumer {
				return nil
			}
			if reads.Add(1) >= 2 {
				cancel()
			}
			return leaderlessRead(name)
		})
		t.Cleanup(func() { consumers.SetInfoFault(nil) })

		var registration listenerwire.SubscribeRequest
		if err := json.Unmarshal([]byte(consumerRegistration(sessionID, "epoch-1")), &registration); err != nil {
			t.Fatalf("decode the registration: %v", err)
		}
		outcome, refused, unlock := rig.deps.consumers.consumerFor(ctx, nil, registration, store.InterestPlan{Topics: []string{contracts.LegacyAgentSubject(sessionID)}}, nil, sessionAsked{})
		unlock()
		if refused == nil || outcome.answer != nil {
			t.Fatalf("the registration whose every read was answered 10008 = %+v, refusal %+v; want a refusal", outcome, refused)
		}
		if refused.unanswered != nil || refused.filtered || refused.status != http.StatusServiceUnavailable || refused.Reason != refusal.ConsumerError {
			t.Fatalf("the refusal = %+v; want 503 %s for an answered call, with no filter settle", refused, refusal.ConsumerError)
		}
		if got := reads.Load(); got > 2 {
			t.Fatalf("the registration read its consumer %d times; want no read once its context ended", got)
		}
		if info, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
		}
	})
}

func leaderlessRead(consumer string) error {
	return fmt.Errorf("bus: read session consumer %s: %w", consumer, &jetstream.APIError{
		Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable",
	})
}

var leaderlessCreateAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.consumer_create_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)

func TestARegistrationWhoseCreateIsAnsweredLeaderlessCountsItAsMaybeWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		sessionID  string
		boundEnds  bool
		unanswered bool
	}{
		{name: "a later create is answered", sessionID: "ses_leaderless_create_then_answered"},
		{name: "every later create is answered so until the create's bound ends", sessionID: "ses_leaderless_create_then_refused", boundEnds: true},
		{name: "the create sent again has no answer when the create's bound ends", sessionID: "ses_leaderless_create_then_starting", boundEnds: true, unanswered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			admin := testnats.Connect(t, url)
			t.Cleanup(admin.Close)
			client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatalf("connect the listener: %v", err)
			}
			t.Cleanup(client.Close)
			relay := startSubjectStallRelay(t, url)
			rig := newSessionConsumerRigWithConnections(t, client, url, relay.relayed, nil, nil)
			holdRouteBounds(rig.deps)
			consumer, ok := bus.SessionConsumerName(tc.sessionID)
			if !ok {
				t.Fatal("the test session names no consumer")
			}
			create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer
			relay.stallFirst(1, create)
			body := consumerRegistration(tc.sessionID, "epoch-1")
			answerLeaderless := func(what string, returned func() bool) {
				dropped := testwait.Next(t, "the relay to drop the registration's create", &relay.dropped, func(request droppedRequest) bool {
					return request.subject == create
				})
				if dropped.reply == "" {
					t.Fatalf("the dropped create of %s named no reply subject", consumer)
				}
				testwait.Until(t, what, func() (struct{}, bool) {
					if returned() {
						return struct{}{}, true
					}
					if err := admin.Publish(dropped.reply, leaderlessCreateAnswer); err != nil {
						t.Fatalf("answer the dropped create: %v", err)
					}
					return struct{}{}, false
				})
			}

			if !tc.boundEnds {
				answered := routeAnswer(t, rig.mux.ServeHTTP, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
				var recorder *httptest.ResponseRecorder
				answerLeaderless("the registration whose create was answered 10008 to answer", func() bool {
					select {
					case recorder = <-answered:
						return true
					default:
						return false
					}
				})
				var answer subscribeAnswer
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
					t.Fatalf("the registration whose first create was answered 10008 = %d %s; want 200 with consumer delivery", recorder.Code, recorder.Body.String())
				}
				if _, err := rig.consumers.Info(testwait.Context(t), tc.sessionID); err != nil {
					t.Fatalf("the consumer of %s after the registration: %v", tc.sessionID, err)
				}
				return
			}

			clock := clocktest.New(time.Now())
			rig.deps.consumers.clock = clock
			start := clock.Now()
			relay.stall(create)
			consumers := rig.deps.consumers.consumers
			var creates atomic.Int32
			consumers.SetCreateFault(func(name string) error {
				if name != consumer || creates.Add(1) == 1 || tc.unanswered {
					return nil
				}
				return fmt.Errorf("%w: %w", bus.ErrConsumerWriteUnconfirmed, leaderlessRead(name))
			})
			t.Cleanup(func() { consumers.SetCreateFault(nil) })
			var registration listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(body), &registration); err != nil {
				t.Fatalf("decode the registration: %v", err)
			}
			type registered struct {
				outcome sessionDeliveryOutcome
				refusal *deliveryRefusal
			}
			answered := make(chan registered, 1)
			go func() {
				outcome, refusal, unlock := rig.deps.consumers.consumerFor(t.Context(), nil, registration, store.InterestPlan{Topics: []string{contracts.LegacyAgentSubject(tc.sessionID)}}, nil, sessionAsked{})
				unlock()
				answered <- registered{outcome, refusal}
			}()
			const sentAgain = "session consumer call answered that JetStream is temporarily unavailable; the registration sends it again"
			answerLeaderless("the create answered 10008 to be sent again", func() bool {
				return len(linesIn(rig.harness.logs.String(), sentAgain, map[string]any{"session_id": tc.sessionID})) > 0
			})
			if tc.unanswered {
				testwait.Next(t, "the relay to drop the create sent again", &relay.dropped, func(request droppedRequest) bool {
					return request.subject == create
				})
			} else {
				testwait.Until(t, "the create sent again to be answered 10008", func() (int32, bool) {
					sent := creates.Load()
					return sent, sent >= 2
				})
			}
			clock.Set(start.Add(rig.deps.consumers.createBound() - consumerCreateInfoShare))
			end := testwait.Receive(t, "the registration whose create's bound ended to answer", answered)
			underWay, starting := consumers.StartUnderWay(tc.sessionID)
			if tc.unanswered {
				if end.refusal != nil || end.outcome.answer == nil || !end.outcome.createLate {
					t.Fatalf("the registration whose create sent again brought no answer = %+v, refusal %+v; want the answer that its consumer is still starting", end.outcome, end.refusal)
				}
				if !starting || end.outcome.answer.ConsumerStart != underWay.StartSeq {
					t.Fatalf("the registration was told start %d with a create under way = %t at %d; want the start of the create under way", end.outcome.answer.ConsumerStart, starting, underWay.StartSeq)
				}
			} else {
				if end.refusal == nil || end.outcome.answer != nil {
					t.Fatalf("the registration whose every create was answered 10008 = %+v, refusal %+v; want a refusal", end.outcome, end.refusal)
				}
				if got := end.refusal; !got.filtered || got.unanswered != nil || got.status != http.StatusServiceUnavailable || got.Reason != refusal.ConsumerError {
					t.Fatalf("the refusal after creates answered 10008 = %+v; want 503 %s with filtered set, since such a create may have been made", got, refusal.ConsumerError)
				}
				if starting {
					t.Fatalf("a create at start %d is under way after every create was answered; want none", underWay.StartSeq)
				}
			}
			if info, err := rig.consumers.Info(testwait.Context(t), tc.sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("the consumer of %s after the registration = %+v (%v); want none, since the server saw no create", tc.sessionID, info, err)
			}
		})
	}
}
