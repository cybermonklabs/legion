package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strconv"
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
// the four role runs before the newest itself, marks included, and splices in the newest run's two
// long texts, a tool result's and a user text's. A fifth mark, on message 5, is one more than the
// adapter keeps: it drops the newest message's, the fifth it counts. Had the runs before the newest
// been spliced in with their three marks, the SDK would have counted the newest message's mark as
// its second and kept it, so the SDK encodes that request whole.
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
		{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "call_c", Name: "read", Text: "contents " + strings.Repeat(odd, 64)}}},
	}
	// A number past float64's range is valid JSON that the adapter cannot decode, so it sends the
	// call's input as rawInvalidInput: the encoder leaves that role run, the last before the newest,
	// to the SDK.
	bigNumber := slices.Clone(history)
	bigNumber[5].Blocks = append(slices.Clone(history[5].Blocks), Block{Kind: ToolCallBlock, ToolCallID: "call_d", Name: "read", Input: json.RawMessage(`{"n":1e400}`)})
	bigNumber[6].Blocks = append(slices.Clone(history[6].Blocks), Block{Kind: ToolResultBlock, ToolCallID: "call_d", Name: "read", Text: "big"})
	cases := []struct {
		name             string
		history          []Message
		extra            func([]provider.Message)
		encoded, spliced int
	}{
		{name: "four marks", history: history, encoded: 4, spliced: 2},
		{name: "five marks", history: history, extra: func(m []provider.Message) { markCache(m, 5) }},
		{name: "number past float64", history: bigNumber, encoded: 3, spliced: 2},
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
				req := callRequest(t, s, kind)
				req.History, req.Input = c.history, []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "newest " + strings.Repeat(odd, 64)}}}}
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
				if cache.encoded != c.encoded || cache.spliced != c.spliced {
					t.Fatalf("%d role runs were encoded and %d texts spliced here, want %d and %d", cache.encoded, cache.spliced, c.encoded, c.spliced)
				}
				if n := bytes.Count(got[0].body, []byte(`"cache_control"`)); n != maxCacheMarks {
					t.Fatalf("the SDK's request holds %d cache marks, want %d", n, maxCacheMarks)
				}
				if raw := bytes.Contains(got[0].body, []byte(`"rawInvalidInput"`)); raw != (c.name == "number past float64") {
					t.Fatalf("the SDK's request holds rawInvalidInput: %t", raw)
				}
			})
		}
	}
}

// The A40 load test's window, encoded here: thirteen user messages of 64 KiB, the model's reply
// with thinking, prose and a tool call, and the tool's result. Its first call sends the thirteen
// messages alone, all of them the newest role run, so no run is encoded, and each of the thirteen
// texts is spliced in. Its second holds four cache marks and none on the system prompt or the
// tools, so both role runs before the tool's result are encoded here, the opening run of thirteen
// messages with its marks, and the tool's result is spliced in, whether the history ends before
// the reply, as the driver splits a window (reqctx.request), or after it. Each request is the
// SDK's byte for byte.
func TestAnthropicHistoryEncodesTheA40Window(t *testing.T) {
	t.Parallel()
	users, window := a40Window()
	for _, history := range []int{13, 14} {
		t.Run(fmt.Sprintf("history of %d", history), func(t *testing.T) {
			t.Parallel()
			s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
			req := callRequest(t, s, AnthropicMessages)
			var cache RequestPrefix
			var encoded, spliced []int
			for _, prefix := range []*RequestPrefix{nil, &cache} {
				req.Prefix = prefix
				for _, call := range [][2][]Message{{nil, users}, {window[:history:history], window[history:]}} {
					req.History, req.Input = call[0], call[1]
					if r, err := Call(context.Background(), req); err != nil || r.Fault != "" {
						t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
					}
					if prefix != nil {
						encoded, spliced = append(encoded, cache.encoded), append(spliced, cache.spliced)
					}
				}
			}
			got := s.requests()
			if len(got) != 4 {
				t.Fatalf("recorded %d requests, want 4", len(got))
			}
			sameRequest(t, got[2].body, got[0].body)
			sameRequest(t, got[3].body, got[1].body)
			if fmt.Sprint(encoded, spliced) != "[0 2] [13 14]" {
				t.Fatalf("role runs encoded and texts spliced here after each call: %v %v, want [0 2] [13 14]", encoded, spliced)
			}
			if n := bytes.Count(got[1].body, []byte(`"cache_control"`)); n != maxCacheMarks {
				t.Fatalf("the second request holds %d cache marks, want %d", n, maxCacheMarks)
			}
		})
	}
}

