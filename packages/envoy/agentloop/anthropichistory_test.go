package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A history encoded here is the SDK's request byte for byte, on both Anthropic protocols: text
// with every escaped character class (quotes, backslashes, HTML characters, control bytes,
// U+2028 and U+2029, invalid UTF-8, multibyte runes), empty text, thinking with a signature,
// redacted thinking, thinking without a signature, tool calls with spaced, nested and empty
// inputs (moved after the text that follows them), and tool results, one of them an error. The
// cold cache must encode runs itself (encoded > 0), so the comparison is with this file's bytes.
func TestAnthropicHistoryIsTheSDKsBytes(t *testing.T) {
	t.Parallel()
	odd := "quote \" backslash \\ <tag> & amp \u2028 \u2029 ctl \x01\x1f\x7f tab\t nl\n cr\r bs\b ff\f é 🚀 bad \xff\xfe end"
	input := json.RawMessage(" { \"z\": 1.0, \"a\": \"<>&\u2028\", \"obj\": {\"b\":2,\"a\":3}, \"arr\": [ 1 , 2 ] }\n")
	history := []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: odd}, {Kind: TextBlock, Text: ""}, {Kind: TextBlock, Text: strings.Repeat("long excerpt\n", 5000)}}},
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "a second user message in the same run"}}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ThinkingBlock, Signature: "sig-1", Text: "thinking " + odd},
			{Kind: ToolCallBlock, ToolCallID: "call_a", Name: "read", Input: input},
			{Kind: TextBlock, Text: "text after a call " + odd},
			{Kind: ToolCallBlock, ToolCallID: "call_b", Name: "read"},
			{Kind: ThinkingBlock, Redacted: "redacted-payload"},
			{Kind: ThinkingBlock, Text: "thinking without a signature"},
		}},
		{Role: ToolRole, Blocks: []Block{
			{Kind: ToolResultBlock, ToolCallID: "call_a", Name: "read", Text: "file " + odd},
			{Kind: ToolResultBlock, ToolCallID: "call_b", Name: "read", Text: "failed <here>", IsError: true},
		}},
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "late input"}}},
		{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: "answer"}, {Kind: ToolCallBlock, ToolCallID: "call_c", Name: "read", Input: json.RawMessage(`{"path":"a&b"}`)}}},
		{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "call_c", Name: "read", Text: "contents"}}},
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
			req := callRequest(t, s, kind)
			req.History, req.Input = history, []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "newest " + odd}}}}
			var cache RequestPrefix
			for _, prefix := range []*RequestPrefix{nil, &cache} {
				req.Prefix = prefix
				if r, err := Call(context.Background(), req); err != nil || r.Fault != "" {
					t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
				}
			}
			got := s.requests()
			if len(got) != 2 {
				t.Fatalf("recorded %d requests, want 2", len(got))
			}
			if cache.encoded == 0 {
				t.Fatal("no role run was encoded here, so the SDK wrote both requests")
			}
			if want, got := got[0].body, got[1].body; !bytes.Equal(got, want) {
				i := 0
				for i < len(got) && i < len(want) && got[i] == want[i] {
					i++
				}
				t.Fatalf("%d runs encoded here differ from the SDK's request at byte %d of %d/%d\nhere: %q\nSDK:  %q",
					cache.encoded, i, len(got), len(want), got[max(0, i-80):min(len(got), i+80)], want[max(0, i-80):min(len(want), i+80)])
			}
		})
	}
}
