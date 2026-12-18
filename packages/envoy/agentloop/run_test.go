package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A request the loop cannot run at all is an error rather than a fault: nothing comes back in the
// result and no model call is made.
func TestARequestTheLoopCannotRunIsAnError(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	for _, c := range []struct {
		name   string
		change func(*Request)
	}{
		{name: "no time bound", change: func(r *Request) { r.Bounds.Time = 0 }},
		{name: "no call bound", change: func(r *Request) { r.Bounds.Calls = 0 }},
		{name: "no output token bound", change: func(r *Request) { r.Bounds.OutputTokens = 0 }},
		{name: "an endpoint that reads no token", change: func(r *Request) { r.Model.Endpoint.Token = nil }},
		{name: "no model", change: func(r *Request) { r.Model.ID = "" }},
		{name: "a tool with no name", change: func(r *Request) { r.Tools[0].Name = "" }},
		{name: "a tool that runs nothing", change: func(r *Request) { r.Tools[0].Run = nil }},
		{name: "a tool registered twice", change: func(r *Request) { r.Tools = append(r.Tools, r.Tools[0]) }},
		{name: "a protocol the loop makes no run on", change: func(r *Request) { r.Model.Endpoint.Kind = SystemOne }},
		{name: "a history block the protocol cannot carry", change: func(r *Request) {
			r.History = []Message{{Role: Assistant, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "toolu_1", Name: toolName}}}}
		}},
		{name: "a final that is no JSON schema", change: func(r *Request) { r.Final = json.RawMessage(`{"type":"object","properties":5}`) }},
		{name: "a check with no final to read", change: func(r *Request) { r.Check, r.AskAgain = refuseEmptyAnswer, 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, s, AnthropicMessages, 1)
			c.change(&f.req)
			result, err := Run(context.Background(), f.req)
			if err == nil {
				t.Fatalf("the request ran, with result %+v", result)
			}
			if !reflect.DeepEqual(result, Result{}) {
				t.Errorf("the result is %+v, want nothing", result)
			}
		})
	}
	if n := len(s.requests()); n != 0 {
		t.Errorf("%d model calls were made, want none", n)
	}
}

