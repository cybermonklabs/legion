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
				id, kind, apiError   string
				wantError            bool
			}{
				{name: "committed", answer: "committed", reason: "null", status: http.StatusOK},
				{name: "refused", answer: "refused", reason: `"run_epoch_stale"`, status: http.StatusConflict},
				{name: "different request", answer: "committed", reason: "null", status: http.StatusOK, id: "00000000-0000-4000-8000-000000000002", wantError: true},
				{name: "different kind", answer: "committed", reason: "null", status: http.StatusOK, kind: "not_this_kind", wantError: true},
				{name: "API refusal", status: http.StatusForbidden, apiError: `{"code":"FORBIDDEN","error":"wrong actor"}`, wantError: true},
				{name: "committed with failing HTTP status", answer: "committed", reason: "null", status: http.StatusConflict, wantError: true},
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
						if tc.apiError != "" {
							_, _ = w.Write([]byte(tc.apiError))
							return
						}
						id, kind := requestID, row.kind
						if tc.id != "" {
							id = tc.id
						}
						if tc.kind != "" {
							kind = tc.kind
						}
						fmt.Fprintf(w, `{"request_id":%q,"request_kind":%q,"answer":%q,"reason":%s,"current_revision":19,"result":null}`, id, kind, tc.answer, tc.reason)
					}))
					defer server.Close()
					got, err := New(server.URL, 1, nil).PostQueuedEngineRequest(t.Context(), issue, row.kind, requestID, json.RawMessage(request))
					if tc.wantError {
						if err == nil || got.RequestID != "" {
							t.Fatalf("unusable response produced %+v, %v", got, err)
						}
						var httpErr *Error
						if tc.status != http.StatusOK && !errors.As(err, &httpErr) {
							t.Fatalf("HTTP %d produced %T, want *Error: %v", tc.status, err, err)
						}
						return
					}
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
