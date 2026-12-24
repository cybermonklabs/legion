package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/ai-sdk/provider"
	"github.com/sjawhar/envoy/clock"
)

// The request a cached prefix sends is the SDK's own request byte for byte, call after call: on
// each protocol the cache serves, with a structured reply asked for, with inline images in user
// messages and tool results, and with a tool change in the history; and the cache reuses encoded
// messages each time. Control: a prefix that counts a Chat Completions tool message of two
// results as one message sends other bytes on openai-chat.
func TestRequestPrefixSendsTheSDKBody(t *testing.T) {
	t.Parallel()
	const final = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIResponses, OpenAIChat} {
		for _, variant := range []string{"plain", "final", "images", "tool changes"} {
			t.Run(string(kind)+" "+variant, func(t *testing.T) {
				t.Parallel()
				const steps = 8
				answer := answerCall(kind, "read")
				switch kind {
				case AnthropicMessages, AzureAnthropic:
					answer = reply{body: recording(t, claudeToolCalls)}
				case OpenAIResponses:
					answer = reply{body: recording(t, gptToolCall)}
				}
				s := newStandInAnsweringEvery(t, answer)
				req := callRequest(t, s, kind)
				switch variant {
				case "final":
					req.Final = json.RawMessage(final)
				case "tool changes":
					req.Model.ToolChanges, req.Tools = true, slices.Clone(changeTools)
				}
				image := Block{Kind: ImageBlock, MediaType: "image/png", Data: screenshotData}
				opening := []Block{{Kind: TextBlock, Text: strings.Repeat("<long opening> & ", 1100)}}
				if variant == "images" {
					opening = append(opening, image)
				}
				var cache RequestPrefix
				msgs := []Message{{Role: User, Blocks: opening}}
				late := -1
				for i := range steps {
					req.History, req.Input = msgs[:max(0, len(msgs)-2)], msgs[max(0, len(msgs)-2):]
					if variant == "tool changes" && late >= 0 {
						req.ToolChanges = []ToolChange{{After: late, Allowed: []string{"read"}}}
					}
					for _, prefix := range []*RequestPrefix{nil, &cache} {
						req.Prefix = prefix
						r, err := Call(context.Background(), req)
						if err != nil || r.Fault != "" {
							t.Fatalf("step %d: fault %s: %s, error %v", i, r.Fault, r.Detail, err)
						}
					}
					id := string(rune('a' + i))
					said := []Block{{Kind: TextBlock, Text: "reading & looking <here>"}}
					switch kind {
					case OpenAIResponses:
						said = slices.Insert(said, 0, Block{Kind: ReasoningBlock, ItemID: "rs_" + id, Encrypted: "encrypted-" + id, Text: "thinking"})
					case AnthropicMessages, AzureAnthropic:
						said = slices.Insert(said, 0, Block{Kind: ThinkingBlock, Signature: "signature-" + id, Text: "thinking"})
					}
					args := []byte(`{ "z": 1.0, "a": "<>&", "obj": {"b":2,"a":3}}`)
					calls := []Block{{Kind: ToolCallBlock, ToolCallID: "call_" + id, Name: "read", Input: args}}
					results := []Block{{Kind: ToolResultBlock, ToolCallID: "call_" + id, Name: "read", Text: "file <content> &"}}
					if i%4 == 1 {
						// Two calls in one reply: Chat Completions sends one tool message per result.
						calls = append(calls, Block{Kind: ToolCallBlock, ToolCallID: "call_" + id + "2", Name: "read", Input: args})
						results = append(results, Block{Kind: ToolResultBlock, ToolCallID: "call_" + id + "2", Name: "read", Text: "second file"})
					}
					if variant == "images" && i%2 == 1 {
						results[0].Content = []Block{{Kind: TextBlock, Text: "the screen"}, image}
					}
					msgs = append(msgs,
						Message{Role: Assistant, Blocks: append(said, calls...)},
						Message{Role: ToolRole, Blocks: results},
					)
					if i%3 == 2 {
						// Anthropic groups adjacent tool and user messages into one wire message.
						input := Message{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "late input"}}}
						if variant == "images" {
							input.Blocks = append(input.Blocks, image)
						}
						msgs = append(msgs, input)
						if late < 0 {
							late = len(msgs) - 1
						}
					}
				}
				got := s.requests()
				if len(got) != 2*steps {
					t.Fatalf("recorded %d requests, want %d", len(got), 2*steps)
				}
				for i := range steps {
					if want, got := got[2*i].body, got[2*i+1].body; !bytes.Equal(got, want) {
						t.Fatalf("step %d: cached SDK request differs from full request\ngot: %s\nwant: %s", i, got, want)
					}
				}
				if cache.reused == 0 {
					t.Fatal("no encoded messages were reused")
				}
				if variant == "plain" && len(cache.groups) < steps {
					t.Fatalf("the cache holds %d encoded groups after %d calls, want at least one a call", len(cache.groups), steps)
				}
			})
		}
	}
}

