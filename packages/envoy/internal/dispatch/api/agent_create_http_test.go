package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAgentCreatesUnassignedIssueAndNamedAskOverHTTP(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createAssigneeProject(t, handler)
	seedPeople(t, database, "bob@example.com")
	server := httptest.NewServer(handler)
	defer server.Close()
	request := func(method, path string, body any, want int) []byte {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer agent-token")
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Fatalf("%s %s: status=%d body=%s", method, path, response.StatusCode, data)
		}
		return data
	}
	var issue struct {
		Key      string  `json:"key"`
		Assignee *string `json:"assignee"`
	}
	data := request(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "HTTP acceptance", "unassigned": true, "actor": sessionActor(),
	}, http.StatusCreated)
	if err := json.Unmarshal(data, &issue); err != nil || issue.Key == "" || issue.Assignee != nil {
		t.Fatalf("created issue: %s, %v", data, err)
	}
	var ask struct {
		AskedOf         *string `json:"asked_of"`
		WaitingOnPerson string  `json:"waiting_on_person"`
	}
	data = request(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Who should answer?", "asked_of": "bob@example.com", "actor": sessionActor(),
	}, http.StatusCreated)
	if err := json.Unmarshal(data, &ask); err != nil || ask.AskedOf == nil || *ask.AskedOf != "bob@example.com" || ask.WaitingOnPerson != "bob@example.com" {
		t.Fatalf("created ask: %s, %v", data, err)
	}
	var people []map[string]any
	data = request(http.MethodGet, "/api/v1/people", nil, http.StatusOK)
	if err := json.Unmarshal(data, &people); err != nil || len(people) == 0 {
		t.Fatalf("people: %s, %v", data, err)
	}
	for _, person := range people {
		if len(person) != 2 {
			t.Fatalf("people entry: %#v", person)
		}
	}
	request(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Unknown person?", "asked_of": "nobody@example.com", "actor": sessionActor(),
	}, http.StatusBadRequest)
}
