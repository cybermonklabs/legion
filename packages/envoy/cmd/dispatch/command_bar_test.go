package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingevent"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// commandBarModel is the prefix of the command bar's model group's settings.
const commandBarModel = "DISPATCH_COMMAND_BAR_MODEL_"

// The command bar's model group reads its five settings into the group the card's answerer is
// built from: an anthropic Messages service, its endpoint, the model each request names, the key
// file read on each call and its ceiling; it asks that model for no reasoning. With none of the
// five set there is no group, which is no model; set in part, the boot is refused, naming what is
// missing.
func TestTheCommandBarModelGroupReadsItsFiveSettings(t *testing.T) {
	got := resolveWith(t, anthropicGroup(commandBarModel, nil)).Writing.CommandBarModel
	want := modelGroup{
		Kind: "anthropic", Endpoint: gatewayEndpoint, Deployment: "claude-haiku-4-5-20251001",
		KeyFile: "/var/run/model-gateway-key/key", TokensPerMinute: 40000,
	}
	if got != want {
		t.Fatalf("the command bar's group is %+v, want %+v", got, want)
	}
	model, err := got.agentloopModel()
	if err != nil || model.Effort != "off" || model.ID != want.Deployment {
		t.Fatalf("the group's model is %+v (%v), want %s with effort off", model, err, want.Deployment)
	}
	if got := resolveWith(t, map[string]string{}).Writing.CommandBarModel; got != (modelGroup{}) {
		t.Errorf("with no setting the group is %+v, want none", got)
	}
	for _, field := range []string{"KIND", "ENDPOINT", "DEPLOYMENT", "KEY_FILE", "TOKENS_PER_MINUTE"} {
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + field: ""}), commandBarModel+field+" missing")
	}
	var rows []string
	for _, row := range settings() {
		if strings.HasPrefix(row.Name, commandBarModel) {
			rows = append(rows, strings.TrimPrefix(row.Name, commandBarModel))
		}
	}
	if want := []string{"KIND", "ENDPOINT", "DEPLOYMENT", "KEY_FILE", "TOKENS_PER_MINUTE"}; !slices.Equal(rows, want) {
		t.Errorf("the settings table holds the command bar rows %v, want %v", rows, want)
	}
}

// The card's model is an Anthropic Messages service, the one protocol whose calls carry cache
// marks: a group of any other kind refuses the boot.
func TestACommandBarGroupOfAnotherKindIsRefused(t *testing.T) {
	refusedWith(t, azureGroup(commandBarModel, nil), commandBarModel+`KIND="azure" (expected anthropic)`)
	refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "KIND": "openai"}), commandBarModel+`KIND="openai" (expected anthropic)`)
}

// The model gateway serves plain HTTP inside the cluster: the command bar's endpoint is taken as
// http for a cluster-local host alone, since each call carries the group's key, and as https to
// any host.
func TestAnHttpEndpointIsTakenOnlyForAClusterLocalHost(t *testing.T) {
	for _, endpoint := range []string{gatewayEndpoint, "http://model-gateway.model-gateway.svc:4000", "http://localhost:4000", "https://model-gateway.example"} {
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": endpoint})).Writing.CommandBarModel.Endpoint; got != endpoint {
			t.Errorf("the endpoint %s resolved to %q", endpoint, got)
		}
	}
	for _, endpoint := range []string{"http://model-gateway.example:4000", "http://10.0.0.7:4000"} {
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": endpoint}),
			commandBarModel+"ENDPOINT="+strconv.Quote(endpoint)+" is http to a host outside the cluster, which would carry the command bar's model group's key in clear text")
	}
}

