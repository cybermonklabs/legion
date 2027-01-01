//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type testDecisionBlockCheck struct {
	BlockID     string                    `json:"block_id"`
	Question    string                    `json:"question"`
	Suggestions *displaymodel.Suggestions `json:"suggestions"`
}

func DecisionBlockChecksOf(t *testing.T, response *httptest.ResponseRecorder) ([]testDecisionBlockCheck, bool) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", response.Code, response.Body.String())
	}
	var envelope struct {
		Advice map[string]json.RawMessage `json:"advice"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode edit response: %v", err)
	}
	raw, present := envelope.Advice["decision_block_checks"]
	if !present {
		return nil, false
	}
	var checks []testDecisionBlockCheck
	if err := json.Unmarshal(raw, &checks); err != nil {
		t.Fatalf("decode decision_block_checks %s: %v", raw, err)
	}
	return checks, true
}

type DecisionBlockRow struct {
	IssueKey   *string
	ArtifactID *string
	BlockID    string
	Outcome    string
	Reason     *string
	ActorID    string
}

func ReadDecisionBlockRows(t *testing.T, database *store.Store) []DecisionBlockRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select source_issue_key, source_artifact_id::text, source_block_id, outcome, reason, actor_id
		  from related_checks where source_kind = 'decision_block' order by created_at, source_block_id`)
	if err != nil {
		t.Fatalf("read ask block checks: %v", err)
	}
	defer rows.Close()
	var found []DecisionBlockRow
	for rows.Next() {
		var row DecisionBlockRow
		if err := rows.Scan(&row.IssueKey, &row.ArtifactID, &row.BlockID, &row.Outcome, &row.Reason, &row.ActorID); err != nil {
			t.Fatalf("scan ask block check: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask block checks: %v", err)
	}
	return found
}

func EditDocument(t *testing.T, handler http.Handler, artifactID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", body, "alice")
}

func InsertAtEnd(markdown string) map[string]any {
	return map[string]any{"ops": []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}}}
}

func StartJSONRequest(t *testing.T, ctx context.Context, handler http.Handler, method, target string, body map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := NewDispatchRequest(t, method, target, body, "alice").WithContext(ctx)
	response := httptest.NewRecorder()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		handler.ServeHTTP(response, request)
		done <- response
	}()
	return done
}
