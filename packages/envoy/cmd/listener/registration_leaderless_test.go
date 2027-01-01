package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func leaderlessRead(consumer string) error {
	return fmt.Errorf("bus: read session consumer %s: %w", consumer, &jetstream.APIError{
		Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable",
	})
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
			got := testwait.Receive(t, "the registration whose create's bound ended to answer", refused)
			if got == nil {
				t.Fatal("the registration whose create was answered 10008 and never answered after was given a consumer; want a refusal")
			}
			if !got.filtered || got.unanswered != nil || got.status != http.StatusServiceUnavailable || got.Reason != refusal.ConsumerError {
				t.Fatalf("the refusal after a create answered 10008 = %+v; want 503 %s with filtered set, since that create may have been made", got, refusal.ConsumerError)
			}
			if info, err := rig.consumers.Info(testwait.Context(t), tc.sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none, since the server saw no create", tc.sessionID, info, err)
			}
		})
	}
}
