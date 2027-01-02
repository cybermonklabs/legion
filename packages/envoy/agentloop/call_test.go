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

const (
	claudeToolCalls = "gateway-claude-sonnet-5-5-tool-calls.sse"
	gptToolCall     = "gateway-gpt-6-1-sol-tool-call.sse"
)

func recording(t *testing.T, name string) []byte {
	t.Helper()
	stream, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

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

// A Call hands OnToolInput each tool call's arguments while they stream: the provider's id for the
// call, the tool's name, and the arguments so far as JSON. Each call of a recorded reply gets at
// least two snapshots, in the order its calls stream, none repeating the one before, and its last
// snapshot is, byte for byte, the arguments the Step holds. So it is for the input_json_delta
// events of anthropic-messages and of azure-anthropic, which speaks the same stream, and for the
// function_call_arguments.delta events of openai-responses. An OnToolInput that fails ends the
// call with its error. Control: a caller that never calls OnToolInput hands over no snapshot.
func TestCallOnToolInput(t *testing.T) {
	t.Parallel()
	rows := []struct {
		kind      Kind
		recording string
	}{
		{AnthropicMessages, claudeToolCalls},
		{AzureAnthropic, claudeToolCalls},
		{OpenAIResponses, gptToolCall},
	}
	for _, c := range rows {
		t.Run(string(c.kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, reply{body: recording(t, c.recording)})
			req := callRequest(t, s, c.kind)
			var order []string
			snapshots := map[string][]string{}
			req.OnToolInput = func(callID, name string, snapshot json.RawMessage) error {
				if !json.Valid(snapshot) {
					t.Errorf("call %s's snapshot %s is not JSON", callID, snapshot)
				}
				if _, seen := snapshots[callID]; !seen {
					order = append(order, callID)
				}
				snapshots[callID] = append(snapshots[callID], name+" "+string(snapshot))
				return nil
			}
			result, err := Call(context.Background(), req)
			if err != nil || result.Fault != "" {
				t.Fatalf("Call answered %+v, %v; want a reply", result, err)
			}
			var calls []Block
			var ids []string
			for _, block := range result.Step.Blocks {
				if block.Kind == ToolCallBlock {
					calls = append(calls, block)
					ids = append(ids, block.ToolCallID)
				}
			}
			if len(calls) == 0 || !slices.Equal(order, ids) {
				t.Fatalf("OnToolInput was given snapshots of the calls %q, want the reply's calls %q in order", order, ids)
			}
			for _, call := range calls {
				got := snapshots[call.ToolCallID]
				if len(got) < 2 {
					t.Errorf("call %s got the snapshots %q, want at least two as its arguments grew", call.ToolCallID, got)
					continue
				}
				for i, snapshot := range got {
					if !strings.HasPrefix(snapshot, call.Name+" ") || i > 0 && snapshot == got[i-1] {
						t.Errorf("call %s's snapshot %d is %s, want tool %s and arguments other than the snapshot before", call.ToolCallID, i+1, snapshot, call.Name)
					}
				}
				if last, want := got[len(got)-1], call.Name+" "+string(call.Input); last != want {
					t.Errorf("call %s's last snapshot is %s, want the tool and the Step's arguments %s", call.ToolCallID, last, want)
				}
			}
		})
	}
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		s := newStandIn(t, reply{body: recording(t, claudeToolCalls)})
		req := callRequest(t, s, AnthropicMessages)
		stopped := errors.New("the draft's reader went away")
		req.OnToolInput = func(string, string, json.RawMessage) error { return stopped }
		if _, err := Call(context.Background(), req); !errors.Is(err, stopped) {
			t.Fatalf("Call returned %v, want OnToolInput's error", err)
		}
	})
}

