package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// changeTools are the tools every call here offers, in this order.
var changeTools = []ToolSpec{
	{Name: "bash", Description: "Run a command.", Schema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"],"additionalProperties":false}`)},
	{Name: "read", Description: "Read a file.", Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`)},
	{Name: "write", Description: "Write a file.", Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`)},
}

var everyTool = []string{"bash", "read", "write"}

// changeRequest is a Call of kind against s that offers changeTools, on model where it is not
// empty, with Model.ToolChanges as feature says.
func changeRequest(t *testing.T, s *standIn, kind Kind, model string, feature bool) CallRequest {
	t.Helper()
	req := callRequest(t, s, kind)
	if model != "" {
		req.Model.ID = model
	}
	req.Model.ToolChanges = feature
	req.Tools = slices.Clone(changeTools)
	return req
}

func userSays(texts ...string) Message {
	m := Message{Role: User}
	for _, text := range texts {
		m.Blocks = append(m.Blocks, Block{Kind: TextBlock, Text: text})
	}
	return m
}

func modelSays(text string) Message {
	return Message{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: text}}}
}

func modelCalls(id, name string) Message {
	return Message{Role: Assistant, Blocks: []Block{
		{Kind: TextBlock, Text: "I will read it."},
		{Kind: ToolCallBlock, ToolCallID: id, Name: name, Input: json.RawMessage(`{"path":"note.txt"}`)},
	}}
}

func resultOf(id, name, text string) Message {
	return Message{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: id, Name: name, Text: text}}}
}

// conversation is a history of four messages, a question, a call of read, its result and an
// answer, and an input of one, the next question.
func conversation() (history, input []Message) {
	return []Message{userSays("Read the note."), modelCalls("toolu_1", "read"), resultOf("toolu_1", "read", "plum"), modelSays("It says plum.")},
		[]Message{userSays("Now stop.")}
}

// answerText is a reply of kind that is prose alone.
func answerText(kind Kind) reply {
	switch kind {
	case OpenAIResponses:
		return openaiStream(openaiUsage{Input: 5, Output: 2}, "", openaiMessage("msg_1", "Done."))
	case OpenAIChat:
		return chatStream("stop", chatUsage{Prompt: 5, Completion: 2}, "Done.")
	}
	return anthropicStream("end_turn", anthropicUsage{Input: 5, Output: 2}, anthropicText("Done."))
}

// answerCall is a reply of kind that calls the tool name.
func answerCall(kind Kind, name string) reply {
	switch kind {
	case OpenAIResponses:
		return openaiStream(openaiUsage{Input: 5, Output: 2}, "", openaiToolCall("fc_1", "call_1", name, map[string]any{"path": "note.txt"}))
	case OpenAIChat:
		var w sseWriter
		w.event("chunk", chatChunk(chatDelta(map[string]any{"role": "assistant", "content": ""}, nil), nil))
		w.event("chunk", chatChunk(chatDelta(map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": name, "arguments": `{"path":"note.txt"}`},
		}}}, nil), nil))
		w.event("chunk", chatChunk(chatDelta(map[string]any{}, "tool_calls"), nil))
		w.event("chunk", chatChunk([]any{}, chatUsage{Prompt: 5, Completion: 2}.object()))
		w.WriteString("data: [DONE]\n\n")
		return reply{body: w.Bytes()}
	}
	return anthropicStream("tool_use", anthropicUsage{Input: 5, Output: 2}, anthropicToolUse("toolu_9", name, map[string]any{"path": "note.txt"}))
}

// againstBaseline makes req's call with no tool changes and the default tool choice, the
// baseline, then req's own call, on the stand-in req calls, and returns what req's own call did.
func againstBaseline(t *testing.T, req CallRequest) (CallResult, error) {
	t.Helper()
	base := req
	base.ToolChanges, base.ToolChoice = nil, ToolChoice{}
	if result, err := Call(context.Background(), base); err != nil || result.Fault != "" {
		t.Fatalf("the call with no tool changes answered %+v, %v", result, err)
	}
	return Call(context.Background(), req)
}

