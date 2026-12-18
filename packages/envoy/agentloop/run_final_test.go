package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// finalSchema is the form a Final reply must take, and finalAnswer one reply of that form.
const (
	finalSchema = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`
	finalAnswer = `{"answer":"plum"}`
)

// A last reply the provider cut off at the output token limit is a length fault: no value comes
// back, and the step and the usage that call spent are still reported.
func TestALastReplyCutOffIsAFault(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, anthropicStream("max_tokens", anthropicUsage{Input: 7, Output: 4000}, anthropicText(`{"answer":"pl`)))
	f := newFixture(t, s, AnthropicMessages, 1)
	f.req.Final = json.RawMessage(finalSchema)
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultLength {
		t.Errorf("fault %q, want %q: %s", result.Fault, FaultLength, result.Detail)
	}
	if result.Value != nil {
		t.Errorf("the cut-off reply gave the value %s", result.Value)
	}
	if len(result.Steps) != 1 || result.Steps[0].Finish != "length" {
		t.Errorf("steps %+v, want the one call that was made", result.Steps)
	}
	if u := result.Usage; u.Input != 7 || u.Output != 4000 || !u.Metered {
		t.Errorf("usage %+v, want the cut-off call's own", u)
	}
}

// More than one of a provider's own reasons reaches the loop as the same normalized length:
// Anthropic ends a reply that way both for the run's output token bound and for a prompt past
// the model's context window, which is no reply cut off at that bound. The detail names the
// provider's own reason, so a reader of the log can tell the two apart.
func TestALengthFaultsDetailNamesTheProvidersOwnReason(t *testing.T) {
	t.Parallel()
	for _, stopReason := range []string{"max_tokens", "model_context_window_exceeded"} {
		t.Run(stopReason, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, anthropicStream(stopReason, anthropicUsage{Input: 7, Output: 11}, anthropicText("The note says")))
			result, err := Run(context.Background(), newFixture(t, s, AnthropicMessages, 1).req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultLength {
				t.Fatalf("fault %q, want %q: %s", result.Fault, FaultLength, result.Detail)
			}
			if !strings.Contains(result.Detail, stopReason) {
				t.Errorf("the detail is %q, want the provider's own reason %q in it", result.Detail, stopReason)
			}
		})
	}
}

// A model call whose response body ends cleanly before its stop event - a proxy that ends its
// response when its upstream breaks, or a connection-close body cut at a FIN - is a stream that
// broke, not an answer: the run ends with FaultProviderError, and neither its prose nor an object
// it held is the run's answer.
func TestAStreamThatEndsBeforeItsStopEventIsAFault(t *testing.T) {
	t.Parallel()
	// upTo is the body as the provider sent it, cut cleanly where the event that holds mark
	// starts: every delta before it is there, the stop and every event after it are not.
	upTo := func(r reply, mark string) reply {
		at := bytes.Index(r.body, []byte(mark))
		start := bytes.LastIndex(r.body[:at], []byte("event: "))
		return reply{body: r.body[:start]}
	}
	for _, c := range []struct {
		name  string
		kind  Kind
		final json.RawMessage
		cut   reply
	}{
		{"anthropic free text", AnthropicMessages, nil, upTo(anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 5},
			anthropicTexts("The deploy finished and every check passed, except the", " migration, which failed.")), `"content_block_stop"`)},
		{"anthropic whole object", AnthropicMessages, json.RawMessage(proseSchema), upTo(anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 5},
			anthropicTexts(`{"prose":"The deploy `, `finished."}`)), `"content_block_stop"`)},
		{"chat free text", OpenAIChat, nil, upTo(chatStream("stop", chatUsage{Prompt: 10, Completion: 5},
			"The deploy finished and every check passed, except the", " migration, which failed."), `"finish_reason":"stop"`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, newStandIn(t, c.cut), c.kind, 1)
			f.req.Final = c.final
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			finish := ""
			if len(result.Steps) > 0 {
				finish = result.Steps[0].Finish
			}
			if result.Fault != FaultProviderError || result.Value != nil {
				t.Fatalf("fault %q (%s), step finish %q, text %q, value %s: want provider_error and no answer for a stream that ended before its stop event",
					result.Fault, result.Detail, finish, result.Text, result.Value)
			}
		})
	}
}

