package anthropicsdk

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLongStreamBuildsNativeTextWithoutCopyingEveryPrefix(t *testing.T) {
	const n = 256
	chunk := strings.Repeat("abcd", 256)
	start := json.RawMessage(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"start: ","provider_extension":"unchanged"}}`)
	delta := json.RawMessage(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + chunk + `"}}`)
	stop := json.RawMessage(`{"type":"content_block_stop","index":0}`)
	add := func(c *content, raw json.RawMessage) {
		if err := c.Add(raw); err != nil {
			panic(err)
		}
	}
	collect := func() []json.RawMessage {
		var c content
		add(&c, start)
		for range n {
			add(&c, delta)
		}
		add(&c, stop)
		return c.Blocks()
	}
	blocks := collect()
	var got struct {
		Text      string `json:"text"`
		Extension string `json:"provider_extension"`
	}
	if len(blocks) != 1 {
		t.Fatalf("got %d native content blocks, want one", len(blocks))
	}
	if err := json.Unmarshal(blocks[0], &got); err != nil {
		t.Fatal(err)
	}
	if got.Text != "start: "+strings.Repeat(chunk, n) || got.Extension != "unchanged" {
		t.Fatal("assembled text or the provider's original content-block extension changed")
	}
	measure := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			_ = collect()
		}
	})
	if got := measure.AllocedBytesPerOp(); got > 8<<20 {
		t.Fatalf("assembling 256 KiB of streamed text allocated %d bytes; want at most 8 MiB", got)
	}
}

func TestInterleavedNativeThinkingKeepsItsSignature(t *testing.T) {
	var c content
	for _, event := range []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"first ","signature":""}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"second "}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"ok"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"third"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque-signature"}}`,
		`{"type":"message_stop"}`,
	} {
		if err := c.Add(json.RawMessage(event)); err != nil {
			t.Fatal(err)
		}
	}
	blocks := c.Blocks()
	if len(blocks) != 2 {
		t.Fatalf("got %d content blocks, want two", len(blocks))
	}
	want := []string{
		`{"type":"thinking","thinking":"first second third","signature":"opaque-signature"}`,
		`{"type":"text","text":"ok"}`,
	}
	for i, block := range blocks {
		if string(block) != want[i] {
			t.Errorf("block %d: got %s, want %s", i, block, want[i])
		}
	}
}