// A callback that panics is recovered, and the process goes on: the SDK runs the tools, OnStep,
// OnWait and the endpoint's Token on goroutines of its own, where a panic would end the test
// binary. A tool that panics answers the model a refusal naming the panic, and the run goes on to
// an answer; OnText, OnPartial and OnStep end the run with an error naming the panic and the steps
// that finished, and OnWait, told of the wait on a 429, ends it so before the retry; a Token that
// panics fails the call before it reaches the endpoint.
func TestAPanicInACallbackIsRecovered(t *testing.T) {
	t.Parallel()
	t.Run("a tool", func(t *testing.T) {
		t.Parallel()
		s := newStandIn(t,
			anthropicStream("tool_use", anthropicUsage{Output: 4}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
			anthropicStream("end_turn", anthropicUsage{Output: 6}, anthropicText("The read failed.")),
		)
		f := newFixture(t, s, AnthropicMessages, 2)
		f.tool.onCall = func(ToolCall) { panic("the tool's own bug") }
		result, err := Run(context.Background(), f.req)
		if err != nil || result.Fault != "" || result.Text != "The read failed." {
			t.Fatalf("result %+v, %v; want the answer after the tool's panic", result, err)
		}
		got := s.requests()
		if len(got) != 2 {
			t.Fatalf("%d model calls, want 2: the panic goes back to the model and the run answers", len(got))
		}
		sent := messages(t, got[1])
		var refusal map[string]any
		for _, b := range blocks(sent[len(sent)-1]) {
			if b["type"] == "tool_result" {
				refusal = b
			}
		}
		if refusal == nil || refusal["is_error"] != true || !strings.Contains(toolResultText(refusal), "the tool's own bug") {
			t.Errorf("the tool's call went back as %v, want a refusal naming the panic", refusal)
		}
	})
	for _, c := range []struct {
		name string
		set  func(*Request)
	}{
		{name: "OnText", set: func(r *Request) { r.OnText = func(string) error { panic("OnText's own bug") } }},
		{name: "OnPartial", set: func(r *Request) { r.OnPartial = func(int, json.RawMessage) error { panic("OnPartial's own bug") } }},
		{name: "OnStep", set: func(r *Request) { r.OnStep = func(Step) error { panic("OnStep's own bug") } }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 9}, anthropicTexts(proseDeltas...)))
			f := newFixture(t, s, AnthropicMessages, 1)
			f.req.Final = json.RawMessage(proseSchema)
			c.set(&f.req)
			result, err := Run(context.Background(), f.req)
			if err == nil || !strings.Contains(err.Error(), "the "+c.name+" callback panicked") || !strings.Contains(err.Error(), c.name+"'s own bug") {
				t.Fatalf("Run returned %v, want an error naming the %s callback's panic", err, c.name)
			}
			if c.name == "OnStep" && len(result.Steps) != 1 {
				t.Errorf("the result carries %d steps, want the one that finished", len(result.Steps))
			}
		})
	}
	t.Run("OnWait", func(t *testing.T) {
		t.Parallel()
		limited := reply{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "1"},
			body: []byte(`{"error":{"message":"rate limited; retry after 1 s","type":"rate_limit_error"}}`)}
		s := newStandIn(t, limited, chatStream("stop", chatUsage{Prompt: 2, Completion: 1}, "never read"))
		f := newFixture(t, s, OpenAIChat, 1)
		f.req.OnWait = func(time.Time) { panic("OnWait's own bug") }
		if _, err := Run(context.Background(), f.req); err == nil || !strings.Contains(err.Error(), "the OnWait callback panicked") || !strings.Contains(err.Error(), "OnWait's own bug") {
			t.Fatalf("Run returned %v, want an error naming the OnWait callback's panic", err)
		}
		if n := len(s.attempts()); n != 1 {
			t.Errorf("%d attempts reached the endpoint, want the 429's alone: the panic ends the run before the retry", n)
		}
	})
	t.Run("the endpoint's Token", func(t *testing.T) {
		t.Parallel()
		s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 1}, "never read"))
		f := newFixture(t, s, OpenAIChat, 1)
		f.req.Model.Endpoint.Token = func(context.Context) (string, error) { panic("the token's own bug") }
		result, err := Run(context.Background(), f.req)
		if err != nil || result.Fault != FaultProviderError || !strings.Contains(result.Detail, "the token callback panicked: the token's own bug") {
			t.Fatalf("result %+v, %v; want a provider error naming the token callback's panic", result, err)
		}
		if n := len(s.requests()); n != 0 {
			t.Errorf("%d model calls reached the endpoint, want none", n)
		}
	})
}

