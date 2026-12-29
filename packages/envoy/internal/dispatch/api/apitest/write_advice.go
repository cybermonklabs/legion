//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type TestAdviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

type TestWriteAdvice struct {
	IssueStatus             string                             `json:"issue_status"`
	SessionWritesSinceHuman int                                `json:"session_writes_since_human"`
	YourOpenAsks            []TestAdviceAsk                    `json:"your_open_asks"`
	DecisionBlocks          *int                               `json:"decision_blocks"`
	DecisionBlocksAdded     *int                               `json:"decision_blocks_added"`
	SupersededApproval      *displaymodel.SupersededApproval   `json:"superseded_approval"`
	MovedApprovalRequest    *displaymodel.MovedApprovalRequest `json:"moved_approval_request"`
	LegionManagedStatus     *bool                              `json:"legion_managed_status"`
	UnparsedOpeners         *struct {
		Count    int      `json:"count"`
		Examples []string `json:"examples"`
	} `json:"unparsed_openers"`
}

type testAdviceEnvelope struct {
	Advice *TestWriteAdvice `json:"advice"`
}

func CreateAdviceProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
}

func CreateAdviceIssue(t *testing.T, handler http.Handler, project, title string, spec *string) struct {
	Key               string           `json:"key"`
	PrimaryArtifactID string           `json:"primary_artifact_id"`
	Advice            *TestWriteAdvice `json:"advice"`
} {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if spec != nil {
		body["spec"] = *spec
	}
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[struct {
		Key               string           `json:"key"`
		PrimaryArtifactID string           `json:"primary_artifact_id"`
		Advice            *TestWriteAdvice `json:"advice"`
	}](t, response)
}

func AdviceFromResponse(t *testing.T, responseCode int, responseBody string) *TestWriteAdvice {
	t.Helper()
	if responseCode != http.StatusCreated && responseCode != http.StatusOK {
		t.Fatalf("write: status=%d body=%s", responseCode, responseBody)
	}
	var envelope testAdviceEnvelope
	if err := json.Unmarshal([]byte(responseBody), &envelope); err != nil {
		t.Fatalf("decode advice response %q: %v", responseBody, err)
	}
	if envelope.Advice == nil {
		t.Fatalf("response omitted advice: %s", responseBody)
	}
	return envelope.Advice
}

func AdviceSessionActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func RawAdviceFields(t *testing.T, what, responseBody string) map[string]json.RawMessage {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(responseBody), &envelope); err != nil {
		t.Fatalf("decode %s: %v body=%s", what, err, responseBody)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode %s advice: %v body=%s", what, err, responseBody)
	}
	return rawAdvice
}