// No snapshot reaches OnPartial after Run returns: the run waits for the snapshots' own stream,
// so a caller that writes its terminal frame once Run returns writes it after every snapshot.
func TestNoSnapshotReachesOnPartialAfterRunReturns(t *testing.T) {
	t.Parallel()
	f := newFixture(t, newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, proseDeltas...)), OpenAIChat, 1)
	f.req.Tools, f.req.Final = nil, json.RawMessage(proseSchema)
	var told atomic.Int64
	f.req.OnPartial = func(int, json.RawMessage) error {
		time.Sleep(20 * time.Millisecond)
		told.Add(1)
		return nil
	}
	if _, err := Run(context.Background(), f.req); err != nil {
		t.Fatal(err)
	}
	atReturn := told.Load()
	time.Sleep(300 * time.Millisecond)
	if after := told.Load(); after != atReturn || atReturn == 0 {
		t.Fatalf("OnPartial was told %d snapshots by the time Run returned and %d after, want them all before it returned", atReturn, after)
	}
}

// A call that is not the run's last, cut cleanly after a whole tool_use block and before its
// message_stop, is a stream that broke too: the run ends with FaultProviderError before the tool
// runs, and the whole call after it is never made.
func TestAToolCallCutBeforeItsStopEventRunsNoTool(t *testing.T) {
	t.Parallel()
	toolCall := anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5},
		anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"}))
	cut := reply{body: toolCall.body[:bytes.Index(toolCall.body, []byte("event: message_delta"))]}
	s := newStandIn(t, cut, anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 5}, anthropicText(finalAnswer)))
	f := newFixture(t, s, AnthropicMessages, 3)
	ran := 0
	f.req.Tools[0].Run = func(context.Context, ToolCall) (string, bool) { ran++; return "plum", false }
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultProviderError || ran != 0 || len(s.requests()) != 1 {
		t.Fatalf("fault %q (%s), the tool ran %d times over %d calls: want provider_error, no tool run and one call",
			result.Fault, result.Detail, ran, len(s.requests()))
	}
}

// cutSays is what the cut reply says, and cutAnswer that reply as the provider cut it at the
// output token bound: a whole answer inside finalSchema's string, then the newline escapes a
// model running on inside its structured reply writes until the bound stops it. No other reply
// says cutSays, so a request that carries it carries the cut reply.
const cutSays = "The note says plum."

var cutAnswer = `{"answer":"` + cutSays + strings.Repeat(`\n`, 64)

