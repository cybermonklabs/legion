package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAgentCreatesAskForNamedPerson(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "bob@example.com")
	issue := createInteractionIssue(t, handler, "NAMED", "Named recipient", "A spec")
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which option?", "asked_of": "bob@example.com", "actor": sessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated { t.Fatalf("create: %d %s", response.Code, response.Body.String()) }
	ask := decodeBody[model.Ask](t, response)
	if ask.AskedOf == nil || *ask.AskedOf != "bob@example.com" || ask.WaitingOnPerson != "bob@example.com" {
		t.Fatalf("created ask: asked_of=%v waiting_on_person=%q", ask.AskedOf, ask.WaitingOnPerson)
	}
	if waiting, stored := askedOfPerson(t, handler, ask.ID); waiting != "bob@example.com" || stored == nil || *stored != "bob@example.com" {
		t.Fatalf("read ask: waiting=%q asked_of=%v", waiting, stored)
	}
	payloads := askEventPayloads(t, database, issue.Key)["ask.opened"]
	if len(payloads) != 1 { t.Fatalf("ask.opened events: %d", len(payloads)) }
	var waiting string
	if err := json.Unmarshal(payloads[0]["waiting_on_person"], &waiting); err != nil || waiting != "bob@example.com" {
		t.Fatalf("event waiting_on_person=%q, err=%v", waiting, err)
	}
}

func TestAgentCreateAskRejectsUnknownPersonWithoutWriting(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "UNKNOWN", "Unknown recipient", "A spec")
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Who?", "asked_of": "unknown@example.com", "actor": sessionActor(),
	}, "agent-token")
	if response.Code != http.StatusBadRequest { t.Fatalf("create: %d %s", response.Code, response.Body.String()) }
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where issue_key=$1`, issue.Key).Scan(&count); err != nil || count != 0 {
		t.Fatalf("asks after refusal: count=%d err=%v", count, err)
	}
	if n := len(askEventPayloads(t, database, issue.Key)["ask.opened"]); n != 0 { t.Fatalf("opened events after refusal: %d", n) }
}

func TestAgentCreatesUnassignedIssue(t *testing.T) {
	handler := newTestHandler(t)
	createAssigneeProject(t, handler)
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Nobody owns this", "unassigned": true, "actor": sessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated { t.Fatalf("create: %d %s", response.Code, response.Body.String()) }
	issue := decodeBody[assigneeIssue](t, response)
	expectAssignee(t, issue.Assignee, "")
	ask := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Default recipient?", "actor": sessionActor(),
	}, "agent-token")
	if ask.Code != http.StatusCreated { t.Fatalf("ask: %d %s", ask.Code, ask.Body.String()) }
	if got := decodeBody[model.Ask](t, ask).WaitingOnPerson; got != "alice" { t.Fatalf("ask waits on %q, want project default alice", got) }
}

func TestUnassignedAndExplicitAssigneeAreRejected(t *testing.T) {
	handler := newTestHandler(t)
	createAssigneeProject(t, handler)
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Conflicting assignment", "unassigned": true, "assignee": "bob", "actor": sessionActor(),
	}, "agent-token")
	if response.Code != http.StatusBadRequest { t.Fatalf("create: %d %s", response.Code, response.Body.String()) }
}

func TestAgentCanReadPeopleDirectoryButNotUsers(t *testing.T) {
	handler := newTestHandler(t)
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/people", nil, "agent-token")
	if response.Code != http.StatusOK { t.Fatalf("people: %d %s", response.Code, response.Body.String()) }
	var people []map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &people); err != nil { t.Fatal(err) }
	if len(people) == 0 { t.Fatal("people directory is empty") }
	for _, person := range people {
		if len(person) != 2 || person["name"] == nil || person["email"] == nil { t.Fatalf("directory entry: %#v", person) }
	}
	users := agentRequest(t, handler, http.MethodGet, "/api/v1/users", nil, "agent-token")
	if users.Code != http.StatusForbidden { t.Fatalf("users: %d %s", users.Code, users.Body.String()) }
}
