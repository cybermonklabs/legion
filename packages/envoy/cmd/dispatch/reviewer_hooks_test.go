//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	handler := routerFor(t, boot, routes.AppContextOptions{RewriteDefine: rewriteDefine, TestHooks: core.TestHooks{Models: testModels}, Store: database})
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
		request := personRequest(t, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": ask, "words": []string{"the store"}}, "alice")
		if c.header != "" {
			request.Header.Set(graphkit.TestModelHeader, c.header)
		}
		response := serve(handler, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("%s %q: POST /api/v2/definitions answered %d %s, want 201", graphkit.TestModelHeader, c.header, response.Code, response.Body.String())
		}
		calls := testwait.Until(t, "the stand-in receives the Define", func() ([]modeltest.Request, bool) {
			calls := stand.Requests()[before:]
			return calls, len(calls) != 0
		})
		if len(calls) != 1 {
			t.Fatalf("%s %q: the stand-in got %d requests, want the definition's one", graphkit.TestModelHeader, c.header, len(calls))
		}
		var body map[string]any
		if err := json.Unmarshal(calls[0].Body, &body); err != nil {
			t.Fatal(err)
		}
		if calls[0].Protocol != c.protocol || calls[0].Model != c.model || body["reasoning_effort"] != c.effort {
			t.Errorf("%s %q: the definition called %s %q with reasoning_effort %v, want %s %q with %v",
				graphkit.TestModelHeader, c.header, calls[0].Protocol, calls[0].Model, body["reasoning_effort"], c.protocol, c.model, c.effort)
		}
	}
}