// A reply the provider cut at the output token bound is made again where the request asks for
// it (Request.CallAgainWhenCut), on the run's first call and on one after a tool call, on both
// protocols the Legion daemon calls: the call made again is the cut call byte for byte, its
// cache marks and the tool call and result before it included, so it carries none of the cut
// reply, and its reply is the run's answer. Result.Steps holds every call, the cut one alone
// marked dropped and still carrying its own output items, and Result.Usage sums them all, the
// cut call's 4000 output tokens included. The control is the same replies with the field zero:
// the run sends the same requests up to the cut and ends on it with FaultLength, dropping
// nothing.
func TestACutReplyIsMadeAgainWithoutIt(t *testing.T) {
	t.Parallel()
	const cutItem, finalItem = "msg_cut", "msg_final"
	anthropicCut := func() reply {
		return anthropicStream("max_tokens", anthropicUsage{Input: 30, Output: 4000, CacheRead: 2200}, anthropicText(cutAnswer))
	}
	anthropicAnswer := func() reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 5, CacheRead: 2200}, anthropicText(finalAnswer))
	}
	openaiCut := func() reply {
		return openaiStream(openaiUsage{Input: 1000, Cached: 900, Output: 4000}, "max_output_tokens", openaiMessage(cutItem, cutAnswer))
	}
	openaiAnswer := func() reply {
		return openaiStream(openaiUsage{Input: 1000, Cached: 900, Output: 5}, "", openaiMessage(finalItem, finalAnswer))
	}
	for _, c := range []struct {
		name    string
		kind    Kind
		history func() []Message
		replies func() []reply
		// cut is the index of the cut call among the replies; the reply after it answers.
		cut int
	}{
		{name: "anthropic-messages cut on its first call", kind: AnthropicMessages, history: anthropicAnswered,
			replies: func() []reply { return []reply{anthropicCut(), anthropicAnswer()} }},
		{name: "anthropic-messages cut after a tool call", kind: AnthropicMessages, history: anthropicAnswered, cut: 1,
			replies: func() []reply {
				return []reply{
					anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 20, CacheWrite: 2200},
						anthropicThinking("Read the note.", "sig-cut-1+/=="), anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
					anthropicCut(), anthropicAnswer(),
				}
			}},
		{name: "openai-responses cut on its first call", kind: OpenAIResponses, history: openaiHistory,
			replies: func() []reply { return []reply{openaiCut(), openaiAnswer()} }},
		{name: "openai-responses cut after a tool call", kind: OpenAIResponses, history: openaiHistory, cut: 1,
			replies: func() []reply {
				return []reply{
					openaiStream(openaiUsage{Input: 1000, CacheWrite: 900, Output: 20, Reasoning: 10},
						"", openaiReasoning("rs_c1", "gAAAAcut+/one==", "Reading the note"), openaiToolCall("fc_1", "call_1", toolName, map[string]any{"path": "note.txt"})),
					openaiCut(), openaiAnswer(),
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := func(callAgain int) (Result, []recorded, *fixture) {
				t.Helper()
				replies := c.replies()
				s := newStandIn(t, replies...)
				// A call more than the replies, so the call made again is not the run's last
				// allowed one and offers the tool the cut call did.
				f := newFixture(t, s, c.kind, len(replies)+1)
				f.req.History = c.history()
				f.req.Final, f.req.CallAgainWhenCut = json.RawMessage(finalSchema), callAgain
				result, err := Run(context.Background(), f.req)
				if err != nil {
					t.Fatal(err)
				}
				return result, s.requests(), f
			}
			result, got, f := run(1)
			if result.Fault != "" || string(result.Value) != finalAnswer {
				t.Fatalf("fault %q (%s), value %s; want no fault and the reply after the cut's %s", result.Fault, result.Detail, result.Value, finalAnswer)
			}
			calls := c.cut + 2
			if len(got) != calls {
				t.Fatalf("%d model calls, want %d", len(got), calls)
			}
			if again, cut := got[c.cut+1].body, got[c.cut].body; !bytes.Equal(again, cut) {
				t.Errorf("the call made again is\n%s\nwant it byte for byte the cut call's\n%s", again, cut)
			}
			for i, r := range got {
				if bytes.Contains(r.body, []byte(cutSays)) {
					t.Errorf("call %d carries the cut reply", i+1)
				}
			}
			if len(result.Steps) != calls {
				t.Fatalf("%d steps, want every one of the %d calls", len(result.Steps), calls)
			}
			var total Usage
			for i, step := range result.Steps {
				if step.Dropped != (i == c.cut) {
					t.Errorf("step %d dropped %t, want the cut call's step dropped and no other", i+1, step.Dropped)
				}
				total = SumUsage(total, step.Usage)
			}
			if cut := result.Steps[c.cut]; cut.Finish != "length" || cut.Usage.Output != 4000 {
				t.Errorf("the cut step %+v, want its length finish and its 4000 output tokens", cut)
			}
			if result.Usage != total || !result.Usage.Metered {
				t.Errorf("usage %+v, want every call summed, the cut one's included: %+v", result.Usage, total)
			}
			if c.kind == OpenAIResponses {
				for i, want := range map[int]string{c.cut: openaiMessage(cutItem, cutAnswer), c.cut + 1: openaiMessage(finalItem, finalAnswer)} {
					if native := result.Steps[i].Native; len(native) != 1 || string(native[0]) != want {
						t.Errorf("step %d's output items %s, want its own call's %s", i+1, native, want)
					}
				}
			}
			if made := len(f.tool.made()); made != c.cut {
				t.Errorf("the tool was called %d times, want %d", made, c.cut)
			}

			plain, plainSent, _ := run(0)
			if plain.Fault != FaultLength || plain.Value != nil {
				t.Errorf("with no call again: fault %q, value %s; want %q", plain.Fault, plain.Value, FaultLength)
			}
			if len(plainSent) != c.cut+1 || len(plain.Steps) != c.cut+1 {
				t.Fatalf("with no call again: %d model calls and %d steps, want %d, ending on the cut", len(plainSent), len(plain.Steps), c.cut+1)
			}
			for i, r := range plainSent {
				if !bytes.Equal(r.body, got[i].body) {
					t.Errorf("call %d with no call again is\n%s\nwant it byte for byte the run's that calls again\n%s", i+1, r.body, got[i].body)
				}
				if plain.Steps[i].Dropped {
					t.Errorf("with no call again step %d is dropped", i+1)
				}
			}
		})
	}
}

