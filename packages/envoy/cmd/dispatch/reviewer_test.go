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
<<<<<<< ours
||||||| base
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
=======
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
>>>>>>> theirs
)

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

func personRequest(t *testing.T, method, target string, body any, login string) *http.Request {
	t.Helper()
	request := signedIn(t, httptest.NewRequest(method, target, requestJSON(t, body)), login)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	return request
}

func agentRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, target, requestJSON(t, body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

func serve(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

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
<<<<<<< ours
||||||| base

// The Dispatch-Test-Model header picks a test model by its whole name, as main builds the server:
// beside Kimi-K3.1-Pro, which sends no reasoning effort as an azure group does, a Define that names
// Kimi-K3.1-Pro:off calls the same deployment with reasoning_effort none, agentloop's word for off
// on Chat Completions. Rewrite and Define's own group answers a Define with no header.
func TestTheTestModelHeaderPicksAVariantByItsWholeName(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"definitions":[{"words":"the store","meaning":"The table that keeps the drafts.","links":[]}]}`}})
	boot := resolveWith(t, standInGroup(rewriteDefineModel, "anthropic", map[string]string{
		"DISPATCH_TEST_MODEL_URL":                      stand.URL,
		"DISPATCH_TEST_MODELS":                         "Kimi-K3.1-Pro=azure,Kimi-K3.1-Pro:off=azure",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "1000000",
	}))
	pacer := modelpace.New(modelpace.Config{Quotas: boot.Writing.DeploymentQuotas})
	rewriteDefine, err := newRewriteDefine(boot.Writing, pacer)
	if err != nil {
		t.Fatal(err)
	}
	testModels, err := newTestModels(boot.Writing, pacer)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	handler := routerFor(t, boot, routes.AppContextOptions{RewriteDefine: rewriteDefine, TestModels: testModels, Store: database})
	ask := openAsk(t, handler, database)
	for _, c := range []struct {
		header, protocol, model string
		effort                  any
	}{
		{"Kimi-K3.1-Pro:off", modeltest.Chat, "Kimi-K3.1-Pro", "none"},
		{"Kimi-K3.1-Pro", modeltest.Chat, "Kimi-K3.1-Pro", nil},
		{"", modeltest.Anthropic, "stand-in-rewrite_define", nil},
	} {
		before := len(stand.Requests())
		request := personRequest(t, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": ask, "words": []string{"the store"}}, "alice")
		if c.header != "" {
			request.Header.Set(api.TestModelHeader, c.header)
		}
		response := serve(handler, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("%s %q: POST /api/v1/definitions answered %d %s, want 201", api.TestModelHeader, c.header, response.Code, response.Body.String())
		}
		calls := stand.Requests()[before:]
		if len(calls) != 1 {
			t.Fatalf("%s %q: the stand-in got %d requests, want the definition's one", api.TestModelHeader, c.header, len(calls))
		}
		var body map[string]any
		if err := json.Unmarshal(calls[0].Body, &body); err != nil {
			t.Fatal(err)
		}
		if calls[0].Protocol != c.protocol || calls[0].Model != c.model || body["reasoning_effort"] != c.effort {
			t.Errorf("%s %q: the definition called %s %q with reasoning_effort %v, want %s %q with %v",
				api.TestModelHeader, c.header, calls[0].Protocol, calls[0].Model, body["reasoning_effort"], c.protocol, c.model, c.effort)
		}
	}
}
=======

func TestTheTestModelHeaderPicksAVariantByItsWholeName(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"definitions":[{"words":"the store","meaning":"The table that keeps the drafts.","links":[]}]}`}})
	boot := resolveWith(t, standInGroup(rewriteDefineModel, "anthropic", map[string]string{
		"DISPATCH_TEST_MODEL_URL":                      stand.URL,
		"DISPATCH_TEST_MODELS":                         "Kimi-K3.1-Pro=azure,Kimi-K3.1-Pro:off=azure",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "1000000",
	}))
	pacer := modelpace.New(modelpace.Config{Quotas: boot.Writing.DeploymentQuotas})
	rewriteDefine, err := newRewriteDefine(boot.Writing, pacer)
	if err != nil {
		t.Fatal(err)
	}
	testModels, err := newTestModels(boot.Writing, pacer)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	handler := routerFor(t, boot, routes.AppContextOptions{RewriteDefine: rewriteDefine, TestModels: testModels, Store: database})
	ask := openAsk(t, handler, database)
	for _, c := range []struct {
		header, protocol, model string
		effort                  any
	}{
		{"Kimi-K3.1-Pro:off", modeltest.Chat, "Kimi-K3.1-Pro", "none"},
		{"Kimi-K3.1-Pro", modeltest.Chat, "Kimi-K3.1-Pro", nil},
		{"", modeltest.Anthropic, "stand-in-rewrite_define", nil},
	} {
		before := len(stand.Requests())
		request := personRequest(t, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": ask, "words": []string{"the store"}}, "alice")
		if c.header != "" {
			request.Header.Set(api.TestModelHeader, c.header)
		}
		response := serve(handler, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("%s %q: POST /api/v1/definitions answered %d %s, want 201", api.TestModelHeader, c.header, response.Code, response.Body.String())
		}
		calls := testwait.Until(t, "the stand-in receives the Define", func() ([]modeltest.Request, bool) {
			calls := stand.Requests()[before:]
			return calls, len(calls) != 0
		})
		if len(calls) != 1 {
			t.Fatalf("%s %q: the stand-in got %d requests, want the definition's one", api.TestModelHeader, c.header, len(calls))
		}
		var body map[string]any
		if err := json.Unmarshal(calls[0].Body, &body); err != nil {
			t.Fatal(err)
		}
		if calls[0].Protocol != c.protocol || calls[0].Model != c.model || body["reasoning_effort"] != c.effort {
			t.Errorf("%s %q: the definition called %s %q with reasoning_effort %v, want %s %q with %v",
				api.TestModelHeader, c.header, calls[0].Protocol, calls[0].Model, body["reasoning_effort"], c.protocol, c.model, c.effort)
		}
	}
}
>>>>>>> theirs
