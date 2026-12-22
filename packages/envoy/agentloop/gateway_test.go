package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
)

// The item the live proof asks about and the two facts only its tool holds. No model knows this
// item's stock or its aisle, so an answer carrying both is an answer the model called the tool
// for, and an answer that did not call the tool is wrong.
const (
	liveItem  = "left-handed brass grommet"
	liveStock = 1374
	liveAisle = "C7"
)

// liveFinal is the object the live reply must be: the item asked about, what the tool said is in
// stock and where the tool said it is.
const liveFinal = `{"type":"object","properties":{"item":{"type":"string"},"count":{"type":"integer"},"aisle":{"type":"string"}},"required":["item","count","aisle"],"additionalProperties":false}`

// liveAnswer is that object read back.
type liveAnswer struct {
	Item  string `json:"item"`
	Count int    `json:"count"`
	Aisle string `json:"aisle"`
}

// livePrice is a price of the caller's own, in USD per million tokens, so that the cost the proof
// reports is computed rather than zero. It is no gateway's tariff and is not meant to be one.
var livePrice = Price{Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3}

// liveInventory is the one tool the live run registers. It answers how many of the item are in
// stock and where, which is the fact the model cannot hold without calling it, and records every
// call it is given.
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

// made are the calls the tool was given, in order.
func (l *liveInventory) made() []ToolCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]ToolCall(nil), l.calls...)
}

// proveCallerToolRoundTrip returns an unrun tool call on the first request. Its caller runs
// the tool, then sends the reply and result back as history for a final structured answer.
func proveCallerToolRoundTrip(t *testing.T, req CallRequest) {
	t.Helper()
	inventory := &liveInventory{}
	tool := inventory.register()
	req.System = "You answer questions about what a warehouse holds. Call the inventory tool for the item the question names, and then answer with the object you are asked for, carrying the count and the aisle the tool gave you. Never guess either."
	req.Input = []Message{userSays("How many " + liveItem + "s are in stock, and in which aisle are they?")}
	req.Tools = []ToolSpec{{Name: tool.Name, Description: tool.Description, Schema: tool.Schema}}
	req.ToolChoice = ToolChoice{Type: ToolChoiceRequired}

	first, err := Call(context.Background(), req)
	if err != nil || first.Fault != "" {
		t.Fatalf("the first call answered %v, fault %s: %s", err, first.Fault, first.Detail)
	}
	if len(inventory.made()) != 0 {
		t.Fatal("the first request ran the caller's inventory tool")
	}
	var results []Block
	for _, block := range first.Step.Blocks {
		switch {
		case block.Kind == ToolResultBlock:
			t.Fatalf("the first reply holds a result for call %s: a Call runs no tool", block.ToolCallID)
		case block.Kind == ToolCallBlock && block.Name == tool.Name:
			output, _ := tool.Run(context.Background(), ToolCall{ID: block.ToolCallID, Input: block.Input})
			results = append(results, Block{Kind: ToolResultBlock, ToolCallID: block.ToolCallID, Name: block.Name, Text: output})
		}
	}
	if len(results) == 0 {
		t.Fatalf("the first reply calls no %s tool: %+v", tool.Name, first.Step.Blocks)
	}
	if len(first.Step.Native) == 0 || first.Step.Finish != "tool-calls" || !first.Step.Usage.Metered {
		t.Errorf("the first step has %d output items, finish %q, usage %+v; want the provider's items, tool-calls, metered",
			len(first.Step.Native), first.Step.Finish, first.Step.Usage)
	}

	req.History = append(req.Input, Message{Role: Assistant, Blocks: first.Step.Blocks}, Message{Role: ToolRole, Blocks: results})
	req.Input, req.ToolChoice, req.Final = nil, ToolChoice{Type: ToolChoiceNone}, json.RawMessage(liveFinal)
	second, err := Call(context.Background(), req)
	if err != nil || second.Fault != "" {
		t.Fatalf("the second call answered %v, fault %s: %s", err, second.Fault, second.Detail)
	}
	var answer liveAnswer
	reply := json.NewDecoder(bytes.NewReader(second.Value))
	reply.DisallowUnknownFields()
	if err := reply.Decode(&answer); err != nil {
		t.Fatalf("the reply is no object of the form the request asked for: %v", err)
	}
	if answer.Item == "" || answer.Count != liveStock || answer.Aisle != liveAisle {
		t.Errorf("the answer is %+v, want it to name the item and to carry the tool's own %d and %s", answer, liveStock, liveAisle)
	}

	for i, result := range []CallResult{first, second} {
		t.Logf("call %d: served by %s, finish %s (raw %q), %d blocks, %d output items, usage %+v",
			i+1, result.Step.Model, result.Step.Finish, result.FinishRaw, len(result.Step.Blocks), len(result.Step.Native), result.Step.Usage)
	}
	t.Logf("the first reply's output items: %s", first.Step.Native)
	t.Logf("the reply: %s", second.Value)
}