// A cut call is made again no more than the request's CallAgainWhenCut, and only while the run
// has a model call left: a second cut, or a cut on the run's last allowed call, ends the run with
// FaultLength, every call it made reported with its usage and only a call made again dropped.
func TestACutPastCallAgainIsALengthFault(t *testing.T) {
	t.Parallel()
	cut := func() reply {
		return anthropicStream("max_tokens", anthropicUsage{Input: 30, Output: 4000}, anthropicText(cutAnswer))
	}
	answer := func() reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 5}, anthropicText(finalAnswer))
	}
	for _, c := range []struct {
		name    string
		calls   int
		replies []reply
		// dropped is, for each call the run makes, whether its step is dropped.
		dropped []bool
	}{
		{name: "cut twice", calls: 3, replies: []reply{cut(), cut(), answer()}, dropped: []bool{true, false}},
		{name: "cut on the last allowed call", calls: 1, replies: []reply{cut(), answer()}, dropped: []bool{false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.replies...)
			f := newFixture(t, s, AnthropicMessages, c.calls)
			f.req.Final, f.req.CallAgainWhenCut = json.RawMessage(finalSchema), 1
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultLength || result.Value != nil {
				t.Fatalf("fault %q (%s), value %s; want %q", result.Fault, result.Detail, result.Value, FaultLength)
			}
			if n := len(s.requests()); n != len(c.dropped) {
				t.Errorf("%d model calls, want %d", n, len(c.dropped))
			}
			if len(result.Steps) != len(c.dropped) {
				t.Fatalf("%d steps, want %d", len(result.Steps), len(c.dropped))
			}
			for i, step := range result.Steps {
				if step.Dropped != c.dropped[i] || step.Finish != "length" {
					t.Errorf("step %d dropped %t, finish %q; want dropped %t and length", i+1, step.Dropped, step.Finish, c.dropped[i])
				}
			}
			if u := result.Usage; u.Output != 4000*len(c.dropped) || !u.Metered {
				t.Errorf("usage %+v, want every cut call's 4000 output tokens", u)
			}
		})
	}
}

