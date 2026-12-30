//go:build testhooks

package apitest

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	StepStart = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	StepEnd   = StepStart.Add(25 * time.Minute)
)

func StepIdentity(actor map[string]any) map[string]any {
	return map[string]any{
		"actor": actor, "task": "default", "step": 2, "kind": "step", "role": "implementer",
		"type": "implementation", "generation": 1,
	}
}

// AcceptanceBody is the assignee's passing acceptance step of acme/widgets#12, with no actor.
func AcceptanceBody() map[string]any {
	return map[string]any{
		"task": "default", "step": 4, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": StepEnd, "repo": "acme/widgets", "pull_request": 12,
	}
}

func ImplementerStart(actor map[string]any) map[string]any {
	body := StepIdentity(actor)
	body["agent"] = "legion-leg-leg-1-implementer"
	body["started_at"] = StepStart
	return body
}

func ImplementerEnd(actor map[string]any, result string, at time.Time) map[string]any {
	body := StepIdentity(actor)
	body["result"] = result
	body["ended_at"] = at
	body["model"] = "anthropic/claude-opus-5"
	return body
}

func WithFields(body map[string]any, more map[string]any) map[string]any {
	merged := maps.Clone(body)
	maps.Copy(merged, more)
	return merged
}

func PutStep(t *testing.T, daemon ProvenDaemon, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return DaemonStepRequest(t, daemon, "/api/v1/issues/"+issue+"/steps/"+id, body)
}

func PutStepOK(t *testing.T, daemon ProvenDaemon, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := PutStep(t, daemon, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: status=%d body=%s, want 200", id, issue, response.Code, response.Body.String())
	}
	return DecodeBody[model.StepRecord](t, response)
}

func ReadSteps(t *testing.T, handler http.Handler, issue string) model.IssueSteps {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the steps of %s: status=%d body=%s, want 200", issue, response.Code, response.Body.String())
	}
	return DecodeBody[model.IssueSteps](t, response)
}

func StepsOf(t *testing.T, handler http.Handler, issue string) []model.StepRecord {
	t.Helper()
	var steps []model.StepRecord
	for _, task := range ReadSteps(t, handler, issue).Tasks {
		steps = append(steps, task.Steps...)
	}
	return steps
}

func StepOf(t *testing.T, handler http.Handler, issue, id string) model.StepRecord {
	t.Helper()
	steps := StepsOf(t, handler, issue)
	index := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the read of %s does not list the run %s", issue, id)
	}
	return steps[index]
}

type RecordedEvent[P any] struct {
	ID       int64
	IssueKey *string
	Seq      int
	Actor    model.Actor
	Notify   bool
	Record   P
}

func recordedEventsOf[P any](t *testing.T, database *store.Store, issue, eventType string) []RecordedEvent[P] {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, issue_key, seq, actor, notify, payload from events
		where type = $1 and payload ->> 'issue' = $2 order by id`, eventType, issue)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, issue, err)
	}
	defer rows.Close()
	var recorded []RecordedEvent[P]
	for rows.Next() {
		var event RecordedEvent[P]
		var actor, payload []byte
		if err := rows.Scan(&event.ID, &event.IssueKey, &event.Seq, &actor, &event.Notify, &payload); err != nil {
			t.Fatalf("scan a %s event of %s: %v", eventType, issue, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode a %s actor %s: %v", eventType, actor, err)
		}
		if err := json.Unmarshal(payload, &event.Record); err != nil {
			t.Fatalf("decode a %s payload %s: %v", eventType, payload, err)
		}
		recorded = append(recorded, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, issue, err)
	}
	return recorded
}

func StepEventsOf(t *testing.T, database *store.Store, issue string) []RecordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.StepRecordedEventPayload](t, database, issue, model.StepRecordedEventType)
}

func OwnedByNoIssue[P any](t *testing.T, issue string, recorded []RecordedEvent[P]) {
	t.Helper()
	for _, event := range recorded {
		if event.IssueKey != nil || event.Seq != 0 {
			t.Fatalf("a record event of %s is owned by issue %v at seq %d, want a row no issue owns at seq 0",
				issue, event.IssueKey, event.Seq)
		}
	}
}

func StepRead(t *testing.T, handler http.Handler, issue, id string) model.StepRecord {
	t.Helper()
	steps := StepsOf(t, handler, issue)
	index := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the steps read of %s lists no run %s", issue, id)
	}
	return steps[index]
}

func PutExperiment(t *testing.T, daemon ProvenDaemon, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return DaemonStepRequest(t, daemon, "/api/v1/issues/"+issue+"/steps/"+id+"/experiment", body)
}
