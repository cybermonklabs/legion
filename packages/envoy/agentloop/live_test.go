//go:build modellive

// This file is the package's live proof: one real model call on each protocol Run serves, one
// real pair of Calls, and one real decision, against a model gateway an operator names. It sits
// behind the modellive build tag, so no ordinary test run and no CI job makes a model call; CI
// vets this file and never runs it.
//
// The operator names the gateway in the environment, and every test here skips unless each of its
// own inputs is set, since nothing is compiled in: a base URL is a deployment's address and a
// model id is a deployment's name, and neither belongs in this repository.
//
//	AGENTLOOP_LIVE_BASE_URL             the gateway's base URL, the root its API paths hang off
//	AGENTLOOP_LIVE_KEY_FILE             a file holding the gateway's key, read on every attempt
//	AGENTLOOP_LIVE_MODEL                the model id the gateway knows the model by
//	AGENTLOOP_LIVE_RECORD               optional directory for compaction tests' response streams
//	AGENTLOOP_LIVE_SYSTEMONE_BASE_URL   the System One API's base URL, for the decision
//	AGENTLOOP_LIVE_SYSTEMONE_KEY_FILE   a file holding that API's key
//	AGENTLOOP_LIVE_SYSTEMONE_MODEL      the model id that API knows its model by
//
// The key is never in an environment variable of the test's own: the endpoint's Token reads the
// named file on every attempt, as a caller holding a rotated key does.
//
// Run the proof with:
//
//	go test -count=1 -tags modellive ./agentloop/ -run TestLive -v
//
// What the run prints is the evidence a person reads, so each test logs the reply it got, how many
// model calls it took, what it consumed and what it cost. None of them logs the key, the gateway's
// address or the model id.

package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// liveTimeCap is a live request's time bound where the test binary has no deadline (-timeout 0):
// the two minutes the live proof gave a real model call before runnerTime, never runnerTime's day.
const liveTimeCap = 2 * time.Minute

// liveTime is a live request's time bound: runnerTime where the test binary has a deadline, read
// as runnerTime reads it (testwait.GiveUpAt), and liveTimeCap where it has none, so a real call is
// never left a day.
func liveTime(t *testing.T) time.Duration {
	t.Helper()
	if _, bounded := testwait.GiveUpAt(t); !bounded {
		return liveTimeCap
	}
	return runnerTime(t)
}