// The call answering a CallOneOf refusal that is cut and made again is made again still offering
// only the tool the refusal named. A forced choice the SDK holds itself (a reply with no call of
// the tool is its error), so the cut that reaches this path is a model that takes no forced choice
// answering in prose.
func TestACutCallAnsweringACallOneOfIsMadeAgainRequiringItsTool(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText(refusedAnswer)),
		anthropicStream("max_tokens", anthropicUsage{Input: 1, Output: 4000}, anthropicText(cutAnswer)),
		anthropicStream("tool_use", anthropicUsage{Input: 1, Output: 1}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText(finalAnswer)),
	)
	f := newFixture(t, s, AnthropicMessages, 5)
	f.req.Model.ID = "claude-opus-5-5"
	f.req.Tools = append(f.req.Tools, Tool{
		Name: "write", Description: "Write a file.",
		Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
		Run:    func(context.Context, ToolCall) (string, bool) { return "done", false },
	})
	f.req.Final, f.req.AskAgain, f.req.CallAgainWhenCut = json.RawMessage(finalSchema), 1, 1
	f.req.Check = func(value json.RawMessage) error {
		if string(value) == refusedAnswer {
			return CallOneOf{Sentence: askAgainSentence, Tools: []string{toolName}}
		}
		return nil
	}
	result, err := Run(context.Background(), f.req)
	if err != nil || result.Fault != "" || string(result.Value) != finalAnswer {
		t.Fatalf("result %+v, %v: want the answer of the fourth call", result, err)
	}
	got := s.requests()
	for _, call := range []int{1, 2} {
		tools, _ := got[call].decoded(t)["tools"].([]any)
		if len(tools) != 1 {
			t.Errorf("call %d offered %d tools, want only %s", call+1, len(tools), toolName)
		}
	}
}

// outOfFormSays is the sentence of prose a reply out of form writes before the Final object, as
// the one reply of 121 measured without the schema did (doc.go, "The structured reply"), and
// outOfFormAnswer that reply. No other reply or request says outOfFormSays, so a request that
// carries it carries that reply.
const outOfFormSays = "Here is my reply to the question:"

var outOfFormAnswer = outOfFormSays + " " + finalAnswer

// On the Messages API a reply out of form on a call that offers a tool, which carries no Final
// schema, is no answer and no fault while the run has a model call and time left: its step is
// dropped, as a cut call's is, and the run's next call is its last whatever number it has. That
// call offers no tool, carries the schema in Final's order and Request.LastCall, and is sent the
// messages the dropped call was sent, so none of the dropped reply, its thinking included, goes
// back to the model. Its object is the run's Value, the run has two steps, the first dropped,
// and its usage is both calls'. Each case allows four calls, so the second call is the run's last
// only because the first reply was out of form.
func TestAReplyOutOfFormOnACallWithToolsIsDroppedAndTheNextCallIsTheLast(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t,
				anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 20}, anthropicThinking("Answer at once.", "sig-out-of-form+/=="), anthropicText(outOfFormAnswer)),
				anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 5}, anthropicText(finalAnswer)),
			)
			f := newFixture(t, s, kind, 4)
			f.req.Final, f.req.LastCall = json.RawMessage(finalSchema), lastCallSentence
			result, err := Run(context.Background(), f.req)
			if err != nil || result.Fault != "" || string(result.Value) != finalAnswer {
				t.Fatalf("result %+v, %v; want no fault and the second reply's %s", result, err, finalAnswer)
			}
			if len(result.Steps) != 2 || !result.Steps[0].Dropped || result.Steps[1].Dropped {
				t.Fatalf("steps %+v, want the reply out of form dropped and the reply after it", result.Steps)
			}
			if u := result.Usage; u != SumUsage(result.Steps[0].Usage, result.Steps[1].Usage) || u.Input != 40 || u.Output != 25 || !u.Metered {
				t.Errorf("usage %+v, want both calls summed, the dropped one's included", u)
			}
			got := s.requests()
			if len(got) != 2 {
				t.Fatalf("%d model calls, want 2: the call out of form and the last", len(got))
			}
			if _, carried := valueAt(got[0].body, finalSchemaPath(kind)); carried {
				t.Error("the first call, which offers the tool, carries the schema")
			}
			last := got[1].decoded(t)
			if choice, _ := last["tool_choice"].(map[string]any); choice["type"] != "none" {
				t.Errorf("the call after the reply out of form has the tool choice %v, want none", last["tool_choice"])
			}
			if schema, carried := valueAt(got[1].body, finalSchemaPath(kind)); !carried {
				t.Error("the call after the reply out of form carries no schema")
			} else {
				holdsFinalsOrder(t, schema, json.RawMessage(finalSchema), "the last call's schema")
			}
			for _, said := range []string{outOfFormSays, "Answer at once.", "sig-out-of-form+/=="} {
				if bytes.Contains(got[1].body, []byte(said)) {
					t.Errorf("the call after the reply out of form carries %q of that reply", said)
				}
			}
			if sent, want := withoutLastCall(t, kind, last)["messages"], got[0].decoded(t)["messages"]; !reflect.DeepEqual(sent, want) {
				t.Errorf("the last call's messages less its sentence are\n%v\nwant the dropped call's\n%v", sent, want)
			}
			if made := len(f.tool.made()); made != 0 {
				t.Errorf("the tool was called %d times, want none", made)
			}
		})
	}
}

