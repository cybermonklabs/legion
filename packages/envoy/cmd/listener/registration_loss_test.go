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

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAnUnansweredRegistrationLossKeepsTheUnansweredRepairOutcome faults the registration's
// consumer info lookup (SetInfoFault) and reads the refusal twice: from consumerFor, which
// classifies it (sessionDelivery.refused), and from the /v1/interests/subscribe route. The loss
// rows (a request lost with its connection, bare and wrapped) and the reconnect row are
// unanswered: they keep the call's error and filter repair, and the route answers the
// bus-unavailable 503. The server-refusal row is the control: an answer the server sent stays
// the ordinary consumer_error refusal.
func TestAnUnansweredRegistrationLossKeepsTheUnansweredRepairOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		fault      error
		unanswered bool
		wantReason registrationRefusal
	}{
		{name: "lost request", fault: bus.ErrRequestLostWithConnection, unanswered: true},
		{name: "wrapped lost request", fault: fmt.Errorf("wrapped: %w", bus.ErrRequestLostWithConnection), unanswered: true},
		{name: "reconnecting", fault: bus.ErrReconnecting, unanswered: true},
		{
			name:       "server refusal",
			fault:      &jetstream.APIError{Code: http.StatusInternalServerError, Description: "consumer lookup refused"},
			wantReason: refusedConsumerError,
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
			outcome, refusal, unlock := delivery.consumerFor(t.Context(), nil, registration, []string{contracts.LegacyAgentSubject(sessionID)}, false, nil)
			unlock()
			if faulted.Load() == 0 {
				t.Fatal("the registration did not reach its consumer info fault")
			}
			if refusal == nil || outcome.answer != nil {
				t.Fatalf("the faulted consumer lookup answered %+v with refusal %+v, want no completed delivery", outcome, refusal)
			}
			if tc.unanswered {
				if !errors.Is(refusal.unanswered, tc.fault) {
					t.Errorf("the lost registration did not keep its unanswered repair outcome: unanswered = %v, reason = %q; want the original error %v", refusal.unanswered, refusal.Reason, tc.fault)
				}
				if !refusal.filtered || refusal.status != 0 || refusal.Error != "" || refusal.Reason != "" {
					t.Errorf("the unanswered consumer call became an ordinary refusal or lost its filter repair: %+v", refusal)
				}
			} else if refusal.unanswered != nil || refusal.filtered || refusal.status != http.StatusServiceUnavailable || refusal.Reason != tc.wantReason || refusal.Error == "" {
				t.Errorf("the server's refusal became unanswered repair: %+v, want 503 %s without filter repair", refusal, tc.wantReason)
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
			} else if answer.Reason != string(tc.wantReason) || answer.Error == "" || strings.HasPrefix(answer.Error, busUnansweredPrefix) {
				t.Errorf("the server's HTTP refusal became unanswered bus work: %s, want reason %s", recorder.Body.String(), tc.wantReason)
			}
			rig.requireNothingWritten(t, sessionID)
		})
	}
}