func TestRequestPrefixKeepsToolResultValidation(t *testing.T) {
	t.Parallel()
	s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
	req := callRequest(t, s, AnthropicMessages)
	req.NoCache = true
	req.Prefix = &RequestPrefix{}
	req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "read the file"}}},
		{Role: Assistant, Blocks: []Block{{Kind: ToolCallBlock, ToolCallID: "unanswered", Name: "read", Input: []byte(`{}`)}}},
		{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "unanswered", Text: "file contents"}}},
	}
	if r, err := Call(t.Context(), req); err != nil || r.Fault != "" {
		t.Fatalf("warming the request prefix: %+v, %v", r, err)
	}
	req.History = req.History[:2]
	r, err := Call(t.Context(), req)
	if err != nil || r.Fault != FaultProviderError || !strings.Contains(r.Detail, "tool result is missing for tool call unanswered") {
		t.Fatalf("missing tool result was not refused: %+v, %v", r, err)
	}
	if n := len(s.requests()); n != 1 {
		t.Fatalf("provider received %d requests; want only the warmup", n)
	}
}

func TestRequestPrefixLeavesUnencodableTailToTheSDK(t *testing.T) {
	t.Parallel()
	s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
	req := callRequest(t, s, AnthropicMessages)
	req.NoCache = true
	cache := &RequestPrefix{}
	req.History = req.Input
	req.Input = []Message{{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: "not empty"}}}}
	req.Prefix = cache
	if r, err := Call(t.Context(), req); err != nil || r.Fault != "" {
		t.Fatalf("warming the request prefix: %+v, %v", r, err)
	}
	req.Input = []Message{{Role: Assistant, Blocks: []Block{{Kind: ThinkingBlock}}}}
	for _, prefix := range []*RequestPrefix{nil, cache} {
		req.Prefix = prefix
		if r, err := Call(t.Context(), req); err != nil || r.Fault != "" {
			t.Fatalf("provider dropped empty thinking: %+v, %v", r, err)
		}
	}
	got := s.requests()
	if len(got) != 3 || !bytes.Equal(got[1].body, got[2].body) {
		t.Fatal("cached request with an omitted tail differs from the SDK request")
	}
}

func TestRequestPrefixDoesNotHideAnInvalidMessage(t *testing.T) {
	t.Parallel()
	s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
	req := callRequest(t, s, AnthropicMessages)
	req.Input = []Message{{}}
	req.Prefix = &RequestPrefix{}
	if _, err := Call(t.Context(), req); err == nil || !strings.Contains(err.Error(), `message 1: a "" message`) {
		t.Fatalf("expected invalid message error, got %v", err)
	}
	if n := len(s.requests()); n != 0 {
		t.Fatalf("provider received %d requests; want none", n)
	}
}