// A reply out of form on a call that carried the schema is FaultMalformed as before: on the
// run's last allowed call, the only way a run has no model call left; on the call made after a
// reply out of form, which is the run's last; on openai-responses, every call of which carries
// the schema; and on a run with no tools, which offers a tool on no call. Every call the run made
// is reported with its usage, and only a reply out of form on a call that offered a tool is
// dropped.
func TestAReplyOutOfFormOnACallThatCarriedTheSchemaIsMalformed(t *testing.T) {
	t.Parallel()
	anthropicOut := func() reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 20}, anthropicText(outOfFormAnswer))
	}
	anthropicAnswer := func() reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 5}, anthropicText(finalAnswer))
	}
	for _, c := range []struct {
		name    string
		kind    Kind
		calls   int
		noTools bool
		replies []reply
		// dropped is, for each call the run makes, whether its step is dropped.
		dropped []bool
	}{
		{name: "out of form on the last allowed call", kind: AnthropicMessages, calls: 2, dropped: []bool{false, false}, replies: []reply{
			anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
			anthropicOut(), anthropicAnswer(),
		}},
		{name: "out of form again on the call after it", kind: AnthropicMessages, calls: 4, dropped: []bool{true, false},
			replies: []reply{anthropicOut(), anthropicOut(), anthropicAnswer()}},
		{name: "openai-responses", kind: OpenAIResponses, calls: 4, dropped: []bool{false}, replies: []reply{
			openaiStream(openaiUsage{Input: 100, Output: 20}, "", openaiMessage("msg_1", outOfFormAnswer)),
			openaiStream(openaiUsage{Input: 120, Output: 5}, "", openaiMessage("msg_2", finalAnswer)),
		}},
		{name: "anthropic-messages with no tools", kind: AnthropicMessages, calls: 4, noTools: true, dropped: []bool{false},
			replies: []reply{anthropicOut(), anthropicAnswer()}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.replies...)
			f := newFixture(t, s, c.kind, c.calls)
			f.req.Final, f.req.LastCall = json.RawMessage(finalSchema), lastCallSentence
			if c.noTools {
				f.req.Tools = nil
			}
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultMalformed || result.Value != nil {
				t.Fatalf("fault %q (%s), value %s; want %q", result.Fault, result.Detail, result.Value, FaultMalformed)
			}
			if n := len(s.requests()); n != len(c.dropped) {
				t.Errorf("%d model calls, want %d", n, len(c.dropped))
			}
			if len(result.Steps) != len(c.dropped) {
				t.Fatalf("%d steps, want %d", len(result.Steps), len(c.dropped))
			}
			var total Usage
			for i, step := range result.Steps {
				if step.Dropped != c.dropped[i] {
					t.Errorf("step %d dropped %t, want %t", i+1, step.Dropped, c.dropped[i])
				}
				total = SumUsage(total, step.Usage)
			}
			if result.Usage != total || !result.Usage.Metered {
				t.Errorf("usage %+v, want every call summed: %+v", result.Usage, total)
			}
		})
	}
}

