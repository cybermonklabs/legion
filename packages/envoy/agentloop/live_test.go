//go:build modellive

package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const liveTimeCap = 2 * time.Minute

func liveTime(t *testing.T) time.Duration {
	t.Helper()
	if _, bounded := testwait.GiveUpAt(t); !bounded {
		return liveTimeCap
	}
	return runnerTime(t)
}

const (
	liveBaseURLEnv = "AGENTLOOP_LIVE_BASE_URL"
	liveKeyFileEnv = "AGENTLOOP_LIVE_KEY_FILE"
	liveModelEnv   = "AGENTLOOP_LIVE_MODEL"

	liveDecideBaseURLEnv = "AGENTLOOP_LIVE_SYSTEMONE_BASE_URL"
	liveDecideKeyFileEnv = "AGENTLOOP_LIVE_SYSTEMONE_KEY_FILE"
	liveDecideModelEnv   = "AGENTLOOP_LIVE_SYSTEMONE_MODEL"
)

const (
	liveItem  = "left-handed brass grommet"
	liveStock = 1374
	liveAisle = "C7"
)

const liveFinal = `{"type":"object","properties":{"item":{"type":"string"},"count":{"type":"integer"},"aisle":{"type":"string"}},"required":["item","count","aisle"],"additionalProperties":false}`

type liveAnswer struct {
	Item  string `json:"item"`
	Count int    `json:"count"`
	Aisle string `json:"aisle"`
}

var livePrice = Price{Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3}

// A live anthropic-messages run calls the tool it is given and answers with the object it is
// asked for, carrying the fact only that tool holds.
func TestLiveAnthropicMessages(t *testing.T) { liveProof(t, AnthropicMessages) }

// A live openai-responses run does the same on the Responses API.
func TestLiveOpenAIResponses(t *testing.T) { liveProof(t, OpenAIResponses) }

// A live openai-chat run does the same on the Chat Completions API.
func TestLiveOpenAIChat(t *testing.T) { liveProof(t, OpenAIChat) }

func liveProof(t *testing.T, kind Kind) {
	t.Helper()
	base, keyFile, id := liveInputs(t, liveBaseURLEnv, liveKeyFileEnv, liveModelEnv)
	tool := &liveInventory{}
	req := Request{
		Model: Model{
			Endpoint: Endpoint{Kind: kind, BaseURL: liveBaseURL(base, kind), Token: fileToken(keyFile)},
			ID:       id, Price: livePrice,
		},
		System: "You answer questions about what a warehouse holds. Call the inventory tool for the item the question names, and then answer with the object you are asked for, carrying the count and the aisle the tool gave you. Never guess either.",
		Input:  []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "How many " + liveItem + "s are in stock, and in which aisle are they?"}}}},
		Tools:  []Tool{tool.register()},
		Bounds: Bounds{Time: liveTime(t), Calls: 3, OutputTokens: 2000},
		Final:  json.RawMessage(liveFinal),
	}

	result, err := Run(context.Background(), req)
	if err != nil {
		t.Fatalf("the run: %v", err)
	}
	if result.Fault != "" {
		t.Fatalf("the run ended on the fault %s: %s", result.Fault, result.Detail)
	}
	calls := tool.made()
	if len(calls) == 0 {
		t.Fatal("the model answered without calling the tool, so it cannot hold the fact the answer needs")
	}
	if calls[0].Index != 1 {
		t.Errorf("the first tool call is numbered %d, want 1, the first index of a fresh run", calls[0].Index)
	}
	var answer liveAnswer
	reply := json.NewDecoder(bytes.NewReader(result.Value))
	reply.DisallowUnknownFields()
	if err := reply.Decode(&answer); err != nil {
		t.Fatalf("the reply is no object of the form the request asked for: %v", err)
	}
	if answer.Item == "" || answer.Count != liveStock || answer.Aisle != liveAisle {
		t.Errorf("the answer is %+v, want it to name the item and to carry the tool's own %d and %s", answer, liveStock, liveAisle)
	}
	if len(result.Steps) < 2 {
		t.Errorf("the run took %d model call(s), want more than one: one to call the tool and one to answer", len(result.Steps))
	}
	if !result.Usage.Metered {
		t.Error("the run's usage is not metered, so the provider reported no token counts at all")
	}
	if result.Usage.CostUSD <= 0 {
		t.Errorf("the run cost %v, want a cost computed from the request's own price", result.Usage.CostUSD)
	}

	t.Logf("the reply: %s", result.Value)
	t.Logf("the run took %d model calls and %d tool calls", len(result.Steps), len(calls))
	t.Logf("usage: %d input, %d output, %d cache write, %d cache read, %d reasoning, metered %t",
		result.Usage.Input, result.Usage.Output, result.Usage.CacheWrite, result.Usage.CacheRead,
		result.Usage.Reasoning, result.Usage.Metered)
	t.Logf("cost: $%.6f, at the price the request carried", result.Usage.CostUSD)
}