// A call's last draft is, byte for byte, the arguments the Step holds: also for a call whose
// arguments came whole in its start or with no start at all, for one whose streamed text differs
// from them, and for each call whose provider id an earlier call has, whose arguments the Step
// takes from the last such call. The streamed text of a repeated id is not drafted, since it
// cannot be told apart from the earlier call's, and a call the provider ran gets no draft. Deep
// arguments are drafted as they open. OnToolInput owns each draft it is given: changing one
// changes neither the Step's arguments nor the drafts that follow. Controls: a caller that ends a
// call's drafts with its last read of the streamed text, that drafts the text of a repeated id or
// of a call the provider ran, or that hands OnToolInput bytes it keeps, fails a row.
func TestToolInputDrafts(t *testing.T) {
	t.Parallel()
	type draft struct{ id, name, snapshot string }
	read := aisdk.StreamToolInputStart{ID: "a", ToolName: "read"}
	write := aisdk.StreamToolInputStart{ID: "a", ToolName: "write"}
	readCall := func(input string) aisdk.StreamToolCall {
		return aisdk.StreamToolCall{ToolCallID: "a", ToolName: "read", Input: json.RawMessage(input)}
	}
	writeCall := aisdk.StreamToolCall{ToolCallID: "a", ToolName: "write", Input: json.RawMessage(`{"path":"b.txt"}`)}
	deep := strings.Repeat("[", 100)
	nested := deep + "1" + strings.Repeat("]", 100)
	rows := []struct {
		name string
		feed func(c *caller)
		want []draft
	}{
		{"arguments that did not stream", func(c *caller) {
			c.startToolInput(read)
			c.endToolInput(readCall(`{"path":"a.txt"}`))
			c.endToolInput(aisdk.StreamToolCall{ToolCallID: "b", ToolName: "bash", Input: json.RawMessage(`{"command":"ls"}`)})
		}, []draft{{"a", "read", `{"path":"a.txt"}`}, {"b", "bash", `{"command":"ls"}`}}},
		{"streamed text that differs from the Step's arguments", func(c *caller) {
			c.startToolInput(read)
			c.addToolInput("a", `{"path": `)
			c.addToolInput("a", `"a.txt"}`)
			c.endToolInput(readCall(`{"path":"a.txt"}`))
		}, []draft{{"a", "read", `{}`}, {"a", "read", `{"path": "a.txt"}`}, {"a", "read", `{"path":"a.txt"}`}}},
		{"a provider id repeated after its call", func(c *caller) {
			c.startToolInput(read)
			c.addToolInput("a", `{"path":"a.txt"}`)
			c.endToolInput(readCall(`{"path":"a.txt"}`))
			c.startToolInput(write)
			c.addToolInput("a", `{"path":"c.txt"}`)
			c.endToolInput(writeCall)
		}, []draft{{"a", "read", `{"path":"a.txt"}`}, {"a", "write", `{"path":"b.txt"}`}}},
		{"a provider id repeated while its call streams", func(c *caller) {
			c.startToolInput(read)
			c.startToolInput(write)
			c.addToolInput("a", `{"path":"a.txt"}`)
			c.addToolInput("a", `{"path":"b.txt"}`)
			c.endToolInput(readCall(`{"path":"a.txt"}`))
			c.endToolInput(writeCall)
		}, []draft{{"a", "read", `{"path":"a.txt"}`}, {"a", "write", `{"path":"b.txt"}`}}},
		{"a call the provider ran", func(c *caller) {
			c.startToolInput(aisdk.StreamToolInputStart{ID: "s", ToolName: "web_search", ProviderExecuted: true})
			c.addToolInput("s", `{"query":"x"}`)
			c.endToolInput(aisdk.StreamToolCall{ToolCallID: "s", ToolName: "web_search", Input: json.RawMessage(`{"query":"x"}`), ProviderExecuted: true})
		}, nil},
		{"deeply nested arguments", func(c *caller) {
			c.startToolInput(read)
			c.addToolInput("a", deep)
			c.addToolInput("a", strings.TrimPrefix(nested, deep))
			c.endToolInput(readCall(nested))
		}, []draft{{"a", "read", deep + strings.Repeat("]", 100)}, {"a", "read", nested}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []draft
			c := &caller{onToolInput: func(id, name string, snapshot json.RawMessage) error {
				got = append(got, draft{id, name, string(snapshot)})
				return nil
			}}
			row.feed(c)
			if !slices.Equal(got, row.want) {
				t.Errorf("OnToolInput was given %q, want %q", got, row.want)
			}
		})
	}
	t.Run("a draft changed by OnToolInput", func(t *testing.T) {
		t.Parallel()
		var got []string
		c := &caller{onToolInput: func(_, _ string, snapshot json.RawMessage) error {
			got = append(got, string(snapshot))
			for i := range snapshot {
				snapshot[i] = ' '
			}
			return nil
		}}
		call := readCall(`{"path":"a.txt"}`)
		c.startToolInput(read)
		c.addToolInput("a", `{"path":"a`)
		c.addToolInput("a", `.txt"}`)
		c.endToolInput(call)
		if string(call.Input) != `{"path":"a.txt"}` {
			t.Errorf("OnToolInput changed the Step's arguments to %q", call.Input)
		}
		if want := []string{`{"path":"a"}`, `{"path":"a.txt"}`}; !slices.Equal(got, want) {
			t.Errorf("OnToolInput, which blanks each draft it is given, was given %q, want %q", got, want)
		}
	})
}