// A model call whose response passes Request.StreamLimit, or whose reply passes ReplyLimit, is
// cut there and ends the run with FaultTooLarge; the same call within both limits answers.
func TestAStreamPastItsLimitFails(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("plum ", 2000)
	stream := func() reply { return chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, text[:5000], text[5000:]) }
	size := len(stream().body)
	for _, c := range []struct {
		name         string
		streamLimit  int64
		replyLimit   int
		fault        Fault
		detail       string
		wantAnswered bool
	}{
		{name: "within both limits", streamLimit: int64(size), replyLimit: len(text), wantAnswered: true},
		{name: "a response one byte past its stream limit", streamLimit: int64(size) - 1, replyLimit: len(text), fault: FaultTooLarge,
			detail: fmt.Sprintf("response passed its limit of %d bytes", size-1)},
		{name: "a reply one byte past its reply limit", streamLimit: int64(size), replyLimit: len(text) - 1, fault: FaultTooLarge,
			detail: fmt.Sprintf("reply passed its limit of %d bytes", len(text)-1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, stream())
			f := newFixture(t, s, OpenAIChat, 1)
			f.req.Tools = nil
			f.req.StreamLimit, f.req.ReplyLimit = c.streamLimit, c.replyLimit
			var given atomic.Int32
			f.req.OnStep = func(Step) error { given.Add(1); return nil }
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if c.wantAnswered {
				if result.Fault != "" || result.Text != text {
					t.Fatalf("result fault %q (%s), text of %d bytes; want the whole answer", result.Fault, result.Detail, len(result.Text))
				}
				return
			}
			if result.Fault != c.fault || !strings.Contains(result.Detail, c.detail) {
				t.Fatalf("result fault %q with %q, want %q naming %q", result.Fault, result.Detail, c.fault, c.detail)
			}
			// A reply past its limit is known whole only once its step finished, which is then
			// given to no OnStep; a stream cut at its limit may end after its step finished.
			if n := given.Load(); c.replyLimit < len(text) && n != 0 {
				t.Errorf("OnStep was given %d steps of the reply past its limit, want none", n)
			}
		})
	}
}

// A Final reply is held to ReplyLimit as it streams, not only once its step finished: one past
// the limit gives OnPartial no snapshot longer than the limit, past 16 KiB where snapshots are
// parsed only once the text has grown by half, and OnText none of a reply that is no JSON, whose
// text the SDK hands on only at its end; either run ends with FaultTooLarge.
func TestAFinalReplyPastItsReplyLimitIsCutAsItStreams(t *testing.T) {
	t.Parallel()
	const limit = 20 << 10
	words := strings.Repeat("plum ", 8<<10)
	for _, c := range []struct {
		name   string
		pieces []string
	}{
		{name: "an object", pieces: append(append([]string{`{"answer":"`}, chunks(words, 512)...), `"}`)},
		{name: "no JSON", pieces: chunks(words, 512)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, c.pieces...))
			f := newFixture(t, s, OpenAIChat, 1)
			f.req.Tools = nil
			f.req.Final, f.req.ReplyLimit = json.RawMessage(finalSchema), limit
			var longest, texted atomic.Int64
			f.req.OnPartial = func(_ int, snapshot json.RawMessage) error {
				if n := int64(len(snapshot)); n > longest.Load() {
					longest.Store(n)
				}
				return nil
			}
			f.req.OnText = func(text string) error { texted.Add(int64(len(text))); return nil }
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultTooLarge {
				t.Fatalf("fault %q (%s), want %q", result.Fault, result.Detail, FaultTooLarge)
			}
			if longest.Load() > limit || texted.Load() > limit {
				t.Errorf("OnPartial's longest snapshot %d bytes and OnText %d bytes, want neither past the %d-byte limit", longest.Load(), texted.Load(), limit)
			}
		})
	}
}

// chunks is text in pieces of size bytes, the last one shorter.
func chunks(text string, size int) []string {
	var pieces []string
	for len(text) > size {
		pieces, text = append(pieces, text[:size]), text[size:]
	}
	return append(pieces, text)
}

// A callback that fails in a run a size limit also ended is still the error Run returns, the
// limit's fault kept on the result beside it.
func TestACallbacksErrorIsReturnedWhenASizeLimitAlsoTripped(t *testing.T) {
	t.Parallel()
	stopped := errors.New("the caller stopped the run")
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, strings.Repeat("plum ", 100)))
	f := newFixture(t, s, OpenAIChat, 1)
	f.req.Tools = nil
	f.req.ReplyLimit = 10
	f.req.OnText = func(string) error { return stopped }
	result, err := Run(context.Background(), f.req)
	if !errors.Is(err, stopped) || result.Fault != FaultTooLarge {
		t.Fatalf("Run returned %v with fault %q, want the callback's error and %q", err, result.Fault, FaultTooLarge)
	}
}
