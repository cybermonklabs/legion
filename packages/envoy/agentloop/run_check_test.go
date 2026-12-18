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

// askAgainSentence is the sentence the tests' checks refuse a reply with, which the run sends the
// model as it asks for the reply again.
const askAgainSentence = "The answer names no fruit: name the fruit the note names."

// refusedAnswer is a reply of finalSchema's form that refuseEmptyAnswer refuses.
const refusedAnswer = `{"answer":""}`

// refuseEmptyAnswer is a Check of finalSchema's object: an answer that names nothing is refused,
// which is a rule the strict subset cannot state.
func refuseEmptyAnswer(value json.RawMessage) error {
	var reply struct {
		Answer string `json:"answer"`
	}
	if err := json.Unmarshal(value, &reply); err != nil {
		return err
	}
	if reply.Answer == "" {
		return errors.New(askAgainSentence)
	}
	return nil
}

// refuseEveryAnswer is a Check that refuses whatever it is given.
func refuseEveryAnswer(json.RawMessage) error { return errors.New(askAgainSentence) }

// An Anthropic reply the request's Check refuses is answered with the check's sentence as a user
// message and asked for again in the same run: the second call carries the conversation, the
// refused reply with its signed thinking as the provider returned it and the sentence after it,
// marks the history as the first call did and the sentence as its newest message, four marks in
// all, and offers no tool, being the run's last allowed call. The second reply is the value, the
// refused step carries the sentence, and the usage sums both calls.
func TestAnAnthropicReplyTheCheckRefusesIsAskedForAgain(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 20, CacheWrite: 2200},
			anthropicThinking("Weigh the note.", "sig-ask-1+/=="), anthropicText(refusedAnswer)),
		anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 5, CacheRead: 2200}, anthropicText(finalAnswer)),
	)
	f := newFixture(t, s, AnthropicMessages, 2)
	f.req.History = anthropicAnswered()
	f.req.Final, f.req.Check, f.req.AskAgain = json.RawMessage(finalSchema), refuseEmptyAnswer, 1
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || string(result.Value) != finalAnswer {
		t.Fatalf("fault %q (%s), value %s; want no fault and the second reply's %s", result.Fault, result.Detail, result.Value, finalAnswer)
	}
	if len(result.Steps) != 2 || result.Steps[0].AskedAgain != askAgainSentence || result.Steps[1].AskedAgain != "" {
		t.Fatalf("steps %+v, want the refused reply carrying the sentence and the reply after it", result.Steps)
	}
	if u := result.Usage; u.Input != 40 || u.Output != 25 || u.CacheWrite != 2200 || u.CacheRead != 2200 || !u.Metered {
		t.Errorf("usage %+v, want both calls summed", u)
	}
	got := s.requests()
	if len(got) != 2 {
		t.Fatalf("%d model calls, want 2", len(got))
	}
	// The second call's messages: the history's two exchanges (0 to 3), the question (4),
	// the refused reply (5) and the check's sentence (6).
	sent := messages(t, got[1])
	if len(sent) != 7 {
		t.Fatalf("the second call carries %d messages, want 7", len(sent))
	}
	refused := blocks(sent[5])
	if sent[5]["role"] != "assistant" || len(refused) != 2 || refused[0]["type"] != "thinking" ||
		refused[0]["signature"] != "sig-ask-1+/==" || refused[0]["thinking"] != "Weigh the note." || refused[1]["text"] != refusedAnswer {
		t.Errorf("the second call carries the refused reply as %v, want its signed thinking and its text", sent[5])
	}
	if asked := blocks(sent[6]); sent[6]["role"] != "user" || len(asked) != 1 || asked[0]["text"] != askAgainSentence {
		t.Errorf("the second call's newest message is %v, want the check's sentence", sent[6])
	}
	wantMarks := [][]int{{1, 2, 3, 4}, {1, 2, 3, 6}}
	for i, r := range got {
		body := r.decoded(t)
		if n := countKey(body, "cache_control"); n != len(wantMarks[i]) {
			t.Errorf("call %d carries %d cache marks, want %d (never above 4)", i+1, n, len(wantMarks[i]))
		}
		if marks := marked(t, r); !reflect.DeepEqual(marks, wantMarks[i]) {
			t.Errorf("call %d marks messages %v, want %v", i+1, marks, wantMarks[i])
		}
		choice, _ := body["tool_choice"].(map[string]any)
		if last := i == 1; (choice["type"] == "none") != last {
			t.Errorf("call %d's tool_choice %v; want none on the run's last allowed call only", i+1, body["tool_choice"])
		}
	}
}

