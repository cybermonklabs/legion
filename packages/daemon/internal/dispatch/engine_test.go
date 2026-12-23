package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPostQueuedEngineRequests(t *testing.T) {
	t.Parallel()
	const requestID = "00000000-0000-4000-8000-000000000001"
	const issue = "RIG-12"
	request := fmt.Sprintf(`{"request_id":%q,"run_epoch":3,"mode_epoch":1,"expected_revision":18}`, requestID)
	for _, row := range []struct {
		path, kind string
	}{
		{"architect-authority", "architect_authority"},
		{"admission-grants", "admission_grant"},
		{"obligations", "obligation"},
		{"session-facts", "session_fact"},
		{"close-requests", "close_request"},
	} {
		t.Run(row.path, func(t *testing.T) {
			for _, tc := range []struct {
				name, answer, reason string
				status               int
			}{
				{"committed", "committed", "null", http.StatusOK},
				{"refused", "refused", `"run_epoch_stale"`, http.StatusConflict},
			} {
				t.Run(tc.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, err := io.ReadAll(r.Body)
						if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/"+issue+"/"+row.path ||
							err != nil || string(body) != request {
							http.Error(w, "wrong engine request", http.StatusBadRequest)
							return
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(tc.status)
						fmt.Fprintf(w, `{"request_id":%q,"request_kind":%q,"answer":%q,"reason":%s,"current_revision":19,"result":null}`, requestID, row.kind, tc.answer, tc.reason)
					}))
					defer server.Close()
					got, err := New(server.URL, 1, nil).PostQueuedEngineRequest(t.Context(), issue, row.kind, requestID, json.RawMessage(request))
					if err != nil || got.RequestID != requestID || got.RequestKind != row.kind || got.Answer != tc.answer || got.CurrentRevision != 19 {
						t.Fatalf("posted request: got %+v and %v", got, err)
					}
					if tc.name == "refused" && (got.Reason == nil || *got.Reason != "run_epoch_stale") {
						t.Fatalf("refused request did not keep its reason: %+v", got)
					}
				})
			}
		})
	}
}

func TestPostQueuedEngineRequestRejectsUnrelatedAndUncommittedAnswers(t *testing.T) {
	t.Parallel()
	const id = "00000000-0000-4000-8000-000000000001"
	const otherID = "00000000-0000-4000-8000-000000000002"
	request := json.RawMessage(fmt.Sprintf(`{"request_id":%q}`, id))
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"different request", fmt.Sprintf(`{"request_id":%q,"request_kind":"session_fact","answer":"committed"}`, otherID), http.StatusOK},
		{"different kind", fmt.Sprintf(`{"request_id":%q,"request_kind":"obligation","answer":"committed"}`, id), http.StatusOK},
		{"API refusal", `{"code":"FORBIDDEN","error":"wrong actor"}`, http.StatusForbidden},
		{"committed with failing HTTP status", fmt.Sprintf(`{"request_id":%q,"request_kind":"session_fact","answer":"committed"}`, id), http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			answer, err := New(server.URL, 1, nil).PostQueuedEngineRequest(t.Context(), "RIG-12", "session_fact", id, request)
			if err == nil || answer.RequestID != "" {
				t.Fatalf("unusable response produced %+v, %v", answer, err)
			}
			if tc.status != http.StatusOK {
				var httpErr *Error
				if !errors.As(err, &httpErr) {
					t.Fatalf("HTTP %d produced %T, want *Error: %v", tc.status, err, err)
				}
			}
		})
	}
}
