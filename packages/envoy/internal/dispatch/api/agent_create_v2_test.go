package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAgentV2CreatesUnassignedIssueAndNamedAsk(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createAssigneeProject(t, handler)
	seedPeople(t, database, "bob@example.com")
	issueResponse := agentRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": "CORE", "title": "V2 agent create", "unassigned": true, "actor": sessionActor(),
	}, "agent-token")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("issue: %d %s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[assigneeIssue](t, issueResponse)
	expectAssignee(t, issue.Assignee, "")
	askResponse := agentRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "V2 named recipient?", "asked_of": "bob@example.com", "actor": sessionActor(),
	}, "agent-token")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("ask: %d %s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[model.Ask](t, askResponse)
	if ask.AskedOf == nil || *ask.AskedOf != "bob@example.com" || ask.WaitingOnPerson != "bob@example.com" {
		t.Fatalf("ask: asked_of=%v waiting_on_person=%q", ask.AskedOf, ask.WaitingOnPerson)
	}
	invalid := agentRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "V2 unknown recipient?", "asked_of": "unknown@example.com", "actor": sessionActor(),
	}, "agent-token")
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid ask: %d %s", invalid.Code, invalid.Body.String())
	}
	if got := decodeBody[apiErrorBody](t, invalid).Code; got != "ASSIGNEE_NOT_ALLOWED" {
		t.Fatalf("invalid ask code = %q", got)
	}
	conflict := agentRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": "CORE", "title": "V2 conflict", "unassigned": true, "assignee": "bob@example.com", "actor": sessionActor(),
	}, "agent-token")
	if conflict.Code != http.StatusBadRequest {
		t.Fatalf("conflicting issue: %d %s", conflict.Code, conflict.Body.String())
	}
	if got := decodeBody[apiErrorBody](t, conflict).Code; got != "INVALID_ISSUE" {
		t.Fatalf("conflicting issue code = %q", got)
	}
}
