package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	aisdk "github.com/grafana/ai-sdk"
)

// The recordings the rows below serve, byte for byte, are the model gateway's own streams for one
// call each, captured as kinds_test.go's TestAStepCarriesTheModelTheGatewayServed captures its
// own, with the gateway's address in $GATEWAY_URL and its key in $GATEWAY_KEY:
//
// claudeToolCalls, claude-sonnet-5-5 on Anthropic's Messages API, its reply a thinking block with
// its signature, prose and two calls of the read tool, from the request body
//
//	{"model":"claude-sonnet-5-5","max_tokens":4000,"stream":true,"thinking":{"type":"adaptive","display":"summarized"},
//	 "output_config":{"effort":"high"},"tools":[{"name":"read","description":"Read a file.","input_schema":{"type":"object",
//	 "properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}}],"messages":[{"role":"user",
//	 "content":"Before you answer, think about which of note.txt and plan.txt to read first, then read both with the read
//	 tool, one call each, in the same reply."}]}
//
// in $REQUEST_FILE:
//
//	printf "x-api-key: %s" "$GATEWAY_KEY" | curl -sS -m 180 -H @- -H "anthropic-version: 2023-06-01" \
//	  -H "content-type: application/json" "$GATEWAY_URL/v1/messages" --data-binary @"$REQUEST_FILE" \
//	  -o testdata/gateway-claude-sonnet-5-5-tool-calls.sse
//
// gptToolCall, gpt-6.1-sol on OpenAI's Responses API, its reply a reasoning item with its
// encrypted content and one call of the read tool, from the request body
//
//	{"model":"gpt-6.1-sol","stream":true,"store":false,"include":["reasoning.encrypted_content"],
//	 "reasoning":{"effort":"medium","summary":"auto"},"max_output_tokens":4000,"tools":[{"type":"function","name":"read",
//	 "description":"Read a file.","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],
//	 "additionalProperties":false},"strict":true}],"input":[{"role":"user","content":"Think about which of note.txt and
//	 plan.txt to read first, then read both with the read tool, one call each, in the same reply, before you answer."}]}
//
// in $REQUEST_FILE, with the account's safety identifier and access programs the response echoes
// replaced, since this repository is public:
//
//	printf "Authorization: Bearer %s" "$GATEWAY_KEY" | curl -sS -m 180 -H @- -H "content-type: application/json" \
//	  "$GATEWAY_URL/v1/responses" --data-binary @"$REQUEST_FILE" |
//	  sed -e 's/"safety_identifier":"[^"]*"/"safety_identifier":"example"/g' -e 's/"access_programs":{[^}]*}/"access_programs":{}/g' \
//	  >testdata/gateway-gpt-6-1-sol-tool-call.sse
const (
	claudeToolCalls = "gateway-claude-sonnet-5-5-tool-calls.sse"
	gptToolCall     = "gateway-gpt-6-1-sol-tool-call.sse"
)