// The environment the operator names the gateway and the System One API in.
const (
	liveBaseURLEnv = "AGENTLOOP_LIVE_BASE_URL"
	liveKeyFileEnv = "AGENTLOOP_LIVE_KEY_FILE"
	liveModelEnv   = "AGENTLOOP_LIVE_MODEL"

	liveDecideBaseURLEnv = "AGENTLOOP_LIVE_SYSTEMONE_BASE_URL"
	liveDecideKeyFileEnv = "AGENTLOOP_LIVE_SYSTEMONE_KEY_FILE"
	liveDecideModelEnv   = "AGENTLOOP_LIVE_SYSTEMONE_MODEL"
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

// A live anthropic-messages run calls the tool it is given and answers with the object it is
// asked for, carrying the fact only that tool holds.
func TestLiveAnthropicMessages(t *testing.T) { liveProof(t, AnthropicMessages) }

// A live openai-responses run does the same on the Responses API.
func TestLiveOpenAIResponses(t *testing.T) { liveProof(t, OpenAIResponses) }

// A live openai-chat run does the same on the Chat Completions API.
func TestLiveOpenAIChat(t *testing.T) { liveProof(t, OpenAIChat) }

// liveProof is one real run of the loop on kind: the model is given one tool holding a fact it
// cannot know and is asked for an object carrying that fact, so the run proves the whole path,
// the tool call and the final object included, rather than that a request was accepted.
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

// A live anthropic-messages Call returns the tool call unrun, and a second Call that carries the
// tool's result, which the caller ran, answers with the object it is asked for.
func TestLiveCallAnthropicMessages(t *testing.T) { liveCallProof(t, AnthropicMessages) }

// A live openai-responses Call does the same on the Responses API.
func TestLiveCallOpenAIResponses(t *testing.T) { liveCallProof(t, OpenAIResponses) }

// liveCallProof is a caller's own loop of two real Calls on kind: the first offers the inventory
// tool and requires a call of it, and its reply must come back with the call unrun and the
// provider's own output items; the caller then runs the tool itself and sends the reply and the
// tool's result back as the history of a second Call, which offers the tool with the choice none
// and must answer with the object carrying the fact only the tool holds. So the proof covers
// what a caller of Call does: it runs the tool, and it sends the reply back from Step.Blocks.
func liveCallProof(t *testing.T, kind Kind) {
	t.Helper()
	base, keyFile, id := liveInputs(t, liveBaseURLEnv, liveKeyFileEnv, liveModelEnv)
	tool := (&liveInventory{}).register()
	req := CallRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: kind, BaseURL: liveBaseURL(base, kind), Token: fileToken(keyFile)},
			ID:       id, Price: livePrice,
		},
		System:       "You answer questions about what a warehouse holds. Call the inventory tool for the item the question names, and then answer with the object you are asked for, carrying the count and the aisle the tool gave you. Never guess either.",
		Input:        []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "How many " + liveItem + "s are in stock, and in which aisle are they?"}}}},
		Tools:        []ToolSpec{{Name: tool.Name, Description: tool.Description, Schema: tool.Schema}},
		ToolChoice:   ToolChoice{Type: ToolChoiceRequired},
		OutputTokens: 2000, Time: liveTime(t),
	}

	first, err := Call(context.Background(), req)
	if err != nil || first.Fault != "" {
		t.Fatalf("the first call answered %v, fault %s: %s", err, first.Fault, first.Detail)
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

// A live anthropic-messages Call takes tool changes: a withdrawal of every tool keeps the model
// from calling the tool it calls without the withdrawal, and a limit to one of two tools under a
// required choice makes it call that one where it calls the other without the limit.
func TestLiveCallToolChangeAnthropicMessages(t *testing.T) { liveToolChangeProof(t, AnthropicMessages) }

// A live openai-responses Call does the same with allowed tools.
func TestLiveCallToolChangeOpenAIResponses(t *testing.T) { liveToolChangeProof(t, OpenAIResponses) }

// liveToolChangeProof is two real tool changes on kind, each beside its control, the same request
// with no change, which must do what the change then stops: without a control that does it, a
// reply that makes no call, or calls the kept tool, would prove nothing. The gateway must pass the
// change through for the provider to take it, so a refusal here is a fact about the deployment.
func liveToolChangeProof(t *testing.T, kind Kind) {
	t.Helper()
	base, keyFile, id := liveInputs(t, liveBaseURLEnv, liveKeyFileEnv, liveModelEnv)
	inventory := (&liveInventory{}).register()
	req := CallRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: kind, BaseURL: liveBaseURL(base, kind), Token: fileToken(keyFile)},
			ID:       id, Price: livePrice, ToolChanges: true,
		},
		System:       "You answer questions about what a warehouse holds. Call the inventory tool for the item the question names before you answer. Never guess.",
		Input:        []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "How many " + liveItem + "s are in stock, and in which aisle are they?"}}}},
		Tools:        []ToolSpec{{Name: inventory.Name, Description: inventory.Description, Schema: inventory.Schema}},
		OutputTokens: 2000, Time: liveTime(t),
	}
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

func TestLiveCompactionAnthropic(t *testing.T) { liveCompaction(t, AnthropicMessages, "anthropic") }
func TestLiveCompactionOpenAI(t *testing.T)    { liveCompaction(t, OpenAIResponses, "openai") }

