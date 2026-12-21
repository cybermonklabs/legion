package notify

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The listener answers a publish it stored or kept with the envelope it stored (publishResponse,
// packages/envoy/cmd/listener/api.go), and that envelope may carry `role`, the role a message
// Dispatch's API sent for a route to a role was sent for. The field changes neither the stored
// holder of a 200 answer nor whether the listener kept a copy in a 202 answer.
func TestPublishReadsAnEnvelopeAnswerThatCarriesTheRoleFieldAsWithoutIt(t *testing.T) {
	const topic = "notifications.role.LEGION.legion-legion-LEGION-1-architect"
	envelope := map[string]any{
		"event_id":        "evt-role-field",
		"source":          "envoy",
		"source_event_id": "envoy.evt-role-field",
		"topic":           topic,
		"dedupe_key":      "legion-outbox:42",
		"issued_at":       1790000000000,
		"payload_summary": "pull-request-missing on LEGION-2",
		"payload":         `{"kind":"pull-request-missing"}`,
		"trace_id":        "trace-role-field",
		"holder":          "ses_holder",
		"holder_state":    "live",
	}
	withRole := maps.Clone(envelope)
	withRole["role"] = "legion-legion-LEGION-1-architect"
	for _, tc := range []struct {
		name   string
		status int
		keep   bool
		want   Delivery
	}{
		{"a delivered publish", http.StatusOK, false, Delivery{Holder: "ses_holder"}},
		{"a forwarded kept notice", http.StatusOK, true, Delivery{Holder: "ses_holder"}},
		{"a kept notice", http.StatusAccepted, true, Delivery{Kept: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(answer map[string]any) (Delivery, error) {
				body, err := json.Marshal(answer)
				if err != nil {
					t.Fatalf("encode the answer: %v", err)
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write(body)
				}))
				defer server.Close()
				publisher := New(server.URL, "").WithSourceSession("legion-daemon:LEGION")
				payload := map[string]string{"kind": "pull-request-missing"}
				if tc.keep {
					return publisher.PublishKeptNotice(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42", time.Hour)
				}
				holder, err := publisher.Publish(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42")
				return Delivery{Holder: holder}, err
			}

			delivery, err := read(envelope)
			if err != nil || delivery != tc.want {
				t.Fatalf("an answer without the field = %+v, %v; want %+v and no error", delivery, err, tc.want)
			}
			withRoleDelivery, err := read(withRole)
			if err != nil || withRoleDelivery != delivery {
				t.Fatalf("an answer with the field = %+v, %v; want %+v and no error", withRoleDelivery, err, delivery)
			}
		})
	}
}