// An OpenAI Responses reply the request's Check refuses is asked for again the same way: the
// second call carries the refused reply's reasoning item with its encrypted content byte for
// byte, the reply's own text, and the check's sentence as the newest input item, and each step
// reports its own call's output items.
func TestAnOpenAIResponsesReplyTheCheckRefusesIsAskedForAgain(t *testing.T) {
	t.Parallel()
	stepOne := []string{openaiReasoning("rs_a1", "gAAAAask+/one==", "Weighing the note"), openaiMessage("msg_a1", refusedAnswer)}
	stepTwo := []string{openaiMessage("msg_a2", finalAnswer)}
	s := newStandIn(t,
		openaiStream(openaiUsage{Input: 1000, CacheWrite: 900, Output: 40, Reasoning: 20}, "", stepOne...),
		openaiStream(openaiUsage{Input: 1100, Cached: 900, Output: 10}, "", stepTwo...),
	)
	f := newFixture(t, s, OpenAIResponses, 2)
	f.req.Final, f.req.Check, f.req.AskAgain = json.RawMessage(finalSchema), refuseEmptyAnswer, 1
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || string(result.Value) != finalAnswer {
		t.Fatalf("fault %q (%s), value %s; want no fault and the second reply's %s", result.Fault, result.Detail, result.Value, finalAnswer)
	}
	if len(result.Steps) != 2 || result.Steps[0].AskedAgain != askAgainSentence || result.Steps[1].AskedAgain != "" {
		t.Fatalf("steps %+v, want the refused reply carrying the sentence and the reply after it", result.Steps)
	}
	for i, want := range [][]string{stepOne, stepTwo} {
		var native []string
		for _, item := range result.Steps[i].Native {
			native = append(native, string(item))
		}
		if !reflect.DeepEqual(native, want) {
			t.Errorf("step %d's output items\n%v\nwant them as the API sent them\n%v", i+1, native, want)
		}
	}
	if u, steps := result.Usage, SumUsage(result.Steps[0].Usage, result.Steps[1].Usage); u != steps || u.Output != 50 || u.Reasoning != 20 || !u.Metered {
		t.Errorf("usage %+v, want both calls summed: %+v", u, steps)
	}
	got := s.requests()
	if len(got) != 2 {
		t.Fatalf("%d model calls, want 2", len(got))
	}
	if !bytes.Contains(got[1].body, []byte(`"encrypted_content":"gAAAAask+/one=="`)) {
		t.Error("the second call does not carry the refused reply's reasoning byte for byte")
	}
	if !bytes.Contains(got[1].body, []byte(quote(refusedAnswer))) {
		t.Error("the second call does not carry the refused reply's text")
	}
	items := inputItems(t, got[1])
	newest := items[len(items)-1]
	content, _ := newest["content"].([]any)
	if newest["role"] != "user" || len(content) != 1 || content[0].(map[string]any)["text"] != askAgainSentence {
		t.Errorf("the second call's newest input item is %v, want the check's sentence", newest)
	}
	for i, r := range got {
		if last := i == 1; (r.decoded(t)["tool_choice"] == "none") != last {
			t.Errorf("call %d's tool_choice %v; want none on the run's last allowed call only", i+1, r.decoded(t)["tool_choice"])
		}
	}
}