// A dropped reply out of form leaves a cut reply and a refused Value as they were, within
// Bounds.Calls: a cut call is made again and a reply Request.Check refuses is asked for again
// before a reply out of form, neither counting it nor counted by it, and the call after the
// reply out of form is the run's last though the bound, AskAgain and CallAgainWhenCut would
// allow more, so a Value Check refuses on it is the run's, with no fault, and a reply cut on it
// is FaultLength, as on a run's last allowed call. Only the last call carries Request.LastCall,
// and no call carries the cut reply or the reply out of form.
func TestADroppedReplyOutOfFormLeavesACutAndARefusalAsTheyWere(t *testing.T) {
	t.Parallel()
	cut := func() reply {
		return anthropicStream("max_tokens", anthropicUsage{Input: 30, Output: 4000}, anthropicText(cutAnswer))
	}
	text := func(text string) reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 5}, anthropicText(text))
	}
	for _, c := range []struct {
		name    string
		calls   int
		check   func(json.RawMessage) error
		replies []reply
		fault   Fault
		value   string
		// dropped and asked are, for each call the run makes, whether its step is dropped
		// and whether it was asked again.
		dropped, asked []bool
	}{
		{name: "a cut and a refusal before the reply out of form", calls: 6, check: refuseEmptyAnswer,
			replies: []reply{cut(), text(refusedAnswer), text(outOfFormAnswer), text(finalAnswer)}, value: finalAnswer,
			dropped: []bool{true, false, true, false}, asked: []bool{false, true, false, false}},
		{name: "a refusal after the reply out of form", calls: 4, check: refuseEveryAnswer,
			replies: []reply{text(outOfFormAnswer), text(refusedAnswer), text(finalAnswer)}, value: refusedAnswer,
			dropped: []bool{true, false}, asked: []bool{false, false}},
		{name: "a cut after the reply out of form", calls: 4,
			replies: []reply{text(outOfFormAnswer), cut(), text(finalAnswer)}, fault: FaultLength,
			dropped: []bool{true, false}, asked: []bool{false, false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.replies...)
			f := newFixture(t, s, AnthropicMessages, c.calls)
			f.req.Final, f.req.LastCall = json.RawMessage(finalSchema), lastCallSentence
			f.req.Check, f.req.AskAgain, f.req.CallAgainWhenCut = c.check, 1, 1
			result, err := Run(context.Background(), f.req)
			if err != nil || result.Fault != c.fault || string(result.Value) != c.value || (c.fault != "" && result.Value != nil) {
				t.Fatalf("result %+v, %v; want fault %q and the value %s", result, err, c.fault, c.value)
			}
			if len(result.Steps) != len(c.dropped) {
				t.Fatalf("%d steps, want %d: %+v", len(result.Steps), len(c.dropped), result.Steps)
			}
			var total Usage
			for i, step := range result.Steps {
				if step.Dropped != c.dropped[i] || (step.AskedAgain == askAgainSentence) != c.asked[i] {
					t.Errorf("step %d dropped %t and asked again with %q; want dropped %t and asked again %t", i+1, step.Dropped, step.AskedAgain, c.dropped[i], c.asked[i])
				}
				total = SumUsage(total, step.Usage)
			}
			if result.Usage != total || !result.Usage.Metered {
				t.Errorf("usage %+v, want every call summed: %+v", result.Usage, total)
			}
			got := s.requests()
			if len(got) != len(c.dropped) {
				t.Fatalf("%d model calls, want %d", len(got), len(c.dropped))
			}
			for i, r := range got {
				if last := i == len(got)-1; bytes.Contains(r.body, []byte(lastCallSentence)) != last {
					t.Errorf("call %d carries the last-call sentence: %t, want it on the run's last call alone", i+1, !last)
				}
				for _, said := range []string{cutSays, outOfFormSays} {
					if bytes.Contains(r.body, []byte(said)) {
						t.Errorf("call %d carries %q", i+1, said)
					}
				}
			}
			last := got[len(got)-1].decoded(t)
			if choice, _ := last["tool_choice"].(map[string]any); choice["type"] != "none" {
				t.Errorf("the last call has the tool choice %v, want none", last["tool_choice"])
			}
			if _, carried := valueAt(got[len(got)-1].body, finalSchemaPath(AnthropicMessages)); !carried {
				t.Error("the last call carries no schema")
			}
		})
	}
}

