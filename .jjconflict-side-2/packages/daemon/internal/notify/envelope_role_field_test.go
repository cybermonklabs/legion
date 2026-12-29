package notify

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPublishReadsAnEnvelopeAnswerThatCarriesTheRoleFieldAsWithoutIt(t *testing.T) {
	const topic = "notifications.role.legion-legion-legion-1-architect"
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
	withRole["role"] = "legion-legion-legion-1-architect"
	withEpoch := maps.Clone(envelope)
	withEpoch["holder_epoch"] = int64(1794992400000000)
	for _, tc := range []struct {
		name     string
		status   int
		keep     bool
		wantKept bool
	}{
		{"a delivered publish", http.StatusOK, false, false},
		{"a delivered kept publish", http.StatusOK, true, false},
		{"a kept publish", http.StatusAccepted, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(answer map[string]any) (bool, error) {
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
				publisher := New(server.URL, "")
				payload := map[string]string{"kind": "pull-request-missing"}
				if tc.keep {
					taken, err := publisher.PublishKept(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42")
					return taken.Kept, err
				}
				_, err = publisher.Publish(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42")
				return false, err
			}

			kept, err := read(envelope)
			if err != nil || kept != tc.wantKept {
				t.Fatalf("an answer without the field = kept %t, %v; want kept %t and no error", kept, err, tc.wantKept)
			}
			keptWithRole, errWithRole := read(withRole)
			if errWithRole != nil || keptWithRole != kept {
				t.Fatalf("an answer with the field = kept %t, %v; want kept %t and no error, as without it", keptWithRole, errWithRole, kept)
			}
			keptWithEpoch, errWithEpoch := read(withEpoch)
			if errWithEpoch != nil || keptWithEpoch != kept {
				t.Fatalf("an answer with holder_epoch = kept %t, %v; want kept %t and no error, as without it", keptWithEpoch, errWithEpoch, kept)
			}
		})
	}
}
