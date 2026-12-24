package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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

// summaryPieces is a summary request's text given as pieces, as reqctx gives it: labels, the
// window's long and short strings, an empty piece, and every escaped character class, valid UTF-8.
func summaryPieces() []string {
	odd := "quote \" backslash \\ <tag> & amp \u2028 \u2029 ctl \x01\x1f\x7f tab\t nl\n cr\r bs\b ff\f é 🚀 end"
	return []string{"The conversation to summarize:\n\nuser: ", strings.Repeat("an excerpt <output> & \"quoted\"\n", 400),
		"\n\nassistant called read(", `{"path":"a&b"}`, ")\n\n", "", "output of call_1: ", strings.Repeat(odd, 300),
		"\n\nassistant: ", odd, "\n\n"}
}

// summaryCall is the summary's call as reqctx makes it, through s on kind: the instructions as the
// system prompt, no tool, and one user message, the text given in blocks.
func summaryCall(t *testing.T, s *standIn, kind Kind, blocks ...Block) CallRequest {
	t.Helper()
	req := callRequest(t, s, kind)
	req.System, req.Tools = "You write the summary that replaces the earlier part of the conversation.", nil
	req.Input = []Message{{Role: User, Blocks: blocks}}
	return req
}

// summaryAnswer is a reply of kind the stand-in sends.
func summaryAnswer(t *testing.T, kind Kind) reply {
	switch kind {
	case AnthropicMessages, AzureAnthropic:
		return reply{body: recording(t, claudeToolCalls)}
	case OpenAIResponses:
		return reply{body: recording(t, gptToolCall)}
	}
	return answerCall(kind, "read")
}

// A text given as pieces sends the bytes the same text given whole sends, on each protocol the
// summary's call can take, with a request prefix and without, and again through the same prefix,
// as the next summary route of the same model sends it. On the Anthropic protocols, with a prefix,
// pieces that are each valid UTF-8 go by reference (spliceNewest), and the SDK never sees the text;
// a text whose pieces cut a character, or hold an invalid byte, is written out whole for the SDK,
// and so is the text on the other protocols, since the joined pieces would encode differently.
func TestATextGivenAsPiecesSendsTheBytesOfTheTextWhole(t *testing.T) {
	t.Parallel()
	pieces := summaryPieces()
	cut := slices.Concat(pieces[:3], []string{"\xe2\x80", "\xa8 a line separator cut between two pieces"}, pieces[3:])
	invalid := slices.Concat(pieces, []string{"an invalid byte \xff in a piece"})
	cases := []struct {
		name        string
		block       Block
		byReference bool
	}{
		{name: "valid pieces", block: Block{Kind: TextBlock, Pieces: pieces}, byReference: true},
		{name: "text then pieces", block: Block{Kind: TextBlock, Text: "a text before the pieces <&>\n", Pieces: pieces}, byReference: true},
		{name: "a character cut between pieces", block: Block{Kind: TextBlock, Pieces: cut}},
		{name: "an invalid byte", block: Block{Kind: TextBlock, Pieces: invalid}},
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIResponses, OpenAIChat} {
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newStandInAnsweringEvery(t, summaryAnswer(t, kind))
				whole := Block{Kind: TextBlock, Text: c.block.wholeText()}
				var cache RequestPrefix
				for _, call := range []struct {
					block  Block
					prefix *RequestPrefix
				}{{whole, nil}, {whole, new(RequestPrefix)}, {c.block, nil}, {c.block, &cache}, {c.block, &cache}} {
					req := summaryCall(t, s, kind, call.block)
					req.Prefix = call.prefix
					if r, err := Call(t.Context(), req); err != nil || r.Fault != "" {
						t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
					}
				}
				got := s.requests()
				if len(got) != 5 {
					t.Fatalf("recorded %d requests, want 5", len(got))
				}
				for i := 1; i < len(got); i++ {
					sameRequest(t, got[i].body, got[0].body)
				}
				byReference, want := c.byReference && anthropicKind(kind), 0
				if byReference {
					want = 1
				}
				if held := len(cache.pieces); held != want {
					t.Fatalf("the prefix holds %d texts given as pieces, want %d", held, want)
				}
				if byReference && cache.spliced != 2 {
					t.Fatalf("%d texts spliced over two calls, want 2", cache.spliced)
				}
			})
		}
	}
}