// A draft of arguments that are still streaming is their text cut back to its last whole value,
// or to the string value it is in, and closed. So each draft is JSON and holds no number, literal,
// key or escape the model has not finished writing, however the text is split into deltas, and
// deep nesting costs one closer per level. Text that is not JSON gets no draft. Control: a scanner
// that takes a number as whole before a delimiter ends it drafts {"x":1e+2 as {"x":1e+2}, the
// start of a different number.
func TestToolInputDraftsHoldOnlyWholeValues(t *testing.T) {
	t.Parallel()
	rows := []struct{ text, want string }{
		{`  `, ``},
		{`{`, `{}`},
		{`{"path":"a.t`, `{"path":"a.t"}`},
		{`{"x":1e+2`, `{}`},
		{`{"x":1e+2,`, `{"x":1e+2}`},
		{`{"x":1e+2}`, `{"x":1e+2}`},
		{`{"a":1,"b`, `{"a":1}`},
		{`{"a":1,"b":`, `{"a":1}`},
		{`{"a":1,"b":[`, `{"a":1,"b":[]}`},
		{`[1, 2 `, `[1, 2]`},
		{`{"a":tru`, `{}`},
		{`{"a":true}`, `{"a":true}`},
		{`{"a":"x\`, `{"a":"x"}`},
		{`{"a":"x\u00`, `{"a":"x"}`},
		{`{"a":"x\n`, `{"a":"x\n"}`},
		{`{"a":"x\"[`, `{"a":"x\"["}`},
		{`{"k\":[[[`, `{}`},
		{`{"a":{"b":[1,{"c":"d`, `{"a":{"b":[1,{"c":"d"}]}}`},
		{`{"a":]`, ``},
		{`{"a":1}}`, ``},
		{`{"a":1,}`, ``},
		{strings.Repeat(`[`, 5000), strings.Repeat(`[`, 5000) + strings.Repeat(`]`, 5000)},
	}
	for _, row := range rows {
		whole, split := &argumentDraft{}, &argumentDraft{}
		whole.write(row.text)
		for i := range len(row.text) {
			split.write(row.text[i : i+1])
		}
		for how, d := range map[string]*argumentDraft{"whole": whole, "byte by byte": split} {
			if got := string(d.snapshot()); got != row.want {
				t.Errorf("the draft of %.40q written %s is %.60q, want %.60q", row.text, how, got, row.want)
			}
		}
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
		cut       string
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
		sent        string
		offered     []string
		withdrawn   []string
		refused     error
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

func memberBytes(t *testing.T, object []byte, name string) []byte {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(object, &members); err != nil {
		t.Fatalf("%v: %s", err, object)
	}
	return members[name]
}

func cutAfter(t *testing.T, stream []byte, piece string) []byte {
	t.Helper()
	at := bytes.Index(stream, []byte(piece))
	if at < 0 {
		t.Fatalf("the recording holds no %s", piece)
	}
	end := bytes.Index(stream[at:], []byte("\n\n"))
	return stream[:at+end+2]
}