// The calls a run makes before and after it asks again are one run's: the tool calls are numbered
// on from the request's first index across the ask, the ask's tool results and the sentence ride
// in the order they were made, and only the last of the run's allowed calls, made after the ask,
// offers no tool.
func TestAnAskAgainNumbersToolCallsOnAndOffersNoToolBeforeTheRunsLastCall(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Output: 1}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(refusedAnswer)),
		anthropicStream("tool_use", anthropicUsage{Output: 1}, anthropicToolUse("toolu_2", toolName, map[string]any{"path": "other.txt"})),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(finalAnswer)),
	)
	f := newFixture(t, s, AnthropicMessages, 4)
	f.req.FirstToolIndex = 2
	f.req.Final, f.req.Check, f.req.AskAgain = json.RawMessage(finalSchema), refuseEmptyAnswer, 1
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || string(result.Value) != finalAnswer || len(result.Steps) != 4 || result.Steps[1].AskedAgain != askAgainSentence {
		t.Fatalf("result %+v, want the answer after four calls, the second asked again", result)
	}
	want := []seen{{3, "toolu_1", `{"path":"note.txt"}`}, {4, "toolu_2", `{"path":"other.txt"}`}}
	if calls := madeSeen(f.tool.made()); !reflect.DeepEqual(calls, want) {
		t.Errorf("the tool was given %+v, want %+v", calls, want)
	}
	got := s.requests()
	if len(got) != 4 {
		t.Fatalf("%d model calls, want 4", len(got))
	}
	// The last call's messages: the question (0), the first tool call and its result (1, 2),
	// the refused reply and the sentence (3, 4), the second tool call and its result (5, 6),
	// the newest of which alone is marked.
	var roles []string
	for _, m := range messages(t, got[3]) {
		roles = append(roles, m["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,user,assistant,user,assistant,user" {
		t.Errorf("the last call's roles %v", roles)
	}
	if asked := blocks(messages(t, got[3])[4]); asked[0]["text"] != askAgainSentence {
		t.Errorf("the last call carries %v where the sentence was sent", asked)
	}
	for i, r := range got {
		body := r.decoded(t)
		if marks := marked(t, r); len(marks) != 1 || marks[0] != len(messages(t, r))-1 {
			t.Errorf("call %d marks messages %v, want its newest alone", i+1, marks)
		}
		choice, _ := body["tool_choice"].(map[string]any)
		if last := i == 3; (choice["type"] == "none") != last {
			t.Errorf("call %d's tool_choice %v; want none on the run's last allowed call only", i+1, body["tool_choice"])
		}
	}
}

// A check that refuses the reply it is given again is asked again no more than the request's
// AskAgain: the run returns the last reply as its value, with no fault, and leaves refusing it to
// the caller, though the call bound would allow another call.
func TestACheckRefusingPastAskAgainReturnsTheLastReply(t *testing.T) {
	t.Parallel()
	const pear = `{"answer":"pear"}`
	s := newStandIn(t,
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(refusedAnswer)),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(pear)),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(finalAnswer)),
	)
	f := newFixture(t, s, AnthropicMessages, 3)
	f.req.Final, f.req.Check, f.req.AskAgain = json.RawMessage(finalSchema), refuseEveryAnswer, 1
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || string(result.Value) != pear {
		t.Fatalf("fault %q (%s), value %s; want no fault and the last reply's %s", result.Fault, result.Detail, result.Value, pear)
	}
	if len(result.Steps) != 2 || result.Steps[0].AskedAgain != askAgainSentence || result.Steps[1].AskedAgain != "" {
		t.Errorf("steps %+v, want the one ask and the reply to it", result.Steps)
	}
	if n := len(s.requests()); n != 2 {
		t.Errorf("%d model calls, want 2: one ask and the one ask again", n)
	}
}