// A live decision puts one noul question about a short state to System One and reads the answer
// back, priced at the request's own price.
func TestLiveDecide(t *testing.T) {
	base, keyFile, id := liveInputs(t, liveDecideBaseURLEnv, liveDecideKeyFileEnv, liveDecideModelEnv)
	req := DecideRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: SystemOne, BaseURL: base, Token: fileToken(keyFile)},
			ID:       id, Price: livePrice,
		},
		State: json.RawMessage(fmt.Sprintf(`{"label":"%s, aisle %s, %d in stock"}`, liveItem, liveAisle, liveStock)),
		Questions: map[string]Question{
			"stocked": {
				Type:         "noul",
				Instructions: "The label says the item is in stock.",
				Criteria: json.RawMessage(
					`{"true":"the label gives a count above zero","false":"the label gives no count, or a count of zero"}`),
			},
		},
		Bounds: Bounds{Time: liveTime(t)},
	}

	result, err := Decide(context.Background(), req)
	if err != nil {
		t.Fatalf("the decision: %v", err)
	}
	if result.Fault != "" {
		t.Fatalf("the decision ended on the fault %s: %s", result.Fault, result.Detail)
	}
	answer, answered := result.Answers["stocked"]
	if !answered {
		t.Fatalf("the decision answered %v, want one answer under the name the question was asked under", result.Answers)
	}
	if answer.Type != "noul" {
		t.Errorf("the answer's type is %q, want noul, the question's own", answer.Type)
	}
	if !result.Usage.Metered || result.Usage.CostUSD <= 0 {
		t.Errorf("usage %+v, want it metered and priced at the request's own price", result.Usage)
	}

	t.Logf("the answer: the label says the item is in stock, with probability %.3f", answer.Noul)
	t.Logf("usage: %d input, %d output; cost: $%.6f, at the price the request carried",
		result.Usage.Input, result.Usage.Output, result.Usage.CostUSD)
}

func liveInputs(t *testing.T, baseEnv, keyFileEnv, modelEnv string) (base, keyFile, id string) {
	t.Helper()
	var unset []string
	for _, name := range []string{baseEnv, keyFileEnv, modelEnv} {
		if os.Getenv(name) == "" {
			unset = append(unset, name)
		}
	}
	if len(unset) > 0 {
		t.Skipf("no live call: %s unset", strings.Join(unset, ", "))
	}
	return os.Getenv(baseEnv), os.Getenv(keyFileEnv), os.Getenv(modelEnv)
}

func liveBaseURL(base string, kind Kind) string {
	root := strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	if kind == AnthropicMessages {
		return root
	}
	return root + "/v1"
}

type liveInventory struct {
	mu    sync.Mutex
	calls []ToolCall
}

func (l *liveInventory) register() Tool {
	return Tool{
		Name:        "inventory",
		Description: "How many of an item the warehouse holds, and the aisle it is in.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"item":{"type":"string"}},"required":["item"],"additionalProperties":false}`),
		Run: func(_ context.Context, call ToolCall) (string, bool) {
			l.mu.Lock()
			l.calls = append(l.calls, call)
			l.mu.Unlock()
			return fmt.Sprintf("%d in stock, in aisle %s.", liveStock, liveAisle), false
		},
	}
}

func (l *liveInventory) made() []ToolCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]ToolCall(nil), l.calls...)
}