// bodiesOf is the baseline's request and the changed call's, the two s got, after checking that
// their tools arrays are the same bytes.
func bodiesOf(t *testing.T, s *standIn) (base, changed recorded) {
	t.Helper()
	got := s.requests()
	if len(got) != 2 {
		t.Fatalf("the endpoint got %d requests, want the baseline's and the changed call's", len(got))
	}
	if b, c := memberBytes(t, got[0].body, "tools"), memberBytes(t, got[1].body, "tools"); len(b) == 0 || !bytes.Equal(b, c) {
		t.Errorf("the tools array changed:\n%s\nwant the baseline's byte for byte\n%s", c, b)
	}
	return got[0], got[1]
}

// onlyBaseline fails t unless s got the baseline's request alone, and names a tools array that a
// second request changed.
func onlyBaseline(t *testing.T, s *standIn) {
	t.Helper()
	if n := len(s.attempts()); n != 1 {
		t.Errorf("the endpoint got %d requests, want the baseline's alone", n)
		if n == 2 {
			bodiesOf(t, s)
		}
	}
}

// bodyParts is a request body's members, each as its bytes stand, apart from its messages, and
// its messages, each as its bytes stand, apart from its system messages.
func bodyParts(t *testing.T, body []byte) (map[string]string, []string) {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		t.Fatalf("the request body is no JSON object: %v\n%s", err, body)
	}
	out := make(map[string]string, len(members))
	for name, value := range members {
		out[name] = string(value)
	}
	var list []json.RawMessage
	if err := json.Unmarshal(members["messages"], &list); members["messages"] != nil && err != nil {
		t.Fatalf("the request's messages are no array: %v", err)
	}
	delete(out, "messages")
	var messages []string
	for _, m := range list {
		var role struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(m, &role) == nil && role.Role != "system" {
			messages = append(messages, string(m))
		}
	}
	return out, messages
}

// sameBody fails t unless changed is base byte for byte, member by member and message by message,
// apart from its system messages and the members apart names.
func sameBody(t *testing.T, base, changed []byte, apart ...string) {
	t.Helper()
	baseMembers, baseMessages := bodyParts(t, base)
	members, messages := bodyParts(t, changed)
	for _, name := range apart {
		delete(baseMembers, name)
		delete(members, name)
	}
	if !reflect.DeepEqual(members, baseMembers) {
		t.Errorf("the body's members are\n%v\nwant the baseline's\n%v", members, baseMembers)
	}
	if !slices.Equal(messages, baseMessages) {
		t.Errorf("the body's messages are\n%v\nwant the baseline's\n%v", messages, baseMessages)
	}
}

