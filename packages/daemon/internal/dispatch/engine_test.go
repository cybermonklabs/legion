package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestPostEngineRequests(t *testing.T) {
	t.Parallel()
	const requestID = "00000000-0000-4000-8000-000000000001"
	const issue = "RIG-12"
	for _, row := range []struct {
		path, kind string
		post       func(context.Context, *HTTPClient) (engineevent.EngineHTTPAnswer, error)
	}{
		{"architect-authority", "architect_authority", func(ctx context.Context, client *HTTPClient) (engineevent.EngineHTTPAnswer, error) {
			return client.PostEngineArchitectAuthority(ctx, issue, engineevent.EngineArchitectAuthorityRequest{RequestID: requestID})
		}},
		{"admission-grants", "admission_grant", func(ctx context.Context, client *HTTPClient) (engineevent.EngineHTTPAnswer, error) {
			return client.PostEngineAdmissionGrant(ctx, issue, engineevent.EngineAdmissionGrantRequest{RequestID: requestID})
		}},
		{"obligations", "obligation", func(ctx context.Context, client *HTTPClient) (engineevent.EngineHTTPAnswer, error) {
			return client.PostEngineObligation(ctx, issue, engineevent.EngineObligationRequest{RequestID: requestID})
		}},
		{"session-facts", "session_fact", func(ctx context.Context, client *HTTPClient) (engineevent.EngineHTTPAnswer, error) {
			return client.PostEngineSessionFact(ctx, issue, engineevent.EngineSessionFactRequest{RequestID: requestID})
		}},
		{"close-requests", "close_request", func(ctx context.Context, client *HTTPClient) (engineevent.EngineHTTPAnswer, error) {
			return client.PostEngineCloseRequest(ctx, issue, engineevent.EngineCloseRequest{RequestID: requestID})
		}},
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
						var body struct {
							RequestID string `json:"request_id"`
						}
						if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/"+issue+"/"+row.path ||
							json.NewDecoder(r.Body).Decode(&body) != nil || body.RequestID != requestID {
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
					got, err := row.post(t.Context(), New(server.URL, 1, nil))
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
					if err != nil || got.RequestID != requestID || got.Answer != tc.answer || got.CurrentRevision != 19 {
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
