//go:build modellive && harnesslive

package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// These proofs require native items produced by the actual providers. With
// AGENTLOOP_LIVE_RECORD set, save the response streams to that directory.
func TestLiveCompactionAnthropic(t *testing.T) { liveCompaction(t, AnthropicMessages, "anthropic") }
func TestLiveCompactionOpenAI(t *testing.T)    { liveCompaction(t, OpenAIResponses, "openai") }

func liveCompaction(t *testing.T, kind Kind, label string) {
	t.Helper()
	base, keyFile, id := liveInputs(t, liveBaseURLEnv, liveKeyFileEnv, liveModelEnv)
	if dir := os.Getenv("AGENTLOOP_LIVE_RECORD"); dir != "" {
		base = recordLiveStreams(t, base, dir, label)
	}
	const word = "PLUM-IBIS-7349"
	tool := (&liveInventory{}).register()
	text := func(role Role, text string) Message {
		return Message{Role: role, Blocks: []Block{{Kind: TextBlock, Text: text}}}
	}
	history := make([]Message, 0, 40)
	for i := 1; i <= 10; i++ {
		item, callID := fmt.Sprintf("crate %d", i), fmt.Sprintf("call_inventory_%d", i)
		label := fmt.Sprintf("label-%d", i)
		if i == 1 {
			label = word
		}
		history = append(history,
			text(User, "Inventory "+item+" and remember its access label."),
			Message{Role: Assistant, Blocks: []Block{{Kind: ToolCallBlock, Name: tool.Name, ToolCallID: callID,
				Input: json.RawMessage(fmt.Sprintf(`{"item":%q}`, item))}}},
			Message{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, Name: tool.Name, ToolCallID: callID,
				Text: "Access label: " + label + ". " + strings.Repeat("The shipping manifest records the crate's inventory, shelf position, and inspection history. ", 5)}}},
			text(Assistant, "I have noted the inventory and access label for "+item+"."),
		)
	}
	req := CallRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: kind, BaseURL: liveBaseURL(base, kind), Token: fileToken(keyFile)},
			ID:       id, Price: livePrice,
		},
		System:       "Keep track of the warehouse's access labels and answer from the recorded inventory.",
		History:      history,
		Input:        []Message{text(User, "Confirm that the inventory log is ready. Do not call another tool.")},
		Tools:        []ToolSpec{{Name: tool.Name, Description: tool.Description, Schema: tool.Schema}},
		OutputTokens: 4096, Time: liveTime(t),
	}
	call := func(stage string) CallResult {
		t.Helper()
		result, err := Call(context.Background(), req)
		if err != nil || result.Fault != "" {
			t.Fatalf("%s: %v, fault %s (status %d): %s", stage, err, result.Fault, result.Status, result.Detail)
		}
		t.Logf("%s: requested %s, served %s, finish %s (raw %q), usage %+v",
			stage, id, result.Step.Model, result.Step.Finish, result.FinishRaw, result.Step.Usage)
		return result
	}
	call("inventory history")
	req.Compact = &CompactRequest{}
	if kind == OpenAIResponses {
		req.OutputTokens = OpenAICompactionMinOutputTokens
		req.ToolChoice = ToolChoice{Type: ToolChoiceRequired}
		req.Final = json.RawMessage(liveFinal)
	}
	compacted := call("compaction")
	block := onlyCompaction(t, compacted)
	switch kind {
	case AnthropicMessages:
		var raw struct{ Content, Signature string }
		if err := json.Unmarshal(block.Raw, &raw); err != nil || raw.Content == "" || raw.Signature == "" || compacted.FinishRaw != "compaction" {
			t.Fatalf("wanted a signed summary and compaction stop, got valid JSON=%t, %d summary bytes, %d signature bytes, stop %q",
				err == nil, len(raw.Content), len(raw.Signature), compacted.FinishRaw)
		}
	case OpenAIResponses:
		if block.ItemID == "" || block.Encrypted == "" {
			t.Fatal("the compaction item did not carry its id and encrypted content")
		}
	}

	req.Compact, req.OutputTokens = nil, 4096
	req.ToolChoice, req.Final = ToolChoice{}, nil
	req.History = []Message{{Role: Assistant, Blocks: []Block{block}}}
	req.Input = []Message{text(User, "What is the access label of crate 1? Reply with the exact label, nothing else.")}
	answer := call("replay")
	for _, block := range answer.Step.Blocks {
		if block.Kind == TextBlock && strings.Contains(block.Text, word) {
			t.Logf("replay recovered %s", word)
			return
		}
	}
	t.Fatalf("replay did not recover %s", word)
}

func recordLiveStreams(t *testing.T, base, dir, label string) string {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		t.Fatal("the live gateway base URL is not an HTTP endpoint")
	}
	target.Path = strings.TrimSuffix(strings.TrimRight(target.Path, "/"), "/v1")
	var count atomic.Int64
	server := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ModifyResponse: func(r *http.Response) error {
			media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if r.StatusCode != http.StatusOK || media != "text/event-stream" {
				return nil
			}
			path := filepath.Join(dir, fmt.Sprintf("compaction-%s-%d.sse", label, count.Add(1)))
			f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			r.Body = &recordedStream{Reader: io.TeeReader(r.Body, f), body: r.Body, file: f}
			return nil
		},
	})
	t.Cleanup(server.Close)
	return server.URL
}

type recordedStream struct {
	io.Reader
	body io.Closer
	file *os.File
}

func (s *recordedStream) Close() error { return errors.Join(s.body.Close(), s.file.Close()) }