// A text given as pieces that the splice does not take out is written out whole, on both Anthropic
// protocols, and the request is the one the text given whole sends with no prefix: in the newest
// message of a request the prefix leaves to the SDK, as one holding more cache marks than the
// adapter keeps, where DoStream writes the token out (wholeTexts); and in a user message of the
// history, which a prefix encodes, where only the newest message's pieces go by reference. The
// token never reaches the provider.
func TestATextGivenAsPiecesIsWrittenOutWholeWhereNotSpliced(t *testing.T) {
	t.Parallel()
	pieces := Block{Kind: TextBlock, Pieces: summaryPieces()}
	whole := Block{Kind: TextBlock, Text: pieces.wholeText()}
	text := func(b Block) Message { return Message{Role: User, Blocks: []Block{b}} }
	answer := Message{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: "an answer"}}}
	cases := []struct {
		name           string
		history, input func(Block) []Message
		marks          func([]provider.Message)
	}{
		{
			name: "a request the prefix leaves to the SDK",
			history: func(Block) []Message {
				return []Message{text(Block{Kind: TextBlock, Text: "a question"}), answer, text(Block{Kind: TextBlock, Text: "another"}), answer}
			},
			input: func(b Block) []Message { return []Message{text(b)} },
			// A mark on every message: more than the adapter keeps, so prepare declines the request.
			marks: func(m []provider.Message) {
				for i := range m {
					markCache(m, i)
				}
			},
		},
		{
			name:    "a history message",
			history: func(b Block) []Message { return []Message{text(b), answer} },
			input:   func(Block) []Message { return []Message{text(Block{Kind: TextBlock, Text: "the newest question"})} },
		},
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newStandInAnsweringEvery(t, summaryAnswer(t, kind))
				var cache RequestPrefix
				for _, call := range []struct {
					block  Block
					prefix *RequestPrefix
				}{{whole, nil}, {pieces, &cache}} {
					req := summaryCall(t, s, kind)
					req.History, req.Input, req.Prefix, req.extraMarks = c.history(call.block), c.input(call.block), call.prefix, c.marks
					if r, err := Call(t.Context(), req); err != nil || r.Fault != "" {
						t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
					}
				}
				got := s.requests()
				if len(got) != 2 {
					t.Fatalf("recorded %d requests, want 2", len(got))
				}
				sameRequest(t, got[1].body, got[0].body)
				if bytes.Contains(got[1].body, []byte("agentloop-pieces-")) {
					t.Fatal("the request holds a token in place of a text given as pieces")
				}
			})
		}
	}
}

// Every resend of a text given as pieces sends the bytes the text given whole sends: the
// transport's retry after the provider answered 500; a second Call with the same request and
// prefix, as modelcall makes it on the next route; the same request with no prefix, as
// modelcall's history-refusal resend makes it (withoutOpaque); and the SDK's own resend, which
// calls DoStream again with the same options (retryWithExponentialBackoff, which agentloop turns
// off with WithMaxRetries(0)).
func TestATextGivenAsPiecesIsSentAgainByteForByte(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			overloaded := reply{status: http.StatusInternalServerError, headers: map[string]string{"Retry-After": "0"},
				body: []byte(`{"type":"error","error":{"type":"api_error","message":"overloaded"}}`)}
			answer := summaryAnswer(t, kind)
			s := newStandIn(t, overloaded, answer, overloaded, answer, answer, answer)
			pieces := Block{Kind: TextBlock, Pieces: summaryPieces()}
			var cache RequestPrefix
			for _, call := range []struct {
				block  Block
				prefix *RequestPrefix
			}{{Block{Kind: TextBlock, Text: pieces.wholeText()}, nil}, {pieces, &cache}, {pieces, &cache}, {pieces, nil}} {
				req := summaryCall(t, s, kind, call.block)
				req.Prefix = call.prefix
				if r, err := Call(t.Context(), req); err != nil || r.Fault != "" {
					t.Fatalf("fault %s: %s, error %v", r.Fault, r.Detail, err)
				}
			}
			got := s.attempts()
			if len(got) != 6 {
				t.Fatalf("the provider got %d requests, want 6: two calls each retried once, and two more", len(got))
			}
			for i := 1; i < len(got); i++ {
				sameRequest(t, got[i].body, got[0].body)
			}
			if cache.spliced != 2 {
				t.Fatalf("%d texts spliced, want 2: the two calls through the prefix, the retry reading the first's body again", cache.spliced)
			}
			whole, resent := streamTwice(t, kind, Block{Kind: TextBlock, Text: pieces.wholeText()}, nil), streamTwice(t, kind, pieces, new(RequestPrefix))
			for i, body := range append(whole, resent...) {
				if i > 0 {
					sameRequest(t, body, whole[0])
				}
			}
		})
	}
}