// The A40 load test's window: thirteen user messages of 64 KiB, the model's reply with thinking,
// prose and a tool call, and the tool's result.
func a40Window() (users, window []Message) {
	users = make([]Message, 13)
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
	return users, append(append(users[:13:13], answer), result)
}

// Between calls the request prefix keeps the A40 window's encoded history, but not its long
// texts: the messages it shares with the caller already hold them, and each request writes them,
// encoded, as the transport reads it. Its bytes beside those messages are a small part of the
// texts, and the second request is still the SDK's byte for byte.
func TestAnEncodedHistoryKeepsNoCopyOfItsLongTexts(t *testing.T) {
	t.Parallel()
	users, window := a40Window()
	s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
	req := callRequest(t, s, AnthropicMessages)
	var cache RequestPrefix
	for _, prefix := range []*RequestPrefix{nil, &cache} {
		req.Prefix = prefix
		for _, call := range [][2][]Message{{nil, users}, {window[:14:14], window[14:]}} {
			req.History, req.Input = call[0], call[1]
			if r, err := Call(context.Background(), req); err != nil || r.Fault != "" {
				t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
			}
		}
	}
	got := s.requests()
	if len(got) != 4 {
		t.Fatalf("recorded %d requests, want 4", len(got))
	}
	sameRequest(t, got[3].body, got[1].body)
	if cache.encoded != 2 {
		t.Fatalf("%d role runs were encoded here, want 2", cache.encoded)
	}
	held, texts := 0, 0
	for _, g := range cache.groups {
		held += cap(g.json)
	}
	for _, m := range users {
		texts += len(m.Blocks[0].Text)
	}
	if held > texts/64 {
		t.Fatalf("the request prefix holds %d encoded bytes beside its history's %d bytes of text", held, texts)
	}
}

// A text a group holds by reference reads as appendWireString writes it, whatever the size of each
// read: a read can end before any character, inside the run of safe bytes, before an escape, a
// multibyte rune or an invalid byte, and the next read goes on from there. Every read size gives
// the same bytes, wireBody.size of them.
func TestATextByReferenceReadsAsItsEncodingAtEveryReadSize(t *testing.T) {
	t.Parallel()
	odd := "quote \" backslash \\ <tag> & amp \u2028 \u2029 ctl \x01\x1f\x7f tab\t nl\n cr\r bs\b ff\f é 🚀 bad \xff\xfe cut \xe2\x82 end"
	text := strings.Repeat(odd, 8)
	group := []byte(`{"content":[{"text":,"type":"text"}],"role":"user"}`)
	at := bytes.Index(group, []byte(`,"type"`))
	sdk := []byte(`{"messages":[{"content":"newest","role":"user"}]}`)
	insertAt := bytes.IndexByte(sdk, '[') + 1
	b := wireBody{body: sdk, insertAt: insertAt, groups: []wireGroup{
		{json: group, texts: []groupText{{at: at, size: wireStringLen(text), text: text}}},
		{json: group, texts: []groupText{{at: at, size: wireStringLen(odd), text: odd}}},
	}}
	var want []byte
	want = append(want, sdk[:insertAt]...)
	for _, s := range []string{text, odd} {
		want = append(appendWireString(append(want, group[:at]...), s), group[at:]...)
		want = append(want, ',')
	}
	want = append(want, sdk[insertAt:]...)
	if int64(len(want)) != b.size() {
		t.Fatalf("the body's size is %d, its bytes %d", b.size(), len(want))
	}
	for size := 1; size <= 64; size++ {
		rc, err := b.reopen()
		if err != nil {
			t.Fatal(err)
		}
		var got []byte
		buf := make([]byte, size)
		for empty := 0; ; {
			n, err := rc.Read(buf)
			got = append(got, buf[:n]...)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if empty += max(0, 1-n); empty > 1 {
				t.Fatalf("reads of %d bytes: two reads returned nothing", size)
			}
		}
		if !bytes.Equal(got, want) {
			t.Errorf("reads of %d bytes:", size)
			sameRequest(t, got, want)
		}
	}
}

