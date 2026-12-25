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
	withEpoch := maps.Clone(envelope)
	withEpoch["holder_epoch"] = int64(1794992400000000)
	for _, tc := range []struct {
		name   string
		status int
		keep   bool
		notice bool
		want   Delivery
	}{
		{"a delivered publish", http.StatusOK, false, false, Delivery{Holder: "ses_holder"}},
		{"a forwarded kept publish", http.StatusOK, true, false, Delivery{Holder: "ses_holder"}},
		{"a kept publish", http.StatusAccepted, true, false, Delivery{Kept: true}},
		{"a forwarded kept notice", http.StatusOK, true, true, Delivery{Holder: "ses_holder"}},
		{"a kept notice", http.StatusAccepted, true, true, Delivery{Kept: true}},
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
				if tc.notice {
					return publisher.PublishKeptNotice(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42", NoticeWindow{KeepFor: time.Hour})
				}
				if tc.keep {
					kept, holder, err := publisher.PublishKept(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42")
					return Delivery{Holder: holder, Kept: kept}, err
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
			withEpochDelivery, err := read(withEpoch)
			if err != nil || withEpochDelivery != delivery {
				t.Fatalf("an answer with holder_epoch = %+v, %v; want %+v and no error, as without it", withEpochDelivery, err, delivery)
			}
		})
	}
}