// systemsIn is each system message of a Messages API body, by its index among the messages, as
// its blocks, each "<type> <tool name>". A block that references no declared tool, or that carries
// a cache mark, fails t.
func systemsIn(t *testing.T, body []byte) map[int][]string {
	t.Helper()
	var request struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("the request body is no Messages API body: %v\n%s", err, body)
	}
	systems := map[int][]string{}
	for i, m := range request.Messages {
		if m.Role != "system" {
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Tool struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"tool"`
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			t.Fatalf("system message %d's content is no array of blocks: %v\n%s", i, err, m.Content)
		}
		for _, b := range blocks {
			if b.Tool.Type != "tool_reference" || b.CacheControl != nil {
				t.Errorf("system message %d holds the block %s", i, m.Content)
			}
			systems[i] = append(systems[i], b.Type+" "+b.Tool.Name)
		}
	}
	return systems
}

// betas are the anthropic-beta values a request carried.
func betas(h http.Header) []string {
	var all []string
	for _, value := range h.Values("anthropic-beta") {
		all = append(all, strings.Split(value, ",")...)
	}
	return all
}

var anthropicKinds = []Kind{AnthropicMessages, AzureAnthropic}

// On a model with tool changes, a withdrawal of every tool after the newest message is a system
// message right after it, with a tool_removal block for each tool in the order the call offers
// them, under the inline-tools beta; the body is the baseline's but for that message, and holds no
// sentinel.
func TestToolChangeAnthropic(t *testing.T) {
	t.Parallel()
	for _, kind := range anthropicKinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, answerText(kind), answerText(kind))
			req := changeRequest(t, s, kind, "claude-opus-5-5", true)
			req.History, req.Input = conversation()
			req.ToolChanges = []ToolChange{{After: 4, Allowed: []string{}}}
			if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
				t.Fatalf("Call answered %+v, %v", result, err)
			}
			base, changed := bodiesOf(t, s)
			want := map[int][]string{5: {"tool_removal bash", "tool_removal read", "tool_removal write"}}
			if got := systemsIn(t, changed.body); !reflect.DeepEqual(got, want) {
				t.Errorf("the system messages are %v, want %v:\n%s", got, want, changed.body)
			}
			if !slices.Contains(betas(changed.header), InlineToolsBeta) {
				t.Errorf("the request's anthropic-beta is %q, want it to hold %s", changed.header.Values("anthropic-beta"), InlineToolsBeta)
			}
			if slices.Contains(betas(base.header), InlineToolsBeta) {
				t.Errorf("the baseline's anthropic-beta holds %s", InlineToolsBeta)
			}
			if bytes.Contains(changed.body, []byte("agentloop:")) {
				t.Errorf("the body holds a sentinel:\n%s", changed.body)
			}
			sameBody(t, base.body, changed.body)
		})
	}
}

// A change that allows a tool an earlier change withdrew offers it again with a tool_addition
// block, and withdraws only what no earlier change withdrew; a change that keeps every tool offers
// again all that is withdrawn. A change after a user message that the SDK merges with the one
// before it, and one after tool results, go right after that user turn.
func TestToolChangeAnthropicReAdd(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, answerText(AnthropicMessages), answerText(AnthropicMessages))
	req := changeRequest(t, s, AnthropicMessages, "claude-opus-5-5", true)
	req.History = []Message{userSays("Start."), userSays("Read the note."), modelCalls("toolu_1", "read"), resultOf("toolu_1", "read", "plum"), modelSays("It says plum.")}
	req.Input = []Message{userSays("Now write it down.")}
	req.ToolChanges = []ToolChange{{After: 1, Allowed: []string{"read"}}, {After: 3, Allowed: []string{"read", "write"}}, {After: 5, Allowed: everyTool}}
	if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
		t.Fatalf("Call answered %+v, %v", result, err)
	}
	base, changed := bodiesOf(t, s)
	want := map[int][]string{
		1: {"tool_removal bash", "tool_removal write"},
		4: {"tool_addition write"},
		7: {"tool_addition bash"},
	}
	if got := systemsIn(t, changed.body); !reflect.DeepEqual(got, want) {
		t.Errorf("the system messages are %v, want %v:\n%s", got, want, changed.body)
	}
	sameBody(t, base.body, changed.body)
}

// A change that keeps every tool is no withdrawal, on every kind with and without the feature:
// alone it changes nothing of the body, and after a withdrawal of every tool it ends it, which on
// Anthropic with the feature is a system message offering every tool again, and elsewhere the
// request's own tool choice.
func TestToolChangeKeepsEveryTool(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIResponses, OpenAIChat} {
		for _, feature := range []bool{false, true} {
			for _, c := range []struct {
				name    string
				changes []ToolChange
				systems map[int][]string
			}{
				{name: "alone", changes: []ToolChange{{After: 2, Allowed: everyTool}}, systems: map[int][]string{}},
				{name: "after a withdrawal", changes: []ToolChange{{After: 0, Allowed: nil}, {After: 2, Allowed: everyTool}},
					systems: map[int][]string{
						1: {"tool_removal bash", "tool_removal read", "tool_removal write"},
						4: {"tool_addition bash", "tool_addition read", "tool_addition write"},
					}},
			} {
				t.Run(fmt.Sprintf("%s/tool changes %t/%s", kind, feature, c.name), func(t *testing.T) {
					t.Parallel()
					s := newStandIn(t, answerText(kind), answerText(kind))
					req := changeRequest(t, s, kind, "", feature)
					req.History, req.Input = []Message{userSays("Read the note."), modelSays("It says plum.")}, []Message{userSays("Now stop.")}
					req.ToolChanges = c.changes
					if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
						t.Fatalf("Call answered %+v, %v", result, err)
					}
					base, changed := bodiesOf(t, s)
					sameBody(t, base.body, changed.body)
					if !anthropicKind(kind) {
						return
					}
					want := map[int][]string{}
					if feature {
						want = c.systems
					}
					if got := systemsIn(t, changed.body); !reflect.DeepEqual(got, want) {
						t.Errorf("the system messages are %v, want %v", got, want)
					}
				})
			}
		}
	}
}

// The sentinel of a withdrawal after the newest message, which takes the call's newest cache
// mark, leaves that mark where the call with no change has it: on the last block of the user
// message before the system message, and on no block of the system message.
func TestToolChangeCacheMark(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, answerText(AnthropicMessages), answerText(AnthropicMessages))
	req := changeRequest(t, s, AnthropicMessages, "claude-haiku-5-5", true)
	req.Input = []Message{userSays("Read the note.", "Then stop.")}
	req.ToolChanges = []ToolChange{{After: 0, Allowed: []string{"read"}}}
	if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
		t.Fatalf("Call answered %+v, %v", result, err)
	}
	base, changed := bodiesOf(t, s)
	var request struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				CacheControl json.RawMessage `json:"cache_control"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(changed.body, &request); err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 2 || request.Messages[1].Role != "system" {
		t.Fatalf("the messages are %s, want the question and the system message", changed.body)
	}
	marks := func(m int) (marked []int) {
		for i, block := range request.Messages[m].Content {
			if block.CacheControl != nil {
				marked = append(marked, i)
			}
		}
		return marked
	}
	if got := marks(0); !slices.Equal(got, []int{1}) {
		t.Errorf("the question's blocks %v carry the cache mark, want its last block alone:\n%s", got, changed.body)
	}
	if got := marks(1); len(got) != 0 {
		t.Errorf("the system message's blocks %v carry a cache mark", got)
	}
	sameBody(t, base.body, changed.body)
}

// Anthropic takes a system message that changes tools only right after a user turn and before an
// assistant turn or the end of the messages: a change after an assistant message, or after a user
// message another user message follows, is an error naming the rule, and no request is made.
func TestToolChangePlacement(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		history, input []Message
		after          int
	}{
		{name: "after an assistant message", history: []Message{userSays("Read the note."), modelSays("It says plum.")}, input: []Message{userSays("Now stop.")}, after: 1},
		{name: "before a user message", history: []Message{userSays("Read the note.")}, input: []Message{userSays("Now stop.")}, after: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t)
			req := changeRequest(t, s, AnthropicMessages, "claude-opus-5-5", true)
			req.History, req.Input = c.history, c.input
			req.ToolChanges = []ToolChange{{After: c.after, Allowed: []string{}}}
			_, err := Call(context.Background(), req)
			if err == nil || !strings.Contains(err.Error(), "must directly follow a user message") {
				t.Errorf("Call returned %v, want an error naming the placement rule", err)
			}
			if n := len(s.attempts()); n != 0 {
				t.Errorf("the endpoint got %d requests, want none", n)
			}
		})
	}
}