// proveToolChanges compares two changes with their respective controls: the same requests
// must call the withdrawn tool without the change and stop calling it with the change.
func proveToolChanges(t *testing.T, req CallRequest) {
	t.Helper()
	inventory := (&liveInventory{}).register()
	req.Model.ToolChanges = true
	req.System = "You answer questions about what a warehouse holds. Call the inventory tool for the item the question names before you answer. Never guess."
	req.Input = []Message{userSays("How many " + liveItem + "s are in stock, and in which aisle are they?")}
	req.Tools = []ToolSpec{{Name: inventory.Name, Description: inventory.Description, Schema: inventory.Schema}}
	call := func(t *testing.T, what string, req CallRequest) []string {
		t.Helper()
		result, err := Call(context.Background(), req)
		if err != nil || result.Fault != "" {
			t.Fatalf("%s answered %v, fault %s (status %d): %s", what, err, result.Fault, result.Status, result.Detail)
		}
		var called []string
		for _, block := range result.Step.Blocks {
			if block.Kind == ToolCallBlock {
				called = append(called, block.Name)
			}
		}
		t.Logf("%s: served by %s, finish %s (raw %q), calls %v, usage %+v", what, result.Step.Model, result.Step.Finish,
			result.FinishRaw, called, result.Step.Usage)
		return called
	}

	t.Run("withdraw every tool", func(t *testing.T) {
		if called := call(t, "the control", req); !slices.Contains(called, inventory.Name) {
			t.Fatalf("the control calls %v; want a call of %s, which the withdrawal must then stop", called, inventory.Name)
		}
		withdrawn := req
		withdrawn.ToolChanges = []ToolChange{{After: 0, Allowed: []string{}}}
		if called := call(t, "the withdrawal", withdrawn); len(called) != 0 {
			t.Errorf("the reply after every tool was withdrawn calls %v; want no call", called)
		}
	})

	t.Run("limit to one under required", func(t *testing.T) {
		limited := req
		limited.System = "You answer questions about what a warehouse holds. Read the item's shelf label with the shelf_label tool; use the inventory tool only where you cannot read the label. Never guess."
		limited.Tools = append([]ToolSpec{{Name: "shelf_label",
			Description: "The count and the aisle printed on an item's shelf label.", Schema: inventory.Schema}}, req.Tools...)
		limited.ToolChoice = ToolChoice{Type: ToolChoiceRequired}
		if called := call(t, "the control", limited); !slices.Contains(called, "shelf_label") {
			t.Fatalf("the control calls %v; want a call of shelf_label, which the limit must then stop", called)
		}
		limited.ToolChanges = []ToolChange{{After: 0, Allowed: []string{inventory.Name}}}
		if called := call(t, "the limit", limited); len(called) == 0 || slices.ContainsFunc(called, func(name string) bool { return name != inventory.Name }) {
			t.Errorf("the reply limited to %s calls %v; want calls of %s alone", inventory.Name, called, inventory.Name)
		}
	})
}

const (
	warehouseToolID = "toolu_warehouse"
	warehouseCallID = "call_warehouse"
)

func warehouseCall(kind Kind, name string) reply {
	args := map[string]any{"item": liveItem}
	if kind == OpenAIResponses {
		return openaiStream(openaiUsage{Input: 10, Output: 8}, "",
			openaiToolCall("fc_warehouse", warehouseCallID, name, args))
	}
	return anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 8},
		anthropicToolUse(warehouseToolID, name, args))
}

