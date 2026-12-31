//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type FormIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func CreateFormIssue(t *testing.T, handler http.Handler, parent, title, spec string) FormIssue {
	t.Helper()
	body := map[string]any{"project": "ACME", "title": title, "spec": spec, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return DecodeBody[FormIssue](t, response)
}

func ReparentFormIssue(t *testing.T, handler http.Handler, issue, parent string) {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": parent}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("move %s under %s: status=%d body=%s", issue, parent, response.Code, response.Body.String())
	}
}

func RequestFormApproval(t *testing.T, handler http.Handler, artifactID string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"actor": SessionActor()}
	for key, value := range extra {
		body[key] = value
	}
	return SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", body)
}

func ReviewFormDocument(t *testing.T, handler http.Handler, artifactID, state, reason string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"state": state}
	if reason != "" {
		body["reason"] = reason
	}
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", body, "alice")
}

func ReviewFormVersion(t *testing.T, handler http.Handler, artifactID string, version int, state string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d/reviews", artifactID, version),
		map[string]any{"state": state}, "alice")
}

func LastIssueSeq(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var seq int
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from events where issue_key = $1`, issue).Scan(&seq); err != nil {
		t.Fatalf("read the newest event of %s: %v", issue, err)
	}
	return seq
}

func AskEventsAfter(t *testing.T, database *store.Store, issue string, seq int, ask, eventType string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and seq > $2 and type = $3 and payload->>'id' = $4
	`, issue, seq, eventType, ask).Scan(&count); err != nil {
		t.Fatalf("count the %s events of %s: %v", eventType, ask, err)
	}
	return count
}

func RestoreReason(line string) string {
	return "Dispatch did not open this approval request again, because 1 text breaks the form of The Spec.\n" + line +
		"\nFix each text, then request approval again."
}
