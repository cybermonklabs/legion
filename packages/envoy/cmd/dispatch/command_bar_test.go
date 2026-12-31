package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
)

const commandBarModel = "DISPATCH_COMMAND_BAR_MODEL_"

func TestTheCommandBarGroupSelectsTheProviderModel(t *testing.T) {
	t.Parallel()
	const deployment = "cards-test-model"
	if got := firstCardRequest(t, deployment)["model"]; got != deployment {
		t.Errorf("provider request model = %v, want %q", got, deployment)
	}
	empty := resolveWith(t, nil).Writing.CommandBarModel
	answerer, _, err := newAnswerer(empty, modelpace.New(modelpace.Config{}))
	if err != nil || answerer != nil {
		t.Fatalf("unconfigured command bar created an answerer: %v, %v", answerer, err)
	}
	for _, field := range []string{"KIND", "ENDPOINT", "DEPLOYMENT", "KEY_FILE", "TOKENS_PER_MINUTE"} {
		t.Run(field, func(t *testing.T) {
			refusedWith(t, mapWithout(anthropicGroup(commandBarModel, nil), commandBarModel+field), commandBarModel+field+" missing")
		})
	}
}

const cardTestModel = "claude-haiku-4-5-20251001"

func TestACommandBarGroupOfAnotherKindIsRefused(t *testing.T) {
	refusedWith(t, azureGroup(commandBarModel, nil), commandBarModel+`KIND="azure" (expected anthropic)`)
	refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "KIND": "openai"}), commandBarModel+`KIND="openai" (expected anthropic)`)
}

func TestAnHttpEndpointIsTakenOnlyForAClusterLocalHost(t *testing.T) {
	for _, endpoint := range []string{gatewayEndpoint, "http://model-gateway.model-gateway.svc:4000", "http://Model-Gateway.model-gateway.SVC.:4000", "http://localhost:4000", "https://model-gateway.example"} {
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": endpoint})).Writing.CommandBarModel.Endpoint; got != endpoint {
			t.Errorf("the endpoint %s resolved to %q", endpoint, got)
		}
	}
	for _, endpoint := range []string{"http://model-gateway.example:4000", "http://10.0.0.7:4000", "http://LOCALHOST:4000"} {
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": endpoint}),
			commandBarModel+"ENDPOINT="+strconv.Quote(endpoint)+" is http to a host outside the cluster, which would carry the command bar's model group's key in clear text")
	}
	for _, endpoint := range []string{"http://localhost.:4000", "http://127.0.0.1.:4000"} {
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": endpoint}), "is http to a host outside the cluster")
	}
}

func TestACommandBarCeilingNoCallFitsRefusesBoot(t *testing.T) {
	least := modelpace.Charge(going.LeastCallChars(), 0)
	at, over := strconv.Itoa(least), strconv.Itoa(least+1)
	ceiling, quotas := commandBarModel+"TOKENS_PER_MINUTE", "DISPATCH_MODEL_DEPLOYMENT_QUOTAS"
	charged := at + ", the least the command bar's short answers are charged (what every one of those calls sends, and no reply bound)"
	why := ": each call is charged its prompt's estimated tokens and its whole reply bound before it is sent, so a minute's quota no larger could serve no call"
	refusedWith(t, anthropicGroup(commandBarModel, map[string]string{ceiling: at}), ceiling+"="+at+" is not more than "+charged+why)
	if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{ceiling: over})).Writing.CommandBarModel.TokensPerMinute; got != least+1 {
		t.Errorf("a ceiling one over the charge: TokensPerMinute = %d, want %d", got, least+1)
	}
	const deployment = "claude-haiku-4-5-20251001"
	refusedWith(t, anthropicGroup(commandBarModel, map[string]string{quotas: deployment + "=" + at}),
		quotas+" names "+deployment+"="+at+", not more than "+charged+", which go to that deployment ("+commandBarModel+"DEPLOYMENT)"+why)
	if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{quotas: deployment + "=" + over})).Writing.DeploymentQuotas[deployment]; got != least+1 {
		t.Errorf("the deployment's quota one over the charge: %d, want %d", got, least+1)
	}
}

func TestTheSharedAzureSignInWithNoReaderRefusesBoot(t *testing.T) {
	signIn := map[string]string{
		"DISPATCH_AZURE_TENANT_ID": "tenant", "DISPATCH_AZURE_CLIENT_ID": "client", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/var/run/token",
	}
	refusedWith(t, signIn, "set, but DISPATCH_EMBEDDER is not azure and no model group's kind is azure")
	resolveWith(t, withOverrides(azureGroup(rewriteDefineModel, nil), signIn))
}

type cardRequests struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (c *cardRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	c.mu.Lock()
	c.bodies = append(c.bodies, body)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []string{
		`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"{\"answer\":\"Nothing.\"}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	} {
		var kind struct{ Type string }
		_ = json.Unmarshal([]byte(event), &kind)
		_, _ = io.WriteString(w, "event: "+kind.Type+"\ndata: "+event+"\n\n")
	}
}

func firstCardRequest(t *testing.T, deployment string) map[string]any {
	t.Helper()
	model := &cardRequests{}
	service := httptest.NewServer(model)
	t.Cleanup(service.Close)
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("card-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	group := resolveWith(t, map[string]string{
		commandBarModel + "KIND":              "anthropic",
		commandBarModel + "ENDPOINT":          service.URL,
		commandBarModel + "DEPLOYMENT":        deployment,
		commandBarModel + "KEY_FILE":          key,
		commandBarModel + "TOKENS_PER_MINUTE": "300000",
	}).Writing.CommandBarModel
	answerer, _, err := newAnswerer(group, modelpace.New(modelpace.Config{}))
	if err != nil || answerer == nil {
		t.Fatalf("newAnswerer: %v, %v", answerer, err)
	}
	hit := going.Hit{Kind: "issue", ID: "DEMO-1", Title: "The pager handover", Href: "/issues/DEMO-1"}
	request := going.Request{
		Words:  "Who has the pager?",
		Search: func(context.Context, string) (going.Found, error) { return going.Found{Hits: []going.Hit{hit}}, nil },
		Bodies: func(context.Context, []going.Hit) (map[string]going.Body, error) {
			return map[string]going.Body{hit.Key(): {Passage: "Ada has the pager this week."}}, nil
		},
	}
	_ = answerer.Run(t.Context(), request, func(going.Event) error { return nil })
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.bodies) == 0 {
		t.Fatal("the card's answerer sent the stand-in no request")
	}
	return model.bodies[0]
}

func TestTheCardsCallAsksReasoningOff(t *testing.T) {
	body := firstCardRequest(t, cardTestModel)
	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] != "disabled" {
		t.Fatalf("the card's request carries thinking %v, want disabled: %v", body["thinking"], body)
	}
	if config, _ := body["output_config"].(map[string]any); config["effort"] != "low" {
		t.Fatalf("the card's request carries output_config %v, want effort low beside the disabled thinking", body["output_config"])
	}
}

func TestTheCardsCallCarriesTheCacheMarks(t *testing.T) {
	body := firstCardRequest(t, cardTestModel)
	messages, _ := body["messages"].([]any)
	for _, item := range messages {
		message, _ := item.(map[string]any)
		if message["role"] != "user" {
			continue
		}
		blocks, _ := message["content"].([]any)
		for _, item := range blocks {
			block, _ := item.(map[string]any)
			cache, _ := block["cache_control"].(map[string]any)
			if block["type"] == "text" && cache["type"] == "ephemeral" {
				return
			}
		}
	}
	t.Fatalf("provider request has no ephemeral mark on a user message: %v", messages)
}