// streamTwice calls DoStream twice with the same options, as the SDK's resend does, for the one
// message block on kind, through prefix where it is not nil, and answers the bodies the provider got.
func streamTwice(t *testing.T, kind Kind, block Block, prefix *RequestPrefix) [][]byte {
	t.Helper()
	s := newStandInAnsweringEvery(t, summaryAnswer(t, kind))
	req := summaryCall(t, s, kind, block)
	req.System, req.Prefix = "", prefix
	if prefix != nil {
		prefix.resetFor(req)
	}
	c, err := newCaller(callSpec{model: req.Model, input: req.Input, outputTokens: req.OutputTokens, time: req.Time,
		base: req.base, blocks: true, prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	m := &callStreamModel{LanguageModel: c.model, transport: c.transport}
	if prefix != nil {
		field, shape := promptFormat(kind)
		m.prompt, m.skip = prefix.prepare(field, shape, c.messages, c.marked)
		m.pieces = prefix.pieces
	}
	opts := provider.CallOptions{Prompt: c.messages, MaxOutputTokens: &req.OutputTokens}
	for range 2 {
		result, err := m.DoStream(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		for range result.Stream {
		}
	}
	var bodies [][]byte
	for _, r := range s.requests() {
		bodies = append(bodies, r.body)
	}
	if len(bodies) != 2 {
		t.Fatalf("the provider got %d requests, want 2", len(bodies))
	}
	return bodies
}

// While the model answers, a Call holds a text given as pieces only in those pieces, which the
// caller holds anyway: no copy of the text, written out or encoded, is held once the request is
// sent. The provider reads the whole request and keeps none of it, then holds its answer back.
// Not parallel: it reads the heap, which only this test may change while it does.
func TestATextGivenAsPiecesIsNotHeldOnceSent(t *testing.T) {
	pieces := make([]string, 64)
	for i := range pieces {
		pieces[i] = strings.Repeat(fmt.Sprintf("piece %d <&> \"quoted\"\n", i), (128<<10)/24)
	}
	total := len(Block{Pieces: pieces}.wholeText())
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		// Each request's bytes read and its Content-Length.
		read := make(chan [2]int64)
		s := &standIn{}
		s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n, _ := io.Copy(io.Discard, r.Body)
			select {
			case read <- [2]int64{n, r.ContentLength}:
			case <-r.Context().Done():
			}
			<-r.Context().Done()
		}))
		t.Cleanup(s.server.Close)
		req := summaryCall(t, s, kind, Block{Kind: TextBlock, Pieces: pieces})
		// The call's bound ends a request the provider cannot read whole.
		req.Prefix, req.Time = new(RequestPrefix), 20*time.Second
		ctx, cancel := context.WithCancel(t.Context())
		before := heap()
		done := make(chan error, 1)
		go func() {
			r, err := Call(ctx, req)
			if err == nil && r.Fault != "" {
				err = fmt.Errorf("fault %s: %s", r.Fault, r.Detail)
			}
			done <- err
		}()
		var sent [2]int64
		select {
		case sent = <-read:
		case err := <-done:
			t.Fatalf("%s: the call ended before the provider read its request: %v", kind, err)
		}
		held := heap() - before
		cancel()
		<-done
		if sent[0] != sent[1] || sent[0] < int64(total) {
			t.Fatalf("%s: the provider read %d bytes of a %d-byte request that carries %d bytes of text", kind, sent[0], sent[1], total)
		}
		if held > int64(total)/16 {
			t.Fatalf("%s: while the model answers, the call holds %d bytes beside the %d bytes of its pieces", kind, held, total)
		}
		t.Logf("%s: while the model answers, the call holds %d bytes beside the %d bytes of its pieces", kind, held, total)
		runtime.KeepAlive(pieces)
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
