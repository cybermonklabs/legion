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

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// leaderlessRead is the error of a read of consumer that a member of the hub answered 503 with
// err_code 10008, "JetStream system temporarily unavailable", as the session consumers' read wraps
// it (bus.SessionConsumers.Ensure).
func leaderlessRead(consumer string) error {
	return fmt.Errorf("bus: read session consumer %s: %w", consumer, &jetstream.APIError{
		Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable",
	})
}

// A registration whose read of the session's consumer the hub answers 503 err_code 10008 reads it
// again within the registration's budget, and is answered 200 with the consumer created once a
// read is answered. nats-server answers that code while the member that took the call knows no
// leader of the meta group or of the consumer's own group, before it acts on the call, so the
// answer changed nothing on the server. The fault (SetInfoFault) answers the first read of the
// session's consumer so and lets every later one through. The control answers every read so and
// ends the registration's context at the second: the registration is refused as before, 503
// consumer_error, and the refusal records an answered call, so no filter settle follows it
// (deliveryRefusal.filtered), and no consumer is created.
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
		outcome, refusal, unlock := rig.deps.consumers.consumerFor(ctx, rig.deps, registration, []string{contracts.LegacyAgentSubject(sessionID)}, false)
		unlock()
		if refusal == nil || outcome.answer != nil {
			t.Fatalf("the registration whose every read was answered 10008 = %+v, refusal %+v; want a refusal", outcome, refusal)
		}
		if refusal.unanswered != nil || refusal.filtered || refusal.status != http.StatusServiceUnavailable || refusal.Reason != deliveryReasonConsumerError {
			t.Fatalf("the refusal = %+v; want 503 %s for an answered call, with no filter settle", refusal, deliveryReasonConsumerError)
		}
		if got := reads.Load(); got > 2 {
			t.Fatalf("the registration read its consumer %d times; want no read once its context ended", got)
		}
		if info, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
		}
	})
}

// leaderlessCreateAnswer is the answer a member of the hub that knows no meta leader gives a consumer
// create, 503 err_code 10008, as nats-server writes it.
var leaderlessCreateAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.consumer_create_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)

// A registration whose create of the session's consumer the hub answers 503 err_code 10008 counts
// that create as one that may have been made: every server takes a JetStream API request on a plain
// subscription, so a member that knows no meta leader answers so while the meta leader may apply the
// same create. The registration sends the call again within its budget, and is answered 200 with the
// consumer once a later create is answered. When a later call fails instead, its refusal says the
// filter may be on the consumer (deliveryRefusal.filtered), so the registration settles it against
// the bucket's row, whatever that later call's own answer was. The relay in front of the session
// consumers' connection drops the first create, so the server never sees it, and the row answers it
// 10008 on its reply subject, as such a member would. In the second row the server refuses the
// create sent again (SetCreateFault), and the read of the consumer that create's unknown first
// answer calls for (sessionDelivery.createConsumer) is answered 10008 too (SetInfoFault).
func TestARegistrationWhoseCreateIsAnsweredLeaderlessCountsItAsMaybeWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sessionID string
		// laterReadFails refuses the create sent after the 10008 answer, and answers the read
		// after it 10008 too.
		laterReadFails bool
	}{
		{name: "a later create is answered", sessionID: "ses_leaderless_create_then_answered"},
		{name: "a later create is refused and the read after it answered 10008", sessionID: "ses_leaderless_create_then_refused", laterReadFails: true},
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
			// answerLeaderless answers the dropped create 10008 until returned reports that the call
			// waiting on it has returned: the answer reaches the client only once the server holds
			// the reply subscription the client sent just before the create.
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

			if !tc.laterReadFails {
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

			consumers := rig.deps.consumers.consumers
			var reads, creates atomic.Int32
			consumers.SetInfoFault(func(name string) error {
				if name != consumer || reads.Add(1) < 2 {
					return nil
				}
				return leaderlessRead(name)
			})
			consumers.SetCreateFault(func(name string) error {
				if name != consumer || creates.Add(1) < 2 {
					return nil
				}
				return fmt.Errorf("bus: create session consumer %s: %w", name, &jetstream.APIError{
					Code: http.StatusBadRequest, ErrorCode: 10013, Description: "consumer name already in use",
				})
			})
			t.Cleanup(func() {
				consumers.SetInfoFault(nil)
				consumers.SetCreateFault(nil)
			})
			var registration listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(body), &registration); err != nil {
				t.Fatalf("decode the registration: %v", err)
			}
			refused := make(chan *deliveryRefusal, 1)
			go func() {
				outcome, refusal, unlock := rig.deps.consumers.consumerFor(t.Context(), rig.deps, registration, []string{contracts.LegacyAgentSubject(tc.sessionID)}, false)
				unlock()
				if outcome.answer != nil {
					refusal = nil
				}
				refused <- refusal
			}()
			var refusal *deliveryRefusal
			answerLeaderless("the registration whose create was answered 10008 to end", func() bool {
				select {
				case refusal = <-refused:
					return true
				default:
					return false
				}
			})
			if refusal == nil {
				t.Fatal("the registration whose create was answered 10008 and whose next read was too was given a consumer; want a refusal")
			}
			if !refusal.filtered || refusal.unanswered != nil || refusal.status != http.StatusServiceUnavailable || refusal.Reason != deliveryReasonConsumerError {
				t.Fatalf("the refusal after a create answered 10008 = %+v; want 503 %s with filtered set, since that create may have been made", refusal, deliveryReasonConsumerError)
			}
		})
	}
}
