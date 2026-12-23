package notify

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The listener answers a publish it stored or kept with the envelope it stored (publishResponse,
// packages/envoy/cmd/listener/api.go), and that envelope may carry `role`, the role a message
// Dispatch's API sent for a route to a role was sent for, and the holder epoch of a role frame it
// forwarded: `holder_epoch` alone, or beside the `holder_generation` a role lease's writer adds
// (the pair). publish reads such an answer by its status, and a 200 for the holder it names
// (storedFor), so an answer with any of those fields reads as the answer without them: a 200 is a
// delivered notice for the same holder, and a kept publish's 202 is a kept one. publish orders no
// epochs.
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
	withField := func(fields map[string]any) map[string]any {
		answer := maps.Clone(envelope)
		maps.Copy(answer, fields)
		return answer
	}
	forms := []struct {
		name   string
		answer map[string]any
	}{
		{"role", withField(map[string]any{"role": "legion-legion-legion-1-architect"})},
		{"the holder epoch alone", withField(map[string]any{"holder_epoch": int64(1794992400000000)})},
		{"the holder epoch and generation", withField(map[string]any{"holder_epoch": int64(1794992400000000), "holder_generation": 3})},
	}
	// What a publish's answer says: whether it kept the message, the holder a delivered one was
	// stored for, and the error it read.
	type result struct {
		kept   bool
		holder string
		err    string
	}
	for _, tc := range []struct {
		name   string
		status int
		keep   bool
		want   result
	}{
		{"a delivered publish", http.StatusOK, false, result{holder: "ses_holder"}},
		{"a delivered kept publish", http.StatusOK, true, result{}},
		{"a kept publish", http.StatusAccepted, true, result{kept: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(answer map[string]any) result {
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
				var got result
				if tc.keep {
					got.kept, _, err = publisher.PublishKept(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42")
				} else {
					got.holder, err = publisher.Publish(context.Background(), topic, "pull-request-missing on LEGION-2", payload, "legion-outbox:42")
				}
				if err != nil {
					got.err = err.Error()
				}
				return got
			}

			without := read(envelope)
			if without != tc.want {
				t.Fatalf("an answer without the fields = %+v, want %+v", without, tc.want)
			}
			for _, form := range forms {
				if got := read(form.answer); got != without {
					t.Fatalf("an answer with %s = %+v, want %+v, as without it", form.name, got, without)
				}
			}
		})
	}
}
