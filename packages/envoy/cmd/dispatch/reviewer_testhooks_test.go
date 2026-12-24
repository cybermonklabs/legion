//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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
	handler := routerFor(t, boot, routes.AppContextOptions{RewriteDefine: rewriteDefine, TestHooks: api.TestHooks{Models: testModels}, Store: database})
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