// recording is one of testdata's recorded streams.
func recording(t *testing.T, name string) []byte {
	t.Helper()
	stream, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

// callRequest is a Call of the fixture's request against s on kind's protocol: its model, system
// prompt and question, its read tool offered as a spec, its output token bound and its time bound.
func callRequest(t *testing.T, s *standIn, kind Kind) CallRequest {
	t.Helper()
	f := newFixture(t, s, kind, 1)
	tool := f.req.Tools[0]
	return CallRequest{
		Model: f.req.Model, System: f.req.System, Input: f.req.Input,
		Tools:        []ToolSpec{{Name: tool.Name, Description: tool.Description, Schema: tool.Schema}},
		OutputTokens: f.req.Bounds.OutputTokens, Time: f.req.Bounds.Time,
		base: f.req.base,
	}
}

// A Call whose reply calls tools returns those calls unrun: the reply's blocks hold each call
// with the arguments the model wrote and no result, the endpoint gets the one request and none
// with a tool's result, and the step carries the provider's own output items, the model the
// provider served and the call's usage. On anthropic-messages the output items are the reply's
// content blocks, each the provider's JSON with its streamed deltas put in: the thinking with
// the signature its delta carried, the prose, and each tool_use with the input as the model wrote
// it, the caller the provider named beside it, and so they are on azure-anthropic, which speaks the
// same stream. On openai-responses they are the items the stream reported done, byte for byte.
func TestACallReturnsTheToolCallsUnrun(t *testing.T) {
	t.Parallel()
	rows := []struct {
		kind       Kind
		recording  string
		served     string
		finishRaw  string
		calls      []Block
		native     func(t *testing.T, stream []byte, native []json.RawMessage)
		input, out int
	}{
		{
			kind: AnthropicMessages, recording: claudeToolCalls, served: "claude-sonnet-5-5", finishRaw: "tool_use",
			calls: []Block{
				{Kind: ToolCallBlock, ToolCallID: "toolu_017rHEwVH2qCUmJGkqttUbzt", Name: "read", Input: json.RawMessage(`{"path": "note.txt"}`)},
				{Kind: ToolCallBlock, ToolCallID: "toolu_01MY9XWVfDQsUhkk8VuSMQYj", Name: "read", Input: json.RawMessage(`{"path": "plan.txt"}`)},
			},
			native: func(t *testing.T, stream []byte, native []json.RawMessage) {
				signature := deltaField(t, stream, "signature_delta", "signature")
				want := []string{
					`{"type":"thinking","thinking":"I'm deciding which file to read first, since the notes might give context for the plan. Then I'll read both files, making two calls in the same block.\n\n","signature":` + quote(signature) + `}`,
					`{"type":"text","text":"I'll read note.txt first, since notes often give context that helps with reading a plan. I'll read plan.txt in the same step, because neither call depends on the other."}`,
					`{"type":"tool_use","id":"toolu_017rHEwVH2qCUmJGkqttUbzt","name":"read","input":{"path": "note.txt"},"caller":{"type":"direct"}}`,
					`{"type":"tool_use","id":"toolu_01MY9XWVfDQsUhkk8VuSMQYj","name":"read","input":{"path": "plan.txt"},"caller":{"type":"direct"}}`,
				}
				if len(native) != len(want) {
					t.Fatalf("%d output items, want the reply's %d content blocks:\n%s", len(native), len(want), native)
				}
				for i := range want {
					if !sameJSON(t, native[i], []byte(want[i])) {
						t.Errorf("output item %d is\n%s\nwant\n%s", i, native[i], want[i])
					}
				}
				for i, path := range []string{"note.txt", "plan.txt"} {
					if input := memberBytes(t, native[2+i], "input"); string(input) != `{"path": "`+path+`"}` {
						t.Errorf("tool_use %d's input is %s, want the bytes the model wrote", i+1, input)
					}
				}
			},
			input: 411, out: 233,
		},
		{
			kind: OpenAIResponses, recording: gptToolCall, served: "gpt-6.1-sol", finishRaw: "",
			calls: []Block{
				{Kind: ToolCallBlock, ToolCallID: "call_ccfd51f9eb6f4bb58277f4a1156437a7", Name: "read", Input: json.RawMessage(`{"path":"note.txt"}`)},
			},
			native: func(t *testing.T, stream []byte, native []json.RawMessage) {
				want := doneItems(t, stream)
				if len(want) != 2 {
					t.Fatalf("the recording reports %d items done, want its reasoning item and its call", len(want))
				}
				if len(native) != len(want) {
					t.Fatalf("%d output items, want the %d the stream reported done", len(native), len(want))
				}
				for i := range want {
					if !bytes.Equal(native[i], want[i]) {
						t.Errorf("output item %d is\n%s\nwant it byte for byte as the stream carried it\n%s", i, native[i], want[i])
					}
				}
			},
			input: 73, out: 41,
		},
	}
	// The Azure provider names the deployment it called as the model that served the call.
	azure := rows[0]
	azure.kind, azure.served = AzureAnthropic, "claude-standin"
	for _, c := range append(rows, azure) {
		t.Run(string(c.kind), func(t *testing.T) {
			t.Parallel()
			stream := recording(t, c.recording)
			s := newStandIn(t, reply{body: stream})
			var text strings.Builder
			req := callRequest(t, s, c.kind)
			req.OnText = func(delta string) error {
				text.WriteString(delta)
				return nil
			}
			result, err := Call(context.Background(), req)
			if err != nil || result.Fault != "" {
				t.Fatalf("Call answered %+v, %v; want a reply", result, err)
			}
			if got := s.attempts(); len(got) != 1 {
				t.Fatalf("the endpoint got %d requests, want the call's one and none carrying a tool's result", len(got))
			}
			step := result.Step
			var calls []Block
			for _, block := range step.Blocks {
				switch block.Kind {
				case ToolCallBlock:
					calls = append(calls, block)
				case ToolResultBlock:
					t.Errorf("the reply holds a result for call %s: a Call runs no tool", block.ToolCallID)
				}
			}
			if len(calls) != len(c.calls) {
				t.Fatalf("the reply's tool calls are %+v, want %+v", calls, c.calls)
			}
			for i, want := range c.calls {
				if got := calls[i]; got.ToolCallID != want.ToolCallID || got.Name != want.Name || string(got.Input) != string(want.Input) {
					t.Errorf("tool call %d is %+v, want %+v", i+1, got, want)
				}
			}
			if step.Finish != "tool-calls" || result.FinishRaw != c.finishRaw {
				t.Errorf("the reply finished %q, raw %q; want tool-calls, raw %q", step.Finish, result.FinishRaw, c.finishRaw)
			}
			if step.Model != c.served {
				t.Errorf("the step's model is %q, want %s, which the provider served", step.Model, c.served)
			}
			if step.Usage.Input != c.input || step.Usage.Output != c.out || !step.Usage.Metered {
				t.Errorf("the step's usage is %+v, want %d input and %d output tokens", step.Usage, c.input, c.out)
			}
			c.native(t, stream, step.Native)
			if anthropicKind(c.kind) && !strings.HasPrefix(text.String(), "I'll read note.txt first") {
				t.Errorf("OnText was given %q, want the reply's prose", text.String())
			}
		})
	}
}

func TestChatCallKeepsNativeChunksByteForByte(t *testing.T) {
	wire := chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "Visible ", "answer.")
	s := newStandIn(t, wire)
	result, err := Call(t.Context(), callRequest(t, s, OpenAIChat))
	if err != nil || result.Fault != "" {
		t.Fatalf("call returned %+v, %v", result, err)
	}
	var want []json.RawMessage
	for _, line := range bytes.Split(wire.body, []byte{'\n'}) {
		if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok && json.Valid(data) {
			want = append(want, data)
		}
	}
	if len(want) < 3 || !slices.EqualFunc(result.Step.Native, want, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
		t.Fatalf("native chunks %s; want all %d original JSON chunks", result.Step.Native, len(want))
	}
}

