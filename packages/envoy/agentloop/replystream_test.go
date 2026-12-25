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
	"strings"
	"testing"
	"time"
)

// a40Reply is the A40 load's first model reply as an Anthropic stream: a thinking block and a text
// block of 32 deltas of 1 KiB each, then a tool call. Up to the end of the text, the second, is
// what the A40 load's second-stream gate holds each turn at.
func a40Reply() (events []json.RawMessage, sse []byte, textEnd int) {
	var b bytes.Buffer
	send := func(payload map[string]any) {
		event, _ := json.Marshal(payload)
		events = append(events, event)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", payload["type"], event)
	}
	kib := func(i int) string { return strings.Repeat(fmt.Sprintf("word%d ", i%10), 1024/6+1)[:1024] }
	delta := func(index int, kind, key, value string) {
		send(map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": kind, key: value}})
	}
	send(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "model": "mock-model", "role": "assistant",
		"type": "message", "content": []any{}, "usage": map[string]int{"input_tokens": 100, "output_tokens": 1}}})
	send(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}})
	for i := range 32 {
		delta(0, "thinking_delta", "thinking", kib(i))
	}
	delta(0, "signature_delta", "signature", "cHJvZmlsZS10ZXN0")
	send(map[string]any{"type": "content_block_stop", "index": 0})
	send(map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "text", "text": ""}})
	for i := range 32 {
		delta(1, "text_delta", "text", kib(i))
	}
	textEnd = b.Len()
	send(map[string]any{"type": "content_block_stop", "index": 1})
	send(map[string]any{"type": "content_block_start", "index": 2, "content_block": map[string]any{"type": "tool_use", "name": "bash", "id": "toolu_a40", "input": map[string]any{}}})
	delta(2, "input_json_delta", "partial_json", `{"command":"ls"}`)
	send(map[string]any{"type": "content_block_stop", "index": 2})
	send(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 8192}})
	send(map[string]any{"type": "message_stop"})
	return events, b.Bytes(), textEnd
}

// countedContent counts the events read into its content blocks.
type countedContent struct {
	AnthropicContent
	read int
}

func (c *countedContent) Add(event json.RawMessage) error {
	c.read++
	return c.AnthropicContent.Add(event)
}

// While an Anthropic call streams, its events are kept once, as they came (Step.Wire), and none is
// read into content blocks: those are built from the kept events once the stream has ended, the
// same blocks, byte for byte, as reading each event as it came builds.
func TestAnAnthropicCallBuildsItsContentBlocksOnceItsStreamEnds(t *testing.T) {
	t.Parallel()
	events, _, _ := a40Reply()
	want := anthropicSDK().Content()
	for _, event := range events {
		if err := want.Add(event); err != nil {
			t.Fatal(err)
		}
	}
	content := &countedContent{AnthropicContent: anthropicSDK().Content()}
	c := &caller{raw: true, kind: AnthropicMessages, calls: []rawCall{{content: content}}}
	for _, event := range events {
		c.readRaw(event)
	}
	if content.read != 0 {
		t.Fatalf("%d of the stream's %d events were read into content blocks while it streamed", content.read, len(events))
	}
	steps := []Step{{}}
	c.native(steps)
	if content.read != len(events) || len(steps[0].Wire) != len(events) {
		t.Fatalf("the blocks were built from %d events, the step kept %d, of %d", content.read, len(steps[0].Wire), len(events))
	}
	got, blocks := steps[0].Native, want.Blocks()
	if len(got) != len(blocks) {
		t.Fatalf("%d blocks, want %d", len(got), len(blocks))
	}
	for i := range got {
		if !bytes.Equal(got[i], blocks[i]) {
			t.Fatalf("block %d differs:\n%s\nwant\n%s", i, got[i], blocks[i])
		}
	}
	c.native(steps)
	if content.read != len(events) {
		t.Fatalf("asked again, the blocks read %d events, want each of the %d once", content.read, len(events))
	}
}

// An Anthropic call whose stream carried an event its content blocks cannot be built from (a delta
// to a block that never started) is a provider error, though the blocks are built only once the
// stream has ended.
func TestAnAnthropicCallWithAnUnreadableEventIsAProviderError(t *testing.T) {
	t.Parallel()
	_, sse, textEnd := a40Reply()
	bad := []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":7,\"delta\":{\"type\":\"text_delta\",\"text\":\"x\"}}\n\n")
	body := append(append(append([]byte(nil), sse[:textEnd]...), bad...), sse[textEnd:]...)
	s := newStandInAnsweringEvery(t, reply{body: body})
	r, err := Call(t.Context(), callRequest(t, s, AnthropicMessages))
	if err != nil {
		t.Fatal(err)
	}
	if r.Fault != FaultProviderError || !strings.Contains(r.Detail, "content blocks could not be read") {
		t.Fatalf("fault %q: %s; want a provider error for content blocks that could not be read", r.Fault, r.Detail)
	}
}

// While an Anthropic call streams, what it holds for each call is what the SDK holds and the events
// it keeps, and no content blocks beside them: n calls held at the A40 second-stream point (the
// thinking done, 32 KiB of text in) hold under 6.25 times the stream's bytes each: 5.07 to 5.54 in
// five runs, where building the blocks as the events came held 7.30. Not parallel: it reads the heap.
func TestAStreamingAnthropicCallHoldsNoContentBlocks(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	_, sse, textEnd := a40Reply()
	part := sse[:textEnd]
	const n = 16
	reached := make(chan struct{}, n+1)
	s := &standIn{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(part)
		_ = http.NewResponseController(w).Flush()
		reached <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(s.server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{}, n+1)
	start := func() {
		req := callRequest(t, s, AnthropicMessages)
		req.Prefix, req.Time = new(RequestPrefix), 30*time.Second
		go func() {
			_, _ = Call(ctx, req)
			done <- struct{}{}
		}()
	}
	// One call first, so what every call shares is in the heap before it is read.
	start()
	<-reached
	before := heap()
	for range n {
		start()
	}
	for range n {
		<-reached
	}
	// The SDK reads the stream after the server wrote it: let it reach the point it waits at.
	time.Sleep(300 * time.Millisecond)
	held := float64(heap()-before) / n
	cancel()
	for range n + 1 {
		<-done
	}
	t.Logf("%d Anthropic calls streaming: %.1f KiB each, %.2f times the %d bytes the stream sent so far", n, held/1024, held/float64(len(part)), len(part))
	if held > 6.25*float64(len(part)) {
		t.Fatalf("each streaming call holds %.0f bytes, over 6.25 times the %d bytes its stream sent", held, len(part))
	}
}