// The answerer's old settings name no setting of the server: no row of the settings table, and a
// boot that sets them configures no model.
func TestTheOldAnswererSettingsAreReadByNobody(t *testing.T) {
	old := map[string]string{
		"DISPATCH_ANSWERER": "endpoint", "DISPATCH_CHAT_ENDPOINT": "https://chat.example/v1", "DISPATCH_CHAT_MODEL": "claude-opus-5-5",
		"DISPATCH_CHAT_TOKEN_FILE": "/var/run/chat/token", "DISPATCH_CHAT_TOKENS_PER_MINUTE": "300000",
		"DISPATCH_AZURE_CHAT_ENDPOINT": "https://models.example/models", "DISPATCH_AZURE_CHAT_DEPLOYMENT": "grok-4.7",
		"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "1000000", "DISPATCH_AZURE_CHAT_API_VERSION": "2024-05-01-preview",
		"DISPATCH_AZURE_CHAT_SCOPE": "https://cognitiveservices.azure.com/.default",
	}
	for _, row := range settings() {
		for _, prefix := range []string{"DISPATCH_ANSWERER", "DISPATCH_CHAT_", "DISPATCH_AZURE_CHAT_"} {
			if strings.HasPrefix(row.Name, prefix) {
				t.Errorf("the settings table still holds %s", row.Name)
			}
		}
	}
	if got := resolveWith(t, old).Writing.CommandBarModel; got != (modelGroup{}) {
		t.Errorf("the old answerer settings configured the group %+v, want none", got)
	}
}

// A ceiling no card's call fits in refuses the boot: each call reserves at least what every call
// sends, the card's rules and its seed's frame (going.LeastCallChars), before it is sent. So does
// a quota DISPATCH_MODEL_DEPLOYMENT_QUOTAS names for the group's deployment. One token more starts.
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

// The shared Azure sign-in has a reader only where the embedder or a model group is azure: set
// beside neither, it refuses the boot, as a setting nothing reads.
func TestTheSharedAzureSignInWithNoReaderRefusesBoot(t *testing.T) {
	signIn := map[string]string{
		"DISPATCH_AZURE_TENANT_ID": "tenant", "DISPATCH_AZURE_CLIENT_ID": "client", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/var/run/token",
	}
	refusedWith(t, signIn, "set, but DISPATCH_EMBEDDER is not azure and no model group's kind is azure")
	resolveWith(t, withOverrides(azureGroup(rewriteDefineModel, nil), signIn))
}

// cardRequests is a stand-in Anthropic Messages service that keeps each request body it is sent and
// answers each with a short text reply.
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

// firstCardRequest is the body of the first model call the card's answerer, built from the
// command bar's group at the stand-in, sends for one question.
func firstCardRequest(t *testing.T) map[string]any {
	t.Helper()
	model := &cardRequests{}
	service := httptest.NewServer(model)
	t.Cleanup(service.Close)
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("card-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	group := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{
		commandBarModel + "ENDPOINT": service.URL, commandBarModel + "KEY_FILE": key, commandBarModel + "TOKENS_PER_MINUTE": "300000",
	})).Writing.CommandBarModel
	answerer, err := newAnswerer(group, modelpace.New(modelpace.Config{}))
	if err != nil || answerer == nil {
		t.Fatalf("newAnswerer: %v, %v", answerer, err)
	}
	hit := going.Hit{Kind: "issue", ID: "DEMO-1", Title: "The pager handover", Href: "/issues/DEMO-1"}
	request := going.Request{
		Words:  "Who has the pager?",
		Search: func(context.Context, string) ([]going.Hit, error) { return []going.Hit{hit}, nil },
		Bodies: func(context.Context, []going.Hit) (map[string]going.Body, error) {
			return map[string]going.Body{hit.Key(): {Passage: "Ada has the pager this week."}}, nil
		},
	}
	_ = answerer.Run(t.Context(), request, func(goingevent.Event) error { return nil })
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.bodies) == 0 {
		t.Fatal("the card's answerer sent the stand-in no request")
	}
	return model.bodies[0]
}

// The card's call to an anthropic group asks for no reasoning: its thinking is disabled and its
// effort is low, the lowest the Messages API takes. Thinking disabled alone still let
// claude-opus-5-5 think through the gateway (agentloop's
// TestAnthropicSendsEffortOffAsThinkingDisabledAtEffortLow).
func TestTheCardsCallAsksReasoningOff(t *testing.T) {
	body := firstCardRequest(t)
	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] != "disabled" {
		t.Fatalf("the card's request carries thinking %v, want disabled: %v", body["thinking"], body)
	}
	if config, _ := body["output_config"].(map[string]any); config["effort"] != "low" {
		t.Fatalf("the card's request carries output_config %v, want effort low beside the disabled thinking", body["output_config"])
	}
}

// The card's call carries the cache marks: a cache_control mark on what every card sends alike.
func TestTheCardsCallCarriesTheCacheMarks(t *testing.T) {
	raw, err := json.Marshal(firstCardRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("the card's request carries no cache mark: %s", raw)
	}
}