// A refused reply on the run's last allowed call is not asked for again: Bounds.Calls counts the
// tool call before it, no further call is made, and the run returns the reply as its value with
// no fault.
func TestACheckWithNoModelCallLeftReturnsTheLastReply(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Output: 1}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(refusedAnswer)),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText(finalAnswer)),
	)
	f := newFixture(t, s, AnthropicMessages, 2)
	f.req.Final, f.req.Check, f.req.AskAgain = json.RawMessage(finalSchema), refuseEveryAnswer, 1
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || string(result.Value) != refusedAnswer {
		t.Fatalf("fault %q (%s), value %s; want no fault and the refused reply's %s", result.Fault, result.Detail, result.Value, refusedAnswer)
	}
	if len(result.Steps) != 2 || result.Steps[1].AskedAgain != "" {
		t.Errorf("steps %+v, want the two calls the bound allows, neither asked again", result.Steps)
	}
	if n := len(s.requests()); n != 2 {
		t.Errorf("%d model calls, want the 2 the bound allows", n)
	}
}

// A CallOneOf refusal names the tools the call answering it must call one of: on Chat
// Completions that call sends tool_choice naming the one, with every tool still offered, or
// offers several of the ones the request offers alone, with tool_choice "required"; the call
// before it and the call after it, in the same ask, offer every tool with tool_choice auto, as a
// refusal naming no tool the request offers leaves every call; and the run's last call still
// offers none.
func TestACheckRefusalNamingToolsRequiresOneOfThemOnTheCallAnsweringIt(t *testing.T) {
	t.Parallel()
	const other = "write"
	// readCall is a Chat Completions reply that calls the read tool, so the ask goes on to a call
	// after it.
	readCall := func() reply {
		var w sseWriter
		w.event("chunk", chatChunk(chatDelta(map[string]any{"role": "assistant", "content": ""}, nil), nil))
		w.event("chunk", chatChunk(chatDelta(map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": toolName, "arguments": `{"path":"note.txt"}`},
		}}}, nil), nil))
		w.event("chunk", chatChunk(chatDelta(map[string]any{}, "tool_calls"), nil))
		w.event("chunk", chatChunk([]any{}, chatUsage{Prompt: 1, Completion: 1}.object()))
		fmt.Fprint(&w, "data: [DONE]\n\n")
		return reply{body: w.Bytes()}
	}
	every := []string{"list", toolName, other}
	for _, c := range []struct {
		name  string
		tools []string
		calls int
		// choice is the answering call's tool_choice, and offered its tools.
		choice  any
		offered []string
	}{
		{name: "one tool", tools: []string{toolName}, calls: 4,
			choice: map[string]any{"type": "function", "function": map[string]any{"name": toolName}}, offered: every},
		{name: "two tools", tools: []string{other, toolName, other}, calls: 4, choice: "required", offered: []string{toolName, other}},
		{name: "a tool the request does not offer", tools: []string{"delete"}, calls: 4, choice: "auto", offered: every},
		{name: "the run's last call", tools: []string{toolName}, calls: 2, choice: "none", offered: every},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			replies := []reply{chatStream("stop", chatUsage{Prompt: 1, Completion: 1}, refusedAnswer)}
			if c.calls > 2 {
				replies = append(replies, readCall())
			}
			replies = append(replies, chatStream("stop", chatUsage{Prompt: 1, Completion: 1}, finalAnswer))
			s := newStandIn(t, replies...)
			f := newFixture(t, s, OpenAIChat, c.calls)
			for _, name := range []string{other, "list"} {
				f.req.Tools = append(f.req.Tools, Tool{
					Name: name, Description: "Touch a file.",
					Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
					Run:    func(context.Context, ToolCall) (string, bool) { return "done", false },
				})
			}
			refused := false
			f.req.Final, f.req.AskAgain = json.RawMessage(finalSchema), 1
			f.req.Check = func(json.RawMessage) error {
				if refused {
					return nil
				}
				refused = true
				return CallOneOf{Sentence: askAgainSentence, Tools: c.tools}
			}
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != "" || string(result.Value) != finalAnswer || len(result.Steps) != len(replies) || result.Steps[0].AskedAgain != askAgainSentence {
				t.Fatalf("result %+v, want the answer of the last call, the first asked again with the sentence", result)
			}
			got := s.requests()
			if len(got) != len(replies) {
				t.Fatalf("%d model calls, want %d", len(got), len(replies))
			}
			names := func(body map[string]any) []string {
				var out []string
				tools, _ := body["tools"].([]any)
				for _, tool := range tools {
					function, _ := tool.(map[string]any)["function"].(map[string]any)
					name, _ := function["name"].(string)
					out = append(out, name)
				}
				// The SDK writes a call's tools sorted by name.
				slices.Sort(out)
				return out
			}
			for i, r := range got {
				body := r.decoded(t)
				offered, choice := every, any("auto")
				if i == 1 {
					offered, choice = c.offered, c.choice
				}
				if tools := names(body); !reflect.DeepEqual(tools, offered) {
					t.Errorf("call %d offered %v, want %v", i+1, tools, offered)
				}
				if !reflect.DeepEqual(body["tool_choice"], choice) {
					t.Errorf("call %d's tool_choice %#v, want %#v", i+1, body["tool_choice"], choice)
				}
			}
		})
	}
}

