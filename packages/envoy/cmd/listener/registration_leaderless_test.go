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

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func leaderlessRead(consumer string) error {
	return fmt.Errorf("bus: read session consumer %s: %w", consumer, &jetstream.APIError{
		Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable",
	})
}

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
		outcome, refusal, unlock := rig.deps.consumers.consumerFor(ctx, nil, registration, []string{contracts.LegacyAgentSubject(sessionID)}, false, nil)
		unlock()
		if refusal == nil || outcome.answer != nil {
			t.Fatalf("the registration whose every read was answered 10008 = %+v, refusal %+v; want a refusal", outcome, refusal)
		}
		if refusal.unanswered != nil || refusal.filtered || refusal.status != http.StatusServiceUnavailable || refusal.Reason != refusedConsumerError {
			t.Fatalf("the refusal = %+v; want 503 %s for an answered call, with no filter settle", refusal, refusedConsumerError)
		}
		if got := reads.Load(); got > 2 {
			t.Fatalf("the registration read its consumer %d times; want no read once its context ended", got)
		}
		if info, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
		}
	})
}

func TestARegistrationRetriesAConsumerCallWithNoResponders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		boundEnds bool
		create    bool
	}{
		{name: "the next read is answered"},
		{name: "the budget ends before a second read", boundEnds: true},
		{name: "the budget ends before a second create", boundEnds: true, create: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			const sessionID = "ses_no_responders"
			consumer, ok := bus.SessionConsumerName(sessionID)
			if !ok {
				t.Fatal("the test session names no consumer")
			}
			delivery := rig.deps.consumers
			fake := clocktest.New(time.Now())
			delivery.clock = fake
			budget := delivery.registrationCallBudgetOr()
			setFault := delivery.consumers.SetInfoFault
			if tc.create {
				budget = delivery.createBound() - consumerCreateInfoShare
				setFault = delivery.consumers.SetCreateFault
			}
			var calls atomic.Int32
			setFault(func(name string) error {
				if name != consumer {
					return nil
				}
				if calls.Add(1) > 1 {
					if !tc.boundEnds {
						return nil
					}
					fake.Advance(budget)
				}
				return fmt.Errorf("bus: session consumer %s: %w", name, nats.ErrNoResponders)
			})
			t.Cleanup(func() { setFault(nil) })

			body := consumerRegistration(sessionID, "epoch-1")
			if !tc.boundEnds {
				answer := rig.subscribe(t, body)
				if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
					t.Fatalf("the registration whose first read had no responders = %s; want consumer delivery", answer.raw)
				}
				if got := calls.Load(); got < 2 {
					t.Fatalf("the registration read its consumer %d time(s); want a read after no responder took the first one", got)
				}
				if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
					t.Fatalf("the consumer of %s after the registration: %v", sessionID, err)
				}
				return
			}

			var registration listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(body), &registration); err != nil {
				t.Fatalf("decode the registration: %v", err)
			}
			outcome, refusal, unlock := delivery.consumerFor(t.Context(), nil, registration, []string{contracts.LegacyAgentSubject(sessionID)}, false, nil)
			unlock()
			if refusal == nil || outcome.answer != nil || refusal.filtered || refusal.unanswered != nil || refusal.Reason != refusedConsumerError {
				t.Fatalf("the registration with no responders = %+v, refusal %+v; want consumer_error, since nothing took the call, with no filter settle", outcome, refusal)
			}
			if !strings.Contains(refusal.Error, "could not be read or created") {
				t.Errorf("the refusal's error = %q; want the consumer named as one the listener could not give", refusal.Error)
			}
			if got := calls.Load(); got != 2 {
				t.Errorf("the registration made %d consumer calls; want one retry and no call after the budget ended", got)
			}
			if info, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
			}
		})
	}
}

var leaderlessCreateAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.consumer_create_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)

func TestARegistrationWhoseCreateIsAnsweredLeaderlessCountsItAsMaybeWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sessionID string
		boundEnds bool
	}{
		{name: "a later create is answered", sessionID: "ses_leaderless_create_then_answered"},
		{name: "no later create is answered before the create's bound ends", sessionID: "ses_leaderless_create_then_refused", boundEnds: true},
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
			var registration listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(body), &registration); err != nil {
				t.Fatalf("decode the registration: %v", err)
			}
			refused := make(chan *deliveryRefusal, 1)
			go func() {
				outcome, refusal, unlock := rig.deps.consumers.consumerFor(t.Context(), nil, registration, []string{contracts.LegacyAgentSubject(tc.sessionID)}, false, nil)
				unlock()
				if outcome.answer != nil {
					refusal = nil
				}
				refused <- refusal
			}()
			const sentAgain = "session consumer call answered that JetStream is temporarily unavailable; the registration sends it again"
			answerLeaderless("the create answered 10008 to be sent again", func() bool {
				return len(linesIn(rig.harness.logs.String(), sentAgain, map[string]any{"session_id": tc.sessionID})) > 0
			})
			testwait.Next(t, "the relay to drop the create sent again", &relay.dropped, func(request droppedRequest) bool {
				return request.subject == create
			})
			clock.Set(start.Add(rig.deps.consumers.createBound() - consumerCreateInfoShare))
			refusal := testwait.Receive(t, "the registration whose create's bound ended to answer", refused)
			if refusal == nil {
				t.Fatal("the registration whose create was answered 10008 and never answered after was given a consumer; want a refusal")
			}
			if !refusal.filtered || !errors.Is(refusal.unanswered, errConsumerCallUnanswered) {
				t.Fatalf("the refusal after a create answered 10008 and then not answered = %+v; want the bus's no answer with filtered set, since that create may have been made", refusal)
			}
			if info, err := rig.consumers.Info(testwait.Context(t), tc.sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none, since the server saw no create", tc.sessionID, info, err)
			}
		})
	}
}

func TestACreateThatGotNoAnswerJoinedWithAReadThatFoundNoResponderMayHaveLanded(t *testing.T) {
	t.Parallel()
	createUnanswered := fmt.Errorf("create session consumer: %w", context.DeadlineExceeded)
	readNoResponder := fmt.Errorf("read session consumer: %w", nats.ErrNoResponders)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "a create with no answer, then a read no responder took", err: fmt.Errorf("launch: %w", errors.Join(createUnanswered, readNoResponder)), want: true},
		{name: "a call no responder took", err: readNoResponder, want: false},
		{name: "a create and a read that no responder took", err: errors.Join(fmt.Errorf("create: %w", nats.ErrNoResponders), readNoResponder), want: false},
		{name: "a create with no answer", err: createUnanswered, want: true},
	} {
		if got := consumerWriteMayHaveLanded(tc.err); got != tc.want {
			t.Errorf("%s: consumerWriteMayHaveLanded(%v) = %t; want %t", tc.name, tc.err, got, tc.want)
		}
	}
}