func TestRequestPrefixKeepsOnlyTheEncodedGroup(t *testing.T) {
	t.Parallel()
	const held = `{"role":"user","content":"opening question"}`
	body := []byte(`{"system":"` + strings.Repeat("large head ", 10000) + `","messages":[` + held + `,{"role":"assistant","content":"answer"}]}`)
	cache := &RequestPrefix{}
	prompt := &wirePrompt{cache: cache, field: "messages", groups: []wireGroup{{items: 1}}}
	if _, err := prompt.apply(body); err != nil {
		t.Fatal(err)
	}
	if len(cache.groups) != 1 {
		t.Fatalf("learned %d groups, want one", len(cache.groups))
	}
	// Keeping a subslice would retain the entire SDK body, including repeated system
	// and tool text, for each new group in a long turn.
	clear(body)
	if got := string(cache.groups[0].json); got != held {
		t.Fatal("cached group still aliases the full SDK request body")
	}
}

// The call that first learns a long history sends a body that is mostly that history: the body
// itself becomes the cache, so the call never holds the history twice.
func TestALongLearnedHistoryIsCachedWithoutACopy(t *testing.T) {
	t.Parallel()
	history := `{"role":"user","content":"` + strings.Repeat("a", 800_000) + `"}`
	body := []byte(`{"system":"short","messages":[` + history + `,{"role":"assistant","content":"answer"}]}`)
	cache := &RequestPrefix{}
	prompt := &wirePrompt{cache: cache, field: "messages", groups: []wireGroup{{items: 1}}}
	if _, err := prompt.apply(body); err != nil {
		t.Fatal(err)
	}
	if len(cache.groups) != 1 || string(cache.groups[0].json) != history {
		t.Fatal("the cache did not learn the history group")
	}
	clear(body)
	if cache.groups[0].json[0] != 0 {
		t.Fatal("the cache holds a copy of a history that is most of the sent body")
	}
}

func TestWarmWirePrefixDoesNotCopyItsEncodedBytesOnResend(t *testing.T) {
	prefix := []byte(`{"role":"user","content":"` + strings.Repeat("a", 800_000) + `"}`)
	suffix := []byte(`{"messages":[{"role":"assistant","content":"answer"}]}`)
	base := &bodyReadingBase{want: int64(len(prefix) + 1 + len(suffix))}
	transport := &modelTransport{
		base: base, kind: AnthropicMessages, clock: clock.Real(), token: func(context.Context) (string, error) { return "test", nil },
		prompt: &wirePrompt{cache: &RequestPrefix{}, field: "messages", groups: []wireGroup{{end: 1, items: 1, json: prefix}}, shared: 1},
	}
	measure := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			req, err := http.NewRequest(http.MethodPost, "http://example.test/messages", bytes.NewReader(suffix))
			if err != nil {
				panic(err)
			}
			resp, err := transport.RoundTrip(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				panic(fmt.Sprintf("send and retry a warm prefix: %v, %v", resp, err))
			}
			_ = resp.Body.Close()
		}
	})
	if got := measure.AllocedBytesPerOp(); got > 64<<10 {
		t.Fatalf("sending a cached 800 KB prefix allocated %d bytes; want at most 64 KiB", got)
	}
}

type modelWithCapturedBody struct{ provider.LanguageModel }

func (modelWithCapturedBody) DoStream(context.Context, provider.CallOptions) (*provider.StreamResult, error) {
	stream := make(chan provider.StreamPart)
	close(stream)
	return &provider.StreamResult{Stream: stream, Request: &provider.RequestMetadata{
		Body: json.RawMessage(`{"message":"` + strings.Repeat("x", 800_000) + `"}`),
	}}, nil
}

func TestModelCallDoesNotRetainTheProvidersRequestCapture(t *testing.T) {
	m := callStreamModel{
		LanguageModel: modelWithCapturedBody{},
		transport:     &modelTransport{},
		prompt:        &wirePrompt{cache: &RequestPrefix{}},
	}
	got, err := m.DoStream(t.Context(), provider.CallOptions{})
	if err != nil || got.Stream == nil {
		t.Fatalf("the provider stream was not returned: %v", err)
	}
	if got.Request != nil {
		t.Fatalf("the streaming call still owns %d unused request bytes", len(got.Request.Body))
	}
}