// A Call whose stream is cut in the middle of the reply, inside its first tool call, is a
// provider fault and no part of a reply: the step holds no block, no output item and no usage,
// so a caller saves nothing of the reply and runs no tool of it. The stream is cut both ways a
// connection can end there: cleanly, as a proxy ends a response whose upstream broke, and with
// the connection reset. Neither is made again: the stream broke after its first byte.
func TestACallCutMidReplyIsAFaultWithNoPartialResult(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind      Kind
		recording string
		// cut is a piece of the event the stream ends after.
		cut string
	}{
		{kind: AnthropicMessages, recording: claudeToolCalls, cut: `"partial_json":": \"note"`},
		{kind: OpenAIResponses, recording: gptToolCall, cut: `"delta":"path"`},
	} {
		for _, reset := range []bool{false, true} {
			name := string(c.kind) + "/clean end"
			if reset {
				name = string(c.kind) + "/reset"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				cut := cutAfter(t, recording(t, c.recording), c.cut)
				s := newStandIn(t, reply{body: cut, reset: reset})
				result, err := Call(context.Background(), callRequest(t, s, c.kind))
				if err != nil {
					t.Fatalf("Call returned %v, want a fault", err)
				}
				if result.Fault != FaultProviderError {
					t.Errorf("fault %q (%s), want %q", result.Fault, result.Detail, FaultProviderError)
				}
				if !reflect.DeepEqual(result.Step, Step{}) || result.Value != nil || result.FinishRaw != "" {
					t.Errorf("the result carries part of the reply: step %+v, value %s, finish %q", result.Step, result.Value, result.FinishRaw)
				}
				if n := len(s.attempts()); n != 1 {
					t.Errorf("the endpoint got %d requests, want the one call, never made again", n)
				}
			})
		}
	}
}

