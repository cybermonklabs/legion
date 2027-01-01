//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go/jetstream"
)

func TestAnUnansweredRegistrationLossKeepsTheUnansweredRepairOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		fault      error
		unanswered bool
		wantReason refusal.Cause
	}{
		{name: "lost request", fault: bus.ErrRequestLostWithConnection, unanswered: true},
		{name: "wrapped lost request", fault: fmt.Errorf("wrapped: %w", bus.ErrRequestLostWithConnection), unanswered: true},
		{name: "reconnecting", fault: bus.ErrReconnecting, unanswered: true},
		{
			name:       "server refusal",
			fault:      &jetstream.APIError{Code: http.StatusInternalServerError, Description: "consumer lookup refused"},
			wantReason: refusal.ConsumerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			holdRouteBounds(rig.deps)
			const sessionID = "ses_registration_loss"
			consumer, ok := bus.SessionConsumerName(sessionID)
			if !ok {
				t.Fatal("the test session names no consumer")
			}
			delivery := rig.deps.consumers
			var faulted atomic.Int32
			delivery.consumers.SetInfoFault(func(name string) error {
				if name == consumer {
					faulted.Add(1)
					return tc.fault
				}
				return nil
			})
			t.Cleanup(func() { delivery.consumers.SetInfoFault(nil) })

			body := consumerRegistration(sessionID, "epoch-1")
			var registration listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(body), &registration); err != nil {
				t.Fatalf("decode the registration: %v", err)
			}
			outcome, refused, unlock := delivery.consumerFor(t.Context(), nil, registration, store.InterestPlan{Topics: []string{contracts.LegacyAgentSubject(sessionID)}}, nil, sessionAsked{})
			unlock()
			if faulted.Load() == 0 {
				t.Fatal("the registration did not reach its consumer info fault")
			}
			if refused == nil || outcome.answer != nil {
				t.Fatalf("the faulted consumer lookup answered %+v with refusal %+v, want no completed delivery", outcome, refused)
			}
			if tc.unanswered {
				if !errors.Is(refused.unanswered, tc.fault) {
					t.Errorf("the lost registration did not keep its unanswered repair outcome: unanswered = %v, reason = %q; want the original error %v", refused.unanswered, refused.Reason, tc.fault)
				}
				if !refused.filtered || refused.status != 0 || refused.Error != "" || refused.Reason != (refusal.Cause{}) {
					t.Errorf("the unanswered consumer call became an ordinary refusal or lost its filter repair: %+v", refused)
				}
			} else if refused.unanswered != nil || refused.filtered || refused.status != http.StatusServiceUnavailable || refused.Reason != tc.wantReason || refused.Error == "" {
				t.Errorf("the server's refusal became unanswered repair: %+v, want 503 %s without filter repair", refused, tc.wantReason)
			}

			beforeRoute := faulted.Load()
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
			if faulted.Load() == beforeRoute {
				t.Fatal("the registration route did not reach its consumer info fault")
			}
			var answer struct {
				Error    string                       `json:"error"`
				Reason   string                       `json:"reason"`
				Delivery *listenerwire.DeliveryAnswer `json:"delivery"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the registration's HTTP answer %s: %v", recorder.Body.String(), err)
			}
			if recorder.Code != http.StatusServiceUnavailable || answer.Delivery != nil {
				t.Fatalf("the faulted registration answered %d %s, want 503 without completed delivery", recorder.Code, recorder.Body.String())
			}
			if tc.unanswered {
				if recorder.Header().Get("Retry-After") != "1" || !strings.HasPrefix(answer.Error, busUnansweredPrefix) || !strings.Contains(answer.Error, tc.fault.Error()) || answer.Reason != "" {
					t.Errorf("the lost registration's HTTP answer lost unanswered bus work: status %d, Retry-After %q, body %s", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
				}
			} else if answer.Reason != tc.wantReason.String() || answer.Error == "" || strings.HasPrefix(answer.Error, busUnansweredPrefix) {
				t.Errorf("the server's HTTP refusal became unanswered bus work: %s, want reason %s", recorder.Body.String(), tc.wantReason)
			}
			rig.requireNothingWritten(t, sessionID)
		})
	}
}