// On OpenAI with the feature a limit is the body's tool_choice alone, in each kind's shape: none
// for no tool, else the allowed tools, which the model must call one of where the call's own
// choice requires a tool call. The input gains no message.
func TestToolChangeOpenAI(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		kind    Kind
		allowed []string
		choice  ToolChoice
		want    string
	}{
		{name: "no tool", kind: OpenAIResponses, allowed: []string{}, want: `"none"`},
		{name: "read", kind: OpenAIResponses, allowed: []string{"read"},
			want: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"read"}]}`},
		{name: "read, required", kind: OpenAIResponses, allowed: []string{"read", "write"}, choice: ToolChoice{Type: ToolChoiceRequired},
			want: `{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"read"},{"type":"function","name":"write"}]}`},
		{name: "no tool", kind: OpenAIChat, allowed: []string{}, want: `"none"`},
		{name: "read", kind: OpenAIChat, allowed: []string{"read"},
			want: `{"type":"allowed_tools","allowed_tools":{"mode":"auto","tools":[{"type":"function","function":{"name":"read"}}]}}`},
	} {
		t.Run(string(c.kind)+"/"+c.name, func(t *testing.T) {
			t.Parallel()
			answer := answerText(c.kind)
			if c.choice.Type == ToolChoiceRequired {
				answer = answerCall(c.kind, "read")
			}
			s := newStandIn(t, answerText(c.kind), answer)
			req := changeRequest(t, s, c.kind, "", true)
			req.History, req.Input = []Message{userSays("Read the note."), modelSays("It says plum.")}, []Message{userSays("Now stop.")}
			req.ToolChoice, req.ToolChanges = c.choice, []ToolChange{{After: 2, Allowed: c.allowed}}
			if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
				t.Fatalf("Call answered %+v, %v", result, err)
			}
			base, changed := bodiesOf(t, s)
			if got := memberBytes(t, changed.body, "tool_choice"); !sameJSON(t, got, []byte(c.want)) {
				t.Errorf("tool_choice %s, want %s", got, c.want)
			}
			sameBody(t, base.body, changed.body, "tool_choice")
		})
	}
}

// On a model with neither feature only the tool choice changes: none for no tool kept, the forced
// choice of the one tool kept while no assistant message follows the change, and none once one
// does. Two tools kept, or one on a model that refuses a forced choice, are
// ErrToolChangeUnsupported naming the model and its kind, before any request.
func TestToolChangeFallback(t *testing.T) {
	t.Parallel()
	none := map[Kind]string{AnthropicMessages: `{"type":"none"}`, AzureAnthropic: `{"type":"none"}`, OpenAIResponses: `"none"`, OpenAIChat: `"none"`}
	forced := map[Kind]string{
		AnthropicMessages: `{"type":"tool","name":"read"}`, AzureAnthropic: `{"type":"tool","name":"read"}`,
		OpenAIResponses: `{"type":"function","name":"read"}`, OpenAIChat: `{"type":"function","function":{"name":"read"}}`,
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIResponses, OpenAIChat} {
		for _, c := range []struct {
			name   string
			model  string
			change ToolChange
			// want is the body's tool_choice, empty for ErrToolChangeUnsupported.
			want string
		}{
			{name: "no tool", change: ToolChange{After: 2, Allowed: []string{}}, want: none[kind]},
			{name: "one tool", change: ToolChange{After: 2, Allowed: []string{"read"}}, want: forced[kind]},
			{name: "one tool, answered", change: ToolChange{After: 0, Allowed: []string{"read"}}, want: none[kind]},
			{name: "two tools", change: ToolChange{After: 2, Allowed: []string{"read", "write"}}},
			{name: "one tool on a model that refuses a forced choice", model: "claude-opus-5-5", change: ToolChange{After: 2, Allowed: []string{"read"}}},
		} {
			if c.model != "" && !anthropicKind(kind) {
				continue
			}
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				answer := answerText(kind)
				if c.want == forced[kind] {
					answer = answerCall(kind, "read")
				}
				s := newStandIn(t, answerText(kind), answer)
				req := changeRequest(t, s, kind, c.model, false)
				req.History, req.Input = []Message{userSays("Read the note."), modelSays("It says plum.")}, []Message{userSays("Now stop.")}
				req.ToolChanges = []ToolChange{c.change}
				result, err := againstBaseline(t, req)
				if c.want == "" {
					if !errors.Is(err, ErrToolChangeUnsupported) || !strings.Contains(err.Error(), "model "+req.Model.ID+" ("+string(kind)+")") {
						t.Errorf("Call returned %v, want ErrToolChangeUnsupported naming model %s and %s", err, req.Model.ID, kind)
					}
					onlyBaseline(t, s)
					return
				}
				if err != nil || result.Fault != "" {
					t.Fatalf("Call answered %+v, %v", result, err)
				}
				base, changed := bodiesOf(t, s)
				if got := memberBytes(t, changed.body, "tool_choice"); !sameJSON(t, got, []byte(c.want)) {
					t.Errorf("tool_choice %s, want %s", got, c.want)
				}
				sameBody(t, base.body, changed.body, "tool_choice")
			})
		}
	}
}

// A model that answers a forced tool choice with a 400 is sent a forced ToolChoiceTool as the
// default choice with every other tool withdrawn after the newest message, every tool still
// offered; without the feature it is ErrToolChangeUnsupported before any request.
func TestForcedChoiceOnRefusingModel(t *testing.T) {
	t.Parallel()
	for _, kind := range anthropicKinds {
		t.Run(string(kind)+"/tool changes", func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, answerText(kind), answerCall(kind, "read")).refusingForcedToolUse()
			req := changeRequest(t, s, kind, "claude-opus-5-5", true)
			req.History, req.Input = []Message{userSays("Read the note."), modelSays("It says plum.")}, []Message{userSays("Read it again.")}
			req.ToolChoice = ToolChoice{Type: ToolChoiceTool, Name: "read"}
			if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
				t.Fatalf("Call answered %+v, %v", result, err)
			}
			base, changed := bodiesOf(t, s)
			want := map[int][]string{3: {"tool_removal bash", "tool_removal write"}}
			if got := systemsIn(t, changed.body); !reflect.DeepEqual(got, want) {
				t.Errorf("the system messages are %v, want %v:\n%s", got, want, changed.body)
			}
			if got := memberBytes(t, changed.body, "tool_choice"); !sameJSON(t, got, []byte(`{"type":"auto"}`)) {
				t.Errorf("tool_choice %s, want the default", got)
			}
			sameBody(t, base.body, changed.body)
		})
		t.Run(string(kind)+"/no tool changes", func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, answerText(kind)).refusingForcedToolUse()
			req := changeRequest(t, s, kind, "claude-opus-5-5", false)
			req.ToolChoice = ToolChoice{Type: ToolChoiceTool, Name: "read"}
			if _, err := againstBaseline(t, req); !errors.Is(err, ErrToolChangeUnsupported) {
				t.Errorf("Call returned %v, want ErrToolChangeUnsupported", err)
			}
			onlyBaseline(t, s)
		})
	}
}

// A call whose tool changes do not fit its tools or its messages is refused before any request:
// a tool it does not offer, a change after a message it does not hold, changes out of order, a
// forced choice of a tool its newest change withdrew, and a required tool call with none kept. A
// forced choice of the one tool kept is sent as it is, with the withdrawal of the others.
func TestToolChangeRefused(t *testing.T) {
	t.Parallel()
	talk := func(req *CallRequest) {
		req.History, req.Input = []Message{userSays("Read the note."), modelSays("It says plum.")}, []Message{userSays("Read it again.")}
	}
	for _, c := range []struct {
		name    string
		changes []ToolChange
		choice  ToolChoice
		// cause is what the error must name, so that the row cannot pass on another refusal.
		cause string
	}{
		{name: "a tool not offered", changes: []ToolChange{{After: 2, Allowed: []string{"read", "edit"}}}, cause: `allows tool "edit", which the call does not offer`},
		{name: "after the last message", changes: []ToolChange{{After: 3, Allowed: []string{}}}, cause: "follows message 3, and the call holds 3 messages"},
		{name: "before the first message", changes: []ToolChange{{After: -1, Allowed: []string{}}}, cause: "follows message -1, and the call holds 3 messages"},
		{name: "out of order", changes: []ToolChange{{After: 2, Allowed: []string{}}, {After: 0, Allowed: []string{}}}, cause: "tool change 1 follows message 0, which is not after the change before it"},
		{name: "two at one message", changes: []ToolChange{{After: 2, Allowed: []string{}}, {After: 2, Allowed: everyTool}}, cause: "tool change 1 follows message 2, which is not after the change before it"},
		{name: "a forced choice of a withdrawn tool", changes: []ToolChange{{After: 2, Allowed: []string{"read"}}}, choice: ToolChoice{Type: ToolChoiceTool, Name: "write"},
			cause: `names tool "write", and its newest tool change keeps ["read"]`},
		{name: "a forced choice among two kept", changes: []ToolChange{{After: 2, Allowed: []string{"read", "write"}}}, choice: ToolChoice{Type: ToolChoiceTool, Name: "read"},
			cause: `names tool "read", and its newest tool change keeps ["read" "write"]`},
		{name: "a required call with no tool kept", changes: []ToolChange{{After: 2, Allowed: []string{}}}, choice: ToolChoice{Type: ToolChoiceRequired},
			cause: "requires a tool call and its newest tool change keeps no tool"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t)
			req := changeRequest(t, s, AnthropicMessages, "claude-haiku-5-5", true)
			talk(&req)
			req.ToolChanges, req.ToolChoice = c.changes, c.choice
			if result, err := Call(context.Background(), req); err == nil || !strings.Contains(err.Error(), c.cause) {
				t.Errorf("Call answered %+v, %v; want an error naming %q", result, err, c.cause)
			}
			if n := len(s.attempts()); n != 0 {
				t.Errorf("the endpoint got %d requests, want none", n)
			}
		})
	}
	t.Run("a forced choice of the one tool kept", func(t *testing.T) {
		t.Parallel()
		s := newStandIn(t, answerText(AnthropicMessages), answerCall(AnthropicMessages, "read"))
		req := changeRequest(t, s, AnthropicMessages, "claude-haiku-5-5", true)
		talk(&req)
		req.ToolChanges, req.ToolChoice = []ToolChange{{After: 2, Allowed: []string{"read"}}}, ToolChoice{Type: ToolChoiceTool, Name: "read"}
		if result, err := againstBaseline(t, req); err != nil || result.Fault != "" {
			t.Fatalf("Call answered %+v, %v", result, err)
		}
		base, changed := bodiesOf(t, s)
		if got := memberBytes(t, changed.body, "tool_choice"); !sameJSON(t, got, []byte(`{"type":"tool","name":"read"}`)) {
			t.Errorf("tool_choice %s, want the forced choice of read", got)
		}
		want := map[int][]string{3: {"tool_removal bash", "tool_removal write"}}
		if got := systemsIn(t, changed.body); !reflect.DeepEqual(got, want) {
			t.Errorf("the system messages are %v, want %v", got, want)
		}
		sameBody(t, base.body, changed.body, "tool_choice")
	})
}

// The transport sends no body whose sentinels are not each where the call put them: one it did
// not place, one missing, and a text block that begins as a sentinel does fail the call, while
// the same words inside a tool result are the tool's and stay as they are.
func TestToolChangeSentinelGuard(t *testing.T) {
	t.Parallel()
	system := []byte(`{"role":"system","content":[{"type":"tool_removal","tool":{"type":"tool_reference","name":"bash"}}]}`)
	text := func(s string) string { return quote(s) }
	sentinelBlock := func(i int) string { return `{"type":"text","text":` + text(sentinel(i)) + `}` }
	toolResult := `{"type":"tool_result","tool_use_id":"toolu_1","content":` + text("grep found agentloop:tool-change: in toolchange.go") + `}`
	body := func(blocks ...string) []byte {
		return []byte(`{"model":"m","messages":[{"role":"user","content":[` + strings.Join(blocks, ",") + `]}],"tools":[]}`)
	}
	for _, c := range []struct {
		name string
		body []byte
		want string
	}{
		{name: "placed", body: body(toolResult, sentinelBlock(0)),
			want: `{"model":"m","messages":[{"role":"user","content":[` + toolResult + `]},` + string(system) + `],"tools":[]}`},
		{name: "not placed", body: body(toolResult, sentinelBlock(1))},
		{name: "two in one message", body: body(toolResult, sentinelBlock(0), sentinelBlock(0))},
		{name: "missing", body: body(toolResult)},
		{name: "not a sentinel", body: body(toolResult, sentinelBlock(0), `{"type":"text","text":`+text(sentinelPrefix+"x\x00")+`}`)},
	} {
		got, err := toolRewrite{systems: [][]byte{system}}.apply(c.body)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%s: the rewrite sent %s, want an error", c.name, got)
		case c.want != "" && (err != nil || string(got) != c.want):
			t.Errorf("%s: the rewrite gave %s, %v; want %s", c.name, got, err, c.want)
		}
	}
}