// The A40 window's soft compaction: the whole conversation as the one text of one new message,
// sent with a request prefix of its own, as reqctx's summary call sends it. No role run comes
// before it, so none is encoded; the text is spliced in, and the request is the SDK's byte for byte.
func TestAnthropicSpliceCarriesASummaryInput(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for b.Len() < 832<<10 {
		fmt.Fprintf(&b, "item at %d: <output> & \"quoted\" \u2028 tab\t\n", b.Len())
	}
	s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
	req := callRequest(t, s, AnthropicMessages)
	req.System = "You write the summary that replaces the earlier part of the conversation."
	req.Input = []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: b.String()}}}}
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
	if cache.encoded != 0 || cache.spliced != 1 {
		t.Fatalf("%d role runs were encoded and %d texts spliced here, want 0 and 1", cache.encoded, cache.spliced)
	}
}

// On the Anthropic protocols toolOutput sends a successful tool result with no text, or only
// blank text, as an empty content array, which the Messages API takes where it refuses an empty
// text block, and an error result with no text as a sentence saying so. The encoder writes no
// content array, so it leaves the role run holding the empty result to the SDK and encodes only
// the runs before it; the error's sentence is a text like any other. Each request is the SDK's
// byte for byte, and the newest run's long text is spliced in either way.
func TestAnthropicEmptyToolResultsStayTheSDKs(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("excerpt <a> & \"b\" \u2028\n", 300)
	cases := []struct {
		name, success string
		encoded       int
	}{
		{name: "empty success", success: "", encoded: 2},
		{name: "blank success", success: " \n\t", encoded: 2},
		{name: "success with output", success: "contents", encoded: 4},
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
				req := callRequest(t, s, kind)
				req.History = []Message{
					{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "question " + long}}},
					{Role: Assistant, Blocks: []Block{
						{Kind: TextBlock, Text: "reading"},
						{Kind: ToolCallBlock, ToolCallID: "call_a", Name: "read", Input: json.RawMessage(`{}`)},
						{Kind: ToolCallBlock, ToolCallID: "call_b", Name: "read", Input: json.RawMessage(`{}`)},
					}},
					{Role: ToolRole, Blocks: []Block{
						{Kind: ToolResultBlock, ToolCallID: "call_a", Name: "read", Text: c.success},
						{Kind: ToolResultBlock, ToolCallID: "call_b", Name: "read", Text: " \n", IsError: true},
					}},
					{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "next"}}},
					{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: "answer"}}},
				}
				req.Input = []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "newest " + long}}}}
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
				if !bytes.Contains(got[0].body, []byte(`The tool reported an error without output.`)) {
					t.Fatalf("the SDK's request lacks the empty error's sentence")
				}
				if empty := bytes.Contains(got[0].body, []byte(`"content":[]`)); empty != (c.encoded == 2) {
					t.Fatalf("the SDK's request holds an empty content array: %t, want %t", empty, c.encoded == 2)
				}
				if cache.encoded != c.encoded || cache.spliced != 1 {
					t.Fatalf("%d role runs were encoded and %d texts spliced here, want %d and 1", cache.encoded, cache.spliced, c.encoded)
				}
			})
		}
	}
}