func liveCompaction(t *testing.T, kind Kind, label string) {
	t.Helper()
	base, keyFile, id := liveInputs(t, liveBaseURLEnv, liveKeyFileEnv, liveModelEnv)
	if dir := os.Getenv("AGENTLOOP_LIVE_RECORD"); dir != "" {
		base = recordLiveStreams(t, base, dir, label)
	}
	const word = "PLUM-IBIS-7349"
	tool := (&liveInventory{}).register()
	text := func(role Role, text string) Message {
		return Message{Role: role, Blocks: []Block{{Kind: TextBlock, Text: text}}}
	}
	history := make([]Message, 0, 40)
	for i := 1; i <= 10; i++ {
		item, callID := fmt.Sprintf("crate %d", i), fmt.Sprintf("call_inventory_%d", i)
		label := fmt.Sprintf("label-%d", i)
		if i == 1 {
			label = word
		}
		history = append(history,
			text(User, "Inventory "+item+" and remember its access label."),
			Message{Role: Assistant, Blocks: []Block{{Kind: ToolCallBlock, Name: tool.Name, ToolCallID: callID,
				Input: json.RawMessage(fmt.Sprintf(`{"item":%q}`, item))}}},
			Message{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, Name: tool.Name, ToolCallID: callID,
				Text: "Access label: " + label + ". " + strings.Repeat("The shipping manifest records the crate's inventory, shelf position, and inspection history. ", 5)}}},
			text(Assistant, "I have noted the inventory and access label for "+item+"."),
		)
	}
	req := CallRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: kind, BaseURL: liveBaseURL(base, kind), Token: fileToken(keyFile)},
			ID:       id, Price: livePrice,
		},
		System:       "Keep track of the warehouse's access labels and answer from the recorded inventory.",
		History:      history,
		Input:        []Message{text(User, "Confirm that the inventory log is ready. Do not call another tool.")},
		Tools:        []ToolSpec{{Name: tool.Name, Description: tool.Description, Schema: tool.Schema}},
		OutputTokens: 4096, Time: liveTime(t),
	}
	call := func(stage string) CallResult {
		t.Helper()
		result, err := Call(context.Background(), req)
		if err != nil || result.Fault != "" {
			t.Fatalf("%s: %v, fault %s (status %d): %s", stage, err, result.Fault, result.Status, result.Detail)
		}
		t.Logf("%s: requested %s, served %s, finish %s (raw %q), usage %+v",
			stage, id, result.Step.Model, result.Step.Finish, result.FinishRaw, result.Step.Usage)
		return result
	}
	call("inventory history")
	req.Compact = &CompactRequest{}
	if kind == OpenAIResponses {
		req.OutputTokens = OpenAICompactionMinOutputTokens
	}
	compacted := call("compaction")
	block := onlyCompaction(t, compacted)
	switch kind {
	case AnthropicMessages:
		var raw struct{ Content, Signature string }
		if err := json.Unmarshal(block.Raw, &raw); err != nil || raw.Content == "" || raw.Signature == "" || compacted.FinishRaw != "compaction" {
			t.Fatalf("wanted a signed summary and compaction stop, got valid JSON=%t, %d summary bytes, %d signature bytes, stop %q",
				err == nil, len(raw.Content), len(raw.Signature), compacted.FinishRaw)
		}
	case OpenAIResponses:
		if block.ItemID == "" || block.Encrypted == "" {
			t.Fatal("the compaction item did not carry its id and encrypted content")
		}
	}

	req.Compact, req.OutputTokens = nil, 4096
	req.History = []Message{{Role: Assistant, Blocks: []Block{block}}}
	req.Input = []Message{text(User, "What is the access label of crate 1? Reply with the exact label, nothing else.")}
	answer := call("replay")
	for _, block := range answer.Step.Blocks {
		if block.Kind == TextBlock && strings.Contains(block.Text, word) {
			t.Logf("replay recovered %s", word)
			return
		}
	}
	t.Fatalf("replay did not recover %s", word)
}

func recordLiveStreams(t *testing.T, base, dir, label string) string {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		t.Fatal("the live gateway base URL is not an HTTP endpoint")
	}
	target.Path = strings.TrimSuffix(strings.TrimRight(target.Path, "/"), "/v1")
	var count atomic.Int64
	server := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ModifyResponse: func(r *http.Response) error {
			media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if r.StatusCode != http.StatusOK || media != "text/event-stream" {
				return nil
			}
			path := filepath.Join(dir, fmt.Sprintf("compaction-%s-%d.sse", label, count.Add(1)))
			f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			r.Body = &recordedStream{Reader: io.TeeReader(r.Body, f), body: r.Body, file: f}
			return nil
		},
	})
	t.Cleanup(server.Close)
	return server.URL
}

type recordedStream struct {
	io.Reader
	body io.Closer
	file *os.File
}

func (s *recordedStream) Close() error { return errors.Join(s.body.Close(), s.file.Close()) }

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

// liveInputs are the base URL, the key file and the model id the named variables hold, or a skip
// naming the ones that are unset, so a run with no gateway reports why it made no call. It names
// the variables and never prints what they hold.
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

// liveBaseURL is the endpoint base one protocol's own paths hang off, from the gateway's base URL:
// the Anthropic provider posts to <base>/v1/messages, while the two OpenAI providers post to
// <base>/responses and <base>/chat/completions, so those two are given the gateway's /v1. A base
// URL written with that /v1 already on it, or with a trailing slash, names the same gateway.
func liveBaseURL(base string, kind Kind) string {
	root := strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	if kind == AnthropicMessages {
		return root
	}
	return root + "/v1"
}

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