// A Call sends the tool choice its caller gave, in each protocol's own words, and offers every
// tool it was given: auto, none, required, and one tool by its name. A model that answers a
// forced choice with a 400 is sent auto instead and offered every tool: for required as they are,
// and for a named tool with the others withdrawn after the newest message where the model takes
// tool changes, and not at all where it does not. Each reply but none's calls the named tool, as
// a forced choice makes it.
func TestACallSendsItsCallersToolChoice(t *testing.T) {
	t.Parallel()
	list := ToolSpec{Name: "list", Description: "List files.", Schema: json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`)}
	for _, c := range []struct {
		kind        Kind
		model       string
		toolChanges bool
		choice      ToolChoice
		// sent is the request's tool_choice as JSON, offered the tools it offers, and withdrawn
		// the tools its system messages withdraw.
		sent      string
		offered   []string
		withdrawn []string
		// refused is the error Call returns before any request.
		refused error
	}{
		{kind: AnthropicMessages, choice: ToolChoice{}, sent: `{"type":"auto"}`, offered: []string{"read", "list"}},
		{kind: AnthropicMessages, choice: ToolChoice{Type: ToolChoiceNone}, sent: `{"type":"none"}`, offered: []string{"read", "list"}},
		{kind: AnthropicMessages, choice: ToolChoice{Type: ToolChoiceRequired}, sent: `{"type":"any"}`, offered: []string{"read", "list"}},
		{kind: AnthropicMessages, choice: ToolChoice{Type: ToolChoiceTool, Name: "list"}, sent: `{"type":"tool","name":"list"}`, offered: []string{"read", "list"}},
		{kind: AnthropicMessages, model: "claude-opus-5-5", choice: ToolChoice{Type: ToolChoiceRequired}, sent: `{"type":"auto"}`, offered: []string{"read", "list"}},
		{kind: AnthropicMessages, model: "claude-opus-5-5", toolChanges: true, choice: ToolChoice{Type: ToolChoiceTool, Name: "list"}, sent: `{"type":"auto"}`, offered: []string{"read", "list"}, withdrawn: []string{"read"}},
		{kind: AnthropicMessages, model: "claude-opus-5-5", choice: ToolChoice{Type: ToolChoiceTool, Name: "list"}, refused: ErrToolChangeUnsupported},
		{kind: OpenAIResponses, choice: ToolChoice{}, sent: `"auto"`, offered: []string{"read", "list"}},
		{kind: OpenAIResponses, choice: ToolChoice{Type: ToolChoiceNone}, sent: `"none"`, offered: []string{"read", "list"}},
		{kind: OpenAIResponses, choice: ToolChoice{Type: ToolChoiceRequired}, sent: `"required"`, offered: []string{"read", "list"}},
		{kind: OpenAIResponses, choice: ToolChoice{Type: ToolChoiceTool, Name: "list"}, sent: `{"type":"function","name":"list"}`, offered: []string{"read", "list"}},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s%s/tool changes %t", c.kind, c.model, c.choice.Type, c.choice.Name, c.toolChanges), func(t *testing.T) {
			t.Parallel()
			answer := anthropicStream("tool_use", anthropicUsage{Input: 5, Output: 2}, anthropicToolUse("toolu_1", "list", map[string]any{}))
			if c.kind == OpenAIResponses {
				answer = openaiStream(openaiUsage{Input: 5, Output: 2}, "", openaiToolCall("fc_1", "call_1", "list", map[string]any{}))
			}
			if c.choice.Type == ToolChoiceNone {
				answer = anthropicStream("end_turn", anthropicUsage{Input: 5, Output: 2}, anthropicText("Done."))
				if c.kind == OpenAIResponses {
					answer = openaiStream(openaiUsage{Input: 5, Output: 2}, "", openaiMessage("msg_1", "Done."))
				}
			}
			s := newStandIn(t, answer)
			req := callRequest(t, s, c.kind)
			if c.model != "" {
				req.Model.ID = c.model
			}
			req.Model.ToolChanges = c.toolChanges
			req.Tools, req.ToolChoice = append(req.Tools, list), c.choice
			if c.refused != nil {
				if _, err := Call(context.Background(), req); !errors.Is(err, c.refused) {
					t.Errorf("Call returned %v, want %v", err, c.refused)
				}
				if n := len(s.attempts()); n != 0 {
					t.Errorf("%d requests, want none", n)
				}
				return
			}
			if result, err := Call(context.Background(), req); err != nil || result.Fault != "" {
				t.Fatalf("Call answered %+v, %v", result, err)
			}
			got := s.requests()
			if len(got) != 1 {
				t.Fatalf("%d requests, want 1", len(got))
			}
			body := got[0].decoded(t)
			if sent, _ := json.Marshal(body["tool_choice"]); !sameJSON(t, sent, []byte(c.sent)) {
				t.Errorf("tool_choice %s, want %s", sent, c.sent)
			}
			var offered []string
			for _, tool := range body["tools"].([]any) {
				offered = append(offered, tool.(map[string]any)["name"].(string))
			}
			slices.Sort(offered)
			want := slices.Sorted(slices.Values(c.offered))
			if !slices.Equal(offered, want) {
				t.Errorf("the request offers %v, want %v", offered, want)
			}
			var withdrawn []string
			for _, blocks := range systemsIn(t, got[0].body) {
				for _, block := range blocks {
					if name, ok := strings.CutPrefix(block, "tool_removal "); ok {
						withdrawn = append(withdrawn, name)
					}
				}
			}
			if !slices.Equal(withdrawn, c.withdrawn) {
				t.Errorf("the request withdraws %v, want %v", withdrawn, c.withdrawn)
			}
		})
	}
}

// A Call that asks for a Final object answers with the object the reply is, and a reply that is
// no object of the form is a malformed fault that still carries the reply, which the provider
// sent whole.
func TestACallReadsItsReplyAgainstFinal(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, reply string
		fault       Fault
	}{
		{name: "an object of the form", reply: `{"prose":"The note says plum."}`},
		{name: "no object", reply: "The note says plum.", fault: FaultMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 5, Output: 9}, anthropicText(c.reply)))
			req := callRequest(t, s, AnthropicMessages)
			req.Tools, req.Final = nil, json.RawMessage(proseSchema)
			result, err := Call(context.Background(), req)
			if err != nil || result.Fault != c.fault {
				t.Fatalf("Call answered fault %q (%s), %v; want %q", result.Fault, result.Detail, err, c.fault)
			}
			if c.fault == "" && !sameJSON(t, result.Value, []byte(c.reply)) {
				t.Errorf("the value is %s, want %s", result.Value, c.reply)
			}
			if c.fault != "" && result.Value != nil {
				t.Errorf("a malformed reply has the value %s", result.Value)
			}
			if blocks := result.Step.Blocks; len(blocks) != 1 || blocks[0].Text != c.reply {
				t.Errorf("the step's blocks are %+v, want the reply's text", blocks)
			}
			got := s.requests()
			if len(got) != 1 {
				t.Fatalf("%d requests, want 1", len(got))
			}
			if config, _ := got[0].decoded(t)["output_config"].(map[string]any); config["format"] == nil {
				t.Errorf("the call did not carry the schema in output_config.format: %s", got[0].body)
			}
		})
	}
}

func TestCallOptionsLeaveSpareCapacityUntouched(t *testing.T) {
	t.Parallel()
	base := make([]aisdk.StreamOption, 1, 4)
	base[0] = aisdk.WithMaxRetries(0)
	c := &caller{opts: base}
	opts := c.callOptions(nil, nil)
	if len(opts) != 3 || opts[1] == nil || opts[2] == nil {
		t.Fatal("call options lack the model messages or stop rule")
	}
	for i, opt := range base[len(base):cap(base)] {
		if opt != nil {
			t.Errorf("call wrote an option into spare slot %d of the caller's options", len(base)+i)
		}
	}
}

// A Call the package cannot make is an error before any request, including when a tool choice
// names a tool not offered or a tool has no name, is offered twice or has no valid schema.
func TestACallItCannotMakeIsRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	for name, change := range map[string]func(*CallRequest){
		"a choice of a tool not offered": func(r *CallRequest) { r.ToolChoice = ToolChoice{Type: ToolChoiceTool, Name: "write"} },
		"a tool with no name":            func(r *CallRequest) { r.Tools[0].Name = "" },
		"a tool offered twice":           func(r *CallRequest) { r.Tools = append(r.Tools, r.Tools[0]) },
		"an invalid tool schema":         func(r *CallRequest) { r.Tools[0].Schema = json.RawMessage(`{`) },
		"no output token bound":          func(r *CallRequest) { r.OutputTokens = 0 },
		"no time bound":                  func(r *CallRequest) { r.Time = 0 },
		"an unknown tool choice":         func(r *CallRequest) { r.ToolChoice = ToolChoice{Type: "any"} },
	} {
		req := callRequest(t, s, AnthropicMessages)
		change(&req)
		if result, err := Call(context.Background(), req); err == nil {
			t.Errorf("%s: Call answered %+v, want an error", name, result)
		}
	}
	if n := len(s.attempts()); n != 0 {
		t.Errorf("%d requests reached the endpoint, want none", n)
	}
}

// deltaField is the field of the one content_block_delta of type kind in a recorded Messages API
// stream.
func deltaField(t *testing.T, stream []byte, kind, field string) string {
	t.Helper()
	var found []string
	for _, line := range strings.Split(string(stream), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Delta map[string]any `json:"delta"`
		}
		if json.Unmarshal([]byte(data), &event) == nil && event.Delta["type"] == kind {
			found = append(found, event.Delta[field].(string))
		}
	}
	if len(found) != 1 {
		t.Fatalf("the recording holds %d %s deltas, want one", len(found), kind)
	}
	return found[0]
}

// doneItems are the items a recorded Responses API stream reported done, each as the event's own
// bytes hold it.
func doneItems(t *testing.T, stream []byte) []json.RawMessage {
	t.Helper()
	var items []json.RawMessage
	for _, line := range strings.Split(string(stream), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || !strings.Contains(data, `"type":"response.output_item.done"`) {
			continue
		}
		items = append(items, memberBytes(t, []byte(data), "item"))
	}
	return items
}

// memberBytes is the bytes of a JSON object's member name, as the object holds them.
func memberBytes(t *testing.T, object []byte, name string) []byte {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(object, &members); err != nil {
		t.Fatalf("%v: %s", err, object)
	}
	return members[name]
}

// cutAfter is a recorded stream up to and including the event that holds piece, the stream cut
// there in the middle of the reply.
func cutAfter(t *testing.T, stream []byte, piece string) []byte {
	t.Helper()
	at := bytes.Index(stream, []byte(piece))
	if at < 0 {
		t.Fatalf("the recording holds no %s", piece)
	}
	end := bytes.Index(stream[at:], []byte("\n\n"))
	return stream[:at+end+2]
}
