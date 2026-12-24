package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/grafana/ai-sdk/provider"
)

// A history encoded here is the SDK's request byte for byte, on both Anthropic protocols: text
// with every escaped character class (quotes, backslashes, HTML characters, control bytes,
// U+2028 and U+2029, invalid UTF-8, multibyte runes), empty text, thinking with a signature,
// redacted thinking, thinking without a signature, tool calls with spaced, nested and empty
// inputs (moved after the text that follows them), and tool results, one of them an error.
//
// With four cache marks (the history's end on message 6, its last question on 4 and the message
// before it on 3, the newest on 7) the adapter keeps every one, and the cold cache encodes each of
// the four role runs before the newest itself, marks included. A fifth mark, on message 5, is one
// more than the adapter keeps: it drops the newest message's, the fifth it counts. Had the runs
// before the newest been spliced in with their three marks, the SDK would have counted the newest
// message's mark as its second and kept it, so the SDK encodes that request whole.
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
	cases := []struct {
		name    string
		extra   func([]provider.Message)
		encoded int
	}{
		{name: "four marks", encoded: 4},
		{name: "five marks", extra: func(m []provider.Message) { markCache(m, 5) }, encoded: 0},
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
				req := callRequest(t, s, kind)
				req.History, req.Input = history, []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "newest " + odd}}}}
				req.extraMarks = c.extra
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
				sameRequest(t, got[1].body, got[0].body)
				if cache.encoded != c.encoded {
					t.Fatalf("%d role runs were encoded here, want %d", cache.encoded, c.encoded)
				}
				if n := bytes.Count(got[0].body, []byte(`"cache_control"`)); n != maxCacheMarks {
					t.Fatalf("the SDK's request holds %d cache marks, want %d", n, maxCacheMarks)
				}
			})
		}
	}
}

// The A40 load test's window, encoded here on its second call: thirteen user messages of 64 KiB,
// the model's reply with thinking, prose and a tool call, and the tool's result. Its first call
// sends the thirteen messages alone, all of them the newest role run, so nothing is encoded. Its
// second holds four cache marks and none on the system prompt or the tools, so both role runs
// before the tool's result are encoded here, the opening run of thirteen messages with its marks,
// whether the history ends before the reply, as the driver splits a window (reqctx.request), or
// after it. Each request is the SDK's byte for byte.
func TestAnthropicHistoryEncodesTheA40Window(t *testing.T) {
	t.Parallel()
	users := make([]Message, 13)
	for i := range users {
		var b strings.Builder
		for b.Len() < 64<<10 {
			fmt.Fprintf(&b, "message %d at %d: <output> & \"quoted\"\n", i, b.Len())
		}
		users[i] = Message{Role: User, Blocks: []Block{{Kind: TextBlock, Text: b.String()}}}
	}
	answer := Message{Role: Assistant, Blocks: []Block{
		{Kind: ThinkingBlock, Signature: "sig-a40", Text: "The next file."},
		{Kind: TextBlock, Text: "Reading it."},
		{Kind: ToolCallBlock, ToolCallID: "call_a40", Name: "read", Input: json.RawMessage(`{"path":"a40.txt"}`)},
	}}
	result := Message{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "call_a40", Name: "read", Text: strings.Repeat("output <x> & y\n", 4096)}}}
	window := append(append(users[:13:13], answer), result)
	for _, history := range []int{13, 14} {
		t.Run(fmt.Sprintf("history of %d", history), func(t *testing.T) {
			t.Parallel()
			s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
			req := callRequest(t, s, AnthropicMessages)
			var cache RequestPrefix
			var encoded []int
			for _, prefix := range []*RequestPrefix{nil, &cache} {
				req.Prefix = prefix
				for _, call := range [][2][]Message{{nil, users}, {window[:history:history], window[history:]}} {
					req.History, req.Input = call[0], call[1]
					if r, err := Call(context.Background(), req); err != nil || r.Fault != "" {
						t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
					}
					if prefix != nil {
						encoded = append(encoded, cache.encoded)
					}
				}
			}
			got := s.requests()
			if len(got) != 4 {
				t.Fatalf("recorded %d requests, want 4", len(got))
			}
			sameRequest(t, got[2].body, got[0].body)
			sameRequest(t, got[3].body, got[1].body)
			if fmt.Sprint(encoded) != "[0 2]" {
				t.Fatalf("role runs encoded here after each call: %v, want [0 2]", encoded)
			}
			if n := bytes.Count(got[1].body, []byte(`"cache_control"`)); n != maxCacheMarks {
				t.Fatalf("the second request holds %d cache marks, want %d", n, maxCacheMarks)
			}
		})
	}
}

// sameRequest fails t where the request sent through the cache differs from the SDK's, showing
// both around the first byte that differs.
func sameRequest(t *testing.T, got, want []byte) {
	t.Helper()
	if bytes.Equal(got, want) {
		return
	}
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	t.Fatalf("the request differs from the SDK's at byte %d of %d/%d\nhere: %q\nSDK:  %q",
		i, len(got), len(want), got[max(0, i-80):min(len(got), i+80)], want[max(0, i-80):min(len(want), i+80)])
}