// A model that answers a forced tool choice with a 400 (Claude Opus 5.5 among them) is not sent
// one: the call answering a CallOneOf offers the named tool alone with tool_choice auto, a reply
// of it that calls no such tool is asked again with the same sentence before the check reads it,
// and the run goes on to the call that calls it and the answer after. The control is a model
// that takes a forced choice, sent one by the same stand-in, which answers it with the 400.
func TestACallOneOfOnAModelThatRefusesForcedToolUseIsAskedWithAnAutoChoice(t *testing.T) {
	t.Parallel()
	answer := func(text string) reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText(text))
	}
	for _, c := range []struct {
		model  string
		forced bool
	}{
		{model: "claude-opus-5-5"},
		{model: "claude-opus-4-8", forced: true},
	} {
		t.Run(c.model, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t,
				answer(refusedAnswer),
				answer(refusedAnswer),
				anthropicStream("tool_use", anthropicUsage{Input: 1, Output: 1}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
				answer(finalAnswer),
			).refusingForcedToolUse()
			f := newFixture(t, s, AnthropicMessages, 5)
			f.req.Model.ID = c.model
			f.req.Tools = append(f.req.Tools, Tool{
				Name: "write", Description: "Write a file.",
				Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
				Run:    func(context.Context, ToolCall) (string, bool) { return "done", false },
			})
			checked := 0
			f.req.Final, f.req.AskAgain = json.RawMessage(finalSchema), 3
			f.req.Check = func(value json.RawMessage) error {
				checked++
				if string(value) == refusedAnswer {
					return CallOneOf{Sentence: askAgainSentence, Tools: []string{toolName}}
				}
				return nil
			}
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			got := s.requests()
			if c.forced {
				if result.Fault != FaultProviderError || result.Status != http.StatusBadRequest || len(got) != 2 {
					t.Fatalf("result %+v after %d calls, want the stand-in's 400 to the forced choice on the second call", result, len(got))
				}
				return
			}
			if result.Fault != "" || string(result.Value) != finalAnswer || len(result.Steps) != 4 {
				t.Fatalf("result %+v, want the answer of the fourth call: %s", result, result.Detail)
			}
			if result.Steps[0].AskedAgain != askAgainSentence || result.Steps[1].AskedAgain != askAgainSentence {
				t.Errorf("asked again %q and %q, want the CallOneOf's sentence after each of the first two replies", result.Steps[0].AskedAgain, result.Steps[1].AskedAgain)
			}
			if checked != 2 {
				t.Errorf("the check read %d replies, want 2: the first and the answer, not the reply that called no tool", checked)
			}
			for i, r := range got {
				body := r.decoded(t)
				choice, _ := body["tool_choice"].(map[string]any)
				tools, _ := body["tools"].([]any)
				want, offered := "auto", 2
				if i == 1 || i == 2 {
					offered = 1
				}
				if choice["type"] != want || len(tools) != offered {
					t.Errorf("call %d's tool_choice %v with %d tools, want %s with %d", i+1, choice, len(tools), want, offered)
				}
			}
		})
	}
}