// A reply the model refused is a refusal fault, on each protocol's own way of saying so, and
// whether or not the request asked for a Final object: a refusal is why the run ended, not a
// reply of the wrong form.
func TestARefusedReplyIsAFault(t *testing.T) {
	t.Parallel()
	refusal := `{"id":"msg_r","type":"message","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"I will not do that."}]}`
	for _, c := range []struct {
		name  string
		kind  Kind
		reply reply
	}{
		{name: "an Anthropic refusal stop reason", kind: AnthropicMessages, reply: anthropicStream("refusal", anthropicUsage{Output: 1}, anthropicText(""))},
		{name: "an OpenAI Responses refusal part", kind: OpenAIResponses, reply: openaiStream(openaiUsage{Output: 1}, "", refusal)},
		{name: "a Chat Completions refusal delta", kind: OpenAIChat, reply: chatRefusalStream("I will not do that.", false)},
		{name: "a Chat Completions refusal message", kind: OpenAIChat, reply: chatRefusalStream("I will not do that.", true)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, final := range []struct {
				name  string
				value json.RawMessage
			}{
				{name: "with free text asked for"},
				{name: "with a final object asked for", value: json.RawMessage(finalSchema)},
			} {
				t.Run(final.name, func(t *testing.T) {
					t.Parallel()
					s := newStandIn(t, c.reply)
					f := newFixture(t, s, c.kind, 1)
					f.req.Final = final.value
					result, err := Run(context.Background(), f.req)
					if err != nil {
						t.Fatal(err)
					}
					if result.Fault != FaultRefusal {
						t.Errorf("fault %q, want %q: %s", result.Fault, FaultRefusal, result.Detail)
					}
				})
			}
		})
	}
}

// A last reply that is not exactly one object of the request's form is malformed, and one that is
// comes back as the value.
func TestALastReplyThatIsNotTheFinalObjectIsMalformed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		text string
		want Fault
	}{
		{name: "prose", text: "The note says plum.", want: FaultMalformed},
		{name: "two objects", text: finalAnswer + finalAnswer, want: FaultMalformed},
		{name: "an object the form refuses", text: `{"answer":"plum","aside":"and a pear"}`, want: FaultMalformed},
		{name: "the object itself", text: finalAnswer},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Output: 5}, anthropicText(c.text)))
			f := newFixture(t, s, AnthropicMessages, 1)
			f.req.Final = json.RawMessage(finalSchema)
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != c.want {
				t.Fatalf("fault %q, want %q: %s", result.Fault, c.want, result.Detail)
			}
			switch {
			case c.want != "" && result.Value != nil:
				t.Errorf("the malformed reply gave the value %s", result.Value)
			case c.want == "" && string(result.Value) != finalAnswer:
				t.Errorf("the value is %s, want %s", result.Value, finalAnswer)
			}
		})
	}
}
