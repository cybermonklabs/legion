package judge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

func TestTheJudgesReplySchemaReachesTheModelWithReasonBeforeVerdict(t *testing.T) {
	for _, tc := range []struct {
		kind agentloop.Kind
		path []string
	}{
		{agentloop.OpenAIChat, []string{"response_format", "json_schema", "schema"}},
		{agentloop.AnthropicMessages, []string{"output_config", "format", "schema"}},
		{agentloop.AzureAnthropic, []string{"output_config", "format", "schema"}},
		{agentloop.OpenAIResponses, []string{"text", "format", "schema"}},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			answer := verdictReply(Grant, "The reason names the issue.")
			anthropic := proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{Text: answer}})
			var mu sync.Mutex
			var bodies [][]byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, body)
				mu.Unlock()
				switch tc.kind {
				case agentloop.AnthropicMessages, agentloop.AzureAnthropic:
					anthropic.Answer(w, r, proxyrulestest.Request{Method: r.Method, Body: string(body)})
				case agentloop.OpenAIChat:
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, chatStream(answer, chatTokens{prompt: 1, completion: 1}))
				case agentloop.OpenAIResponses:
					responseStream(w, answer)
				}
			}))
			defer server.Close()
			base := server.URL
			if tc.kind == agentloop.OpenAIResponses {
				base += "/v1"
			}
			model := Model{ID: testModel, Endpoint: agentloop.Endpoint{Kind: tc.kind, BaseURL: base, Token: func(context.Context) (string, error) { return "fixture-token", nil }}}
			verdict, _, _, err := model.Ask(t.Context(), tokenData())
			if err != nil || verdict.Word != Grant || verdict.Purpose != "ordinary" {
				t.Fatalf("Ask = %+v, %v", verdict, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 1 {
				t.Fatalf("provider calls = %d", len(bodies))
			}
			value := json.RawMessage(bodies[0])
			for _, key := range tc.path {
				var object map[string]json.RawMessage
				if err := json.Unmarshal(value, &object); err != nil {
					t.Fatal(err)
				}
				value = object[key]
				if value == nil {
					t.Fatalf("missing schema member %s", key)
				}
			}
			var schema struct {
				Properties json.RawMessage `json:"properties"`
				Required   []string        `json:"required"`
			}
			if err := json.Unmarshal(value, &schema); err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(bytes.NewReader(schema.Properties))
			if _, err := decoder.Token(); err != nil {
				t.Fatal(err)
			}
			var keys []string
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					t.Fatal(err)
				}
				keys = append(keys, key.(string))
				var skip json.RawMessage
				if err := decoder.Decode(&skip); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(keys, replyOrder) {
				t.Fatalf("schema properties = %v; want %v, so the reason and the purpose come before the verdict", keys, replyOrder)
			}
			if !slices.Equal(schema.Required, replyOrder) {
				t.Fatalf("required members = %v; want %v", schema.Required, replyOrder)
			}
			if bytes.Contains(bodies[0], []byte("cache_control")) || bytes.Contains(bodies[0], []byte("prompt_cache_breakpoint")) {
				t.Fatal("one-shot judge call carries cache marks")
			}
		})
	}
}

// replyOrder is the order of the members of the judge's reply: the reason, then the purpose, then
// the verdict, so the model says why and classifies the stated use before it decides.
var replyOrder = []string{"reason", "purpose", "verdict"}

// TestTheSystemPromptListsTheReplyMembersInTheSchemasOrder: the sentence of the system prompt
// that says what to answer with names the reply's members in the one order the schema sends.
func TestTheSystemPromptListsTheReplyMembersInTheSchemasOrder(t *testing.T) {
	const answer = "Answer with the required object and nothing else: "
	at := strings.Index(systemPrompt, answer)
	if at < 0 {
		t.Fatalf("the system prompt holds no sentence %q", answer)
	}
	sentence, last := systemPrompt[at+len(answer):], -1
	for _, member := range replyOrder {
		i := strings.Index(sentence, member+", ")
		if i <= last {
			t.Fatalf("the system prompt's answer sentence %q does not name %v in that order", sentence, replyOrder)
		}
		last = i
	}
}

// responseStream is the Responses API's complete text-item event sequence.
func responseStream(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	seq := 0
	event := func(name string, body map[string]any) {
		body["type"] = name
		body["sequence_number"] = seq
		seq++
		encoded, _ := json.Marshal(body)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
	}
	response := func(status string, output []any, usage any) map[string]any {
		return map[string]any{"id": "resp_fixture", "object": "response", "created_at": 1, "status": status, "model": testModel, "output": output, "usage": usage}
	}
	part := map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
	item := map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "status": "completed", "content": []any{part}}
	event("response.created", map[string]any{"response": response("in_progress", []any{}, nil)})
	event("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}})
	event("response.content_part.added", map[string]any{"item_id": "msg_fixture", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
	event("response.output_text.delta", map[string]any{"item_id": "msg_fixture", "output_index": 0, "content_index": 0, "delta": text, "logprobs": []any{}})
	event("response.output_text.done", map[string]any{"item_id": "msg_fixture", "output_index": 0, "content_index": 0, "text": text, "logprobs": []any{}})
	event("response.content_part.done", map[string]any{"item_id": "msg_fixture", "output_index": 0, "content_index": 0, "part": part})
	event("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	event("response.completed", map[string]any{"response": response("completed", []any{item}, map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2})})
}
