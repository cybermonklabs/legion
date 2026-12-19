package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

// requestJSON is body as a request's JSON body, none for nil.
func requestJSON(t *testing.T, body any) io.Reader {
	t.Helper()
	if body == nil {
		return nil
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(encoded)
}

// personRequest is a request of the signed-in person login, body as its JSON, as a page of the
// server's own origin sends a write.
func personRequest(t *testing.T, method, target string, body any, login string) *http.Request {
	t.Helper()
	request := signedIn(t, httptest.NewRequest(method, target, requestJSON(t, body)), login)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	return request
}

// agentRequest is a request of an agent session with the shared agent token signInEnvironment
// sets, body as its JSON.
func agentRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, target, requestJSON(t, body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// serve is handler's answer to request.
func serve(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// openAsk opens a question a session asks a person, on an issue of a project alice creates in
// database, which handler serves, and answers its id. alice is recorded as signed in first, as a
// project's owner must be.
func openAsk(t *testing.T, handler http.Handler, database *store.Store) string {
	t.Helper()
	if err := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil).Record(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	if response := serve(handler, personRequest(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RWD", "name": "Rewrite project"}, "alice")); response.Code != http.StatusCreated {
		t.Fatalf("create the project: %d %s", response.Code, response.Body.String())
	}
	response := serve(handler, personRequest(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "RWD", "title": "Rewrite issue", "spec": "The store keeps the drafts.\n"}, "alice"))
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue: %d %s", response.Code, response.Body.String())
	}
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &issue); err != nil || issue.Key == "" {
		t.Fatalf("read the issue back: %v: %s", err, response.Body.String())
	}
	response = serve(handler, agentRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Should the store keep the drafts for a week?",
		"options":  []map[string]string{{"label": "Keep them", "description": "A week."}, {"label": "Drop them", "description": "At once."}},
		"actor":    map[string]string{"kind": "session", "id": "s-writer"},
	}))
	if response.Code != http.StatusCreated {
		t.Fatalf("the session's ask: %d %s", response.Code, response.Body.String())
	}
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &ask); err != nil || ask.ID == "" {
		t.Fatalf("read the ask back: %v: %s", err, response.Body.String())
	}
	return ask.ID
}
