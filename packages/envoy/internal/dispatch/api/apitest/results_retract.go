//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RecordResultAsSession(t *testing.T, handler http.Handler, issue, session string, body map[string]any) displaymodel.CheckResult {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("record a result on %s as %s: status=%d body=%s", issue, session, response.Code, response.Body.String())
	}
	return DecodeBody[RecordedResult](t, response).Result
}

func RetractAsSession(t *testing.T, handler http.Handler, resultID, session, reason string) *httptest.ResponseRecorder {
	t.Helper()
	return BearerRequest(t, handler, http.MethodPost, "/api/v1/results/"+resultID+"/retract", map[string]any{
		"actor": map[string]any{"kind": "session", "id": session}, "reason": reason,
	})
}

func RetractAsPerson(t *testing.T, handler http.Handler, resultID, reason string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/results/"+resultID+"/retract",
		map[string]any{"reason": reason}, "alice")
}

func StoredRetraction(t *testing.T, database *store.Store, resultID string) (model.CheckResultRetraction, bool) {
	t.Helper()
	var retraction model.CheckResultRetraction
	var actorJSON []byte
	err := database.Pool.QueryRow(context.Background(), `
		select result_id::text, reason, session, actor, created_at, event_seq
		from check_result_retractions where result_id = $1
	`, resultID).Scan(&retraction.ResultID, &retraction.Reason, &retraction.Session,
		&actorJSON, &retraction.CreatedAt, &retraction.EventSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CheckResultRetraction{}, false
	}
	if err != nil {
		t.Fatalf("read the retraction of %s: %v", resultID, err)
	}
	if err := json.Unmarshal(actorJSON, &retraction.Actor); err != nil {
		t.Fatalf("read the actor of %s's retraction: %v", resultID, err)
	}
	return retraction, true
}

func RetractionEventsOn(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type = 'result.retracted'
	`, key).Scan(&count); err != nil {
		t.Fatalf("count %s's result.retracted events: %v", key, err)
	}
	return count
}