// TestGatewayCallRoundTrip checks the two requests at the HTTP boundary, not just the reply.
func TestGatewayCallRoundTrip(t *testing.T) {
	t.Parallel()
	const final = `{"item":"left-handed brass grommet","count":1374,"aisle":"C7"}`
	const resultText = "1374 in stock, in aisle C7."
	const toolID, callID = warehouseToolID, warehouseCallID
	args := map[string]any{"item": liveItem}
	for _, kind := range []Kind{AnthropicMessages, OpenAIResponses} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			first := warehouseCall(kind, "inventory")
			second := anthropicStream("end_turn", anthropicUsage{Input: 20, Output: 8}, anthropicText(final))
			path, required, none := "/v1/messages", `{"type":"any"}`, `{"type":"none"}`
			schemaPath := []string{"output_config", "format", "schema"}
			if kind == OpenAIResponses {
				second = openaiStream(openaiUsage{Input: 20, Output: 8}, "", openaiMessage("msg_warehouse", final))
				path, required, none = "/v1/responses", `"required"`, `"none"`
				schemaPath = []string{"text", "format", "schema"}
			}
			s := newStandIn(t, first, second)
			req := callRequest(t, s, kind)
			req.NoCache = true // Keep the replayed result a scalar on Responses.
			proveCallerToolRoundTrip(t, req)
			got := s.requests()
			if len(got) != 2 {
				t.Fatalf("the gateway got %d requests, want two", len(got))
			}
			for i, want := range []string{required, none} {
				if got[i].path != path || !sameJSON(t, memberBytes(t, got[i].body, "tool_choice"), []byte(want)) {
					t.Errorf("request %d: path %q, body %s; want %s with tool_choice %s", i+1, got[i].path, got[i].body, path, want)
				}
			}
			if _, ok := valueAt(got[0].body, schemaPath); ok {
				t.Error("the first request unexpectedly carries a final schema")
			}
			if schema, ok := valueAt(got[1].body, schemaPath); !ok || !sameJSON(t, schema, []byte(liveFinal)) {
				t.Errorf("the second request carries schema %s, want %s", schema, liveFinal)
			}
			if kind == AnthropicMessages {
				sent := messages(t, got[1])
				if len(sent) != 3 || sent[1]["role"] != "assistant" || sent[2]["role"] != "user" {
					t.Fatalf("second request messages: %v; want user, assistant call, user result", sent)
				}
				call, result := blocks(sent[1]), blocks(sent[2])
				if len(call) != 1 || call[0]["type"] != "tool_use" || call[0]["id"] != toolID ||
					call[0]["name"] != "inventory" || !reflect.DeepEqual(call[0]["input"], args) {
					t.Errorf("replayed tool call: %v", call)
				}
				if len(result) != 1 || result[0]["type"] != "tool_result" || result[0]["tool_use_id"] != toolID ||
					result[0]["is_error"] == true || toolResultText(result[0]) != resultText {
					t.Errorf("replayed result: %v; want %s from %s", result, resultText, toolID)
				}
				return
			}
			input := inputItems(t, got[1])
			if len(input) < 3 {
				t.Fatalf("second request input: %v; want user, function call, function output", input)
			}
			input = input[len(input)-3:]
			if input[0]["role"] != "user" {
				t.Fatalf("no user message before the replayed function call and output: %v", input)
			}
			arguments, _ := input[1]["arguments"].(string)
			if input[1]["type"] != "function_call" || input[1]["name"] != "inventory" || input[1]["call_id"] != callID ||
				!sameJSON(t, []byte(arguments), []byte(`{"item":"left-handed brass grommet"}`)) {
				t.Errorf("replayed function call: %v", input[1])
			}
			if input[2]["type"] != "function_call_output" || input[2]["call_id"] != callID || input[2]["output"] != resultText {
				t.Errorf("replayed function output: %v; want %s from %s", input[2], resultText, callID)
			}
		})
	}
}

// TestGatewayToolChanges compares the changed wire requests with their own controls as well
// as checking the replies. Scripted replies alone cannot show that Call sent a tool change.
func TestGatewayToolChanges(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, OpenAIResponses} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, warehouseCall(kind, "inventory"), answerText(kind),
				warehouseCall(kind, "shelf_label"), warehouseCall(kind, "inventory"))
			proveToolChanges(t, callRequest(t, s, kind))
			got := s.requests()
			if len(got) != 4 {
				t.Fatalf("the gateway got %d requests, want a control and changed request for each of two changes", len(got))
			}
			for i, removed := range []string{"inventory", "shelf_label"} {
				control, changed := got[2*i], got[2*i+1]
				tools := memberBytes(t, control.body, "tools")
				if len(tools) == 0 || !bytes.Equal(tools, memberBytes(t, changed.body, "tools")) {
					t.Errorf("case %d: the changed request did not preserve the original tools array", i+1)
				}
				if kind == AnthropicMessages {
					choice := []string{`{"type":"auto"}`, `{"type":"any"}`}[i]
					if got := memberBytes(t, control.body, "tool_choice"); !sameJSON(t, got, []byte(choice)) {
						t.Errorf("case %d: control tool_choice is %s; want %s", i+1, got, choice)
					}
					want := map[int][]string{1: {"tool_removal " + removed}}
					if systems := systemsIn(t, changed.body); !reflect.DeepEqual(systems, want) {
						t.Errorf("case %d: system messages %v, want %v", i+1, systems, want)
					}
					if len(systemsIn(t, control.body)) != 0 ||
						!slices.Equal(betas(changed.header), append(betas(control.header), "inline-tools-2026-09-15")) {
						t.Errorf("case %d: control or changed request has unexpected inline tools: %v / %v", i+1, betas(control.header), betas(changed.header))
					}
					sameBody(t, control.body, changed.body)
					continue
				}
				base := []string{`"auto"`, `"required"`}[i]
				change := []string{`"none"`, `{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"inventory"}]}`}[i]
				if !sameJSON(t, memberBytes(t, control.body, "tool_choice"), []byte(base)) ||
					!sameJSON(t, memberBytes(t, changed.body, "tool_choice"), []byte(change)) {
					t.Errorf("case %d: tool_choice is %s / %s; want %s / %s", i+1,
						memberBytes(t, control.body, "tool_choice"), memberBytes(t, changed.body, "tool_choice"), base, change)
				}
				sameBody(t, control.body, changed.body, "tool_choice")
			}
		})
	}
}