// A window of 32 steps split as the driver splits it, each a model turn with a tool call and a
// 64 KiB tool result: each call encodes again the run whose cache mark moved and reuses the runs
// before it. The cache then holds no bytes beyond its groups: replacing every group with a copy
// of its own frees nothing. Encoding all of a call's runs into one buffer would keep each dropped
// run's bytes behind the runs still reused, about one tool result a step.
//
// Not parallel: it reads the heap, which only this test may change while it does.
func TestAnthropicHistoryCacheHoldsOnlyItsGroups(t *testing.T) {
	s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
	req := callRequest(t, s, AnthropicMessages)
	output := strings.Repeat("tool output <line> & more\n", (64<<10)/26)
	var prefix RequestPrefix
	messages := []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "begin"}}}}
	for step := range 32 {
		id := fmt.Sprintf("call_%d", step)
		messages = append(messages,
			Message{Role: Assistant, Blocks: []Block{
				{Kind: TextBlock, Text: "reading"},
				{Kind: ToolCallBlock, ToolCallID: id, Name: "read", Input: json.RawMessage(`{"step":` + strconv.Itoa(step) + `}`)},
			}},
			Message{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: id, Name: "read", Text: output}}})
		// The history ends before the last model turn (reqctx.request).
		req.History, req.Input, req.Prefix = messages[:len(messages)-2], messages[len(messages)-2:], &prefix
		if r, err := Call(context.Background(), req); err != nil || r.Fault != "" {
			t.Fatalf("step %d: fault %s: %s, error %v", step, r.Fault, r.Detail, err)
		}
	}
	if prefix.encoded <= 32 || len(prefix.groups) < 32 {
		t.Fatalf("%d role runs encoded, %d groups cached: the window did not exercise the encoder", prefix.encoded, len(prefix.groups))
	}
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := heap()
	for i := range prefix.groups {
		prefix.groups[i].json = bytes.Clone(prefix.groups[i].json)
	}
	freed := before - heap()
	runtime.KeepAlive(&prefix)
	// The copies are the size of what they replace, so only bytes no group used can be freed. A
	// tool result is 64 KiB; the bound leaves room for the heap's own movement.
	if freed > 256<<10 {
		t.Fatalf("copying the cache's %d groups freed %d bytes that no group used", len(prefix.groups), freed)
	}
}

// The adapter trims the whitespace that ends a final assistant text, so spliceNewest leaves the
// model's texts in the SDK's prompt: a request whose newest run is the model's long text is the
// SDK's byte for byte, with nothing spliced.
func TestAnthropicSpliceLeavesTheModelsTextWhole(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		s := newStandInAnsweringEvery(t, reply{body: recording(t, claudeToolCalls)})
		req := callRequest(t, s, kind)
		req.History = []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "question " + strings.Repeat("q", 5000)}}}}
		req.Input = []Message{{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: strings.Repeat("an answer <b> & ", 400) + "  \n\t "}}}}
		var cache RequestPrefix
		for _, prefix := range []*RequestPrefix{nil, &cache} {
			req.Prefix = prefix
			if r, err := Call(context.Background(), req); err != nil || r.Fault != "" {
				t.Fatalf("%s: fault %s: %s, error %v", kind, r.Fault, r.Detail, err)
			}
		}
		got := s.requests()
		if len(got) != 2 {
			t.Fatalf("recorded %d requests, want 2", len(got))
		}
		sameRequest(t, got[1].body, got[0].body)
		if cache.encoded != 1 || cache.spliced != 0 {
			t.Fatalf("%s: %d runs encoded and %d texts spliced, want 1 and 0", kind, cache.encoded, cache.spliced)
		}
	}
}

// wireStringLen sizes each encoded run's buffer and the spliced texts' buffer before
// appendWireString writes into it, so the two agree: on each byte alone and between ASCII, on
// each rune at the edges of its encoded length, on invalid, overlong and truncated sequences,
// encoded surrogates, U+2028, U+2029 and U+FFFD. Were they ever to disagree, the buffer would
// grow and every text would still be sliced where it was written (spliceTexts).
func TestWireStringLenIsTheEncodedLength(t *testing.T) {
	t.Parallel()
	cases := []string{"", "plain", "\u2028\u2029\ufffd", "\xed\xa0\x80", "\xed\xbf\xbf", "\xf4\x90\x80\x80", "\xc0\xaf",
		"\xe2\x80", "\xf0\x9f\x9a", "é\xff", "\x00\x1f\x7f\"\\/<>&\b\f\n\r\t"}
	for b := range 256 {
		cases = append(cases, string([]byte{byte(b)}), "a"+string([]byte{byte(b)})+"z")
	}
	for _, r := range []rune{0x7f, 0x80, 0x7ff, 0x800, 0xd7ff, 0xe000, 0xffff, 0x10000, 0x10ffff} {
		cases = append(cases, string(r), string(r)+"\xff")
	}
	for _, s := range cases {
		if got, want := wireStringLen(s), len(appendWireString(nil, s)); got != want {
			t.Errorf("wireStringLen(%q) = %d, but appendWireString wrote %d bytes", s, got, want)
		}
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
