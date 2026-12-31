package going_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/going"
)

type proseBody struct {
	MaxTokens    int `json:"max_tokens"`
	OutputConfig struct {
		Effort string `json:"effort"`
	} `json:"output_config"`
}

func proseReply(stopReason, text string) []byte {
	var out bytes.Buffer
	event := func(name string, data map[string]any) {
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", name, encoded)
	}
	usage := map[string]any{"input_tokens": 9, "output_tokens": 5, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_standin", "type": "message", "role": "assistant", "model": "claude-sonnet-4-6", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": usage,
	}})
	event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": usage})
	event("message_stop", map[string]any{"type": "message_stop"})
	return out.Bytes()
}

func proseAnswerer(t *testing.T, stopReason string) (*going.Answerer, <-chan proseBody) {
	t.Helper()
	sent := make(chan proseBody, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		var body proseBody
		if err == nil {
			err = json.Unmarshal(raw, &body)
		}
		if err != nil {
			t.Errorf("read the call to the model: %v: %s", err, raw)
		}
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(proseReply(stopReason, "The ferry leaves at nine."))
	}))
	t.Cleanup(model.Close)
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: agentloop.Model{ID: "claude-sonnet-4-6", Effort: "off",
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: model.URL,
			Token: func(context.Context) (string, error) { return "test-key", nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	return answerer, sent
}

// TestProseAsksTheModelForTheBoundItIsGiven writes an answer at the bound of each level of R10
// and reads the call: its output tokens and its reasoning effort are the bound's, not the model
// group's.
func TestProseAsksTheModelForTheBoundItIsGiven(t *testing.T) {
	t.Parallel()
	for _, bound := range []going.Bound{{OutputTokens: 4000, Effort: "low"}, {OutputTokens: 8000, Effort: "medium"}, {OutputTokens: 16000, Effort: "high"}} {
		t.Run(bound.Effort, func(t *testing.T) {
			t.Parallel()
			answerer, sent := proseAnswerer(t, "end_turn")
			written, err := answerer.Prose(t.Context(), bound, "Answer the question.", "when does the ferry leave", func(string) error { return nil })
			if err != nil || written.Words != "The ferry leaves at nine." {
				t.Fatalf("the answer was %q, %v; want the model's words", written.Words, err)
			}
			if body := <-sent; body.MaxTokens != bound.OutputTokens || body.OutputConfig.Effort != bound.Effort {
				t.Fatalf("the call asked for %d output tokens at %q effort; want %d at %q", body.MaxTokens, body.OutputConfig.Effort, bound.OutputTokens, bound.Effort)
			}
		})
	}
}

// TestProseCutAtItsOutputTokensIsALengthFault reads an answer the model cut at the call's output
// tokens as a length fault, never as a whole answer.
func TestProseCutAtItsOutputTokensIsALengthFault(t *testing.T) {
	t.Parallel()
	answerer, _ := proseAnswerer(t, "max_tokens")
	written, err := answerer.Prose(t.Context(), going.Bound{OutputTokens: 4000, Effort: "low"}, "Answer the question.",
		"when does the ferry leave", func(string) error { return nil })
	var fault going.ProseFault
	if !errors.As(err, &fault) || fault.Fault != agentloop.FaultLength || written.Words != "" {
		t.Fatalf("an answer cut at its output tokens answered %q, %v; want no words and a %s fault", written.Words, err, agentloop.FaultLength)
	}
}

func TestProseCutOffByItsLengthIsAFaultAndNotAnAnswer(t *testing.T) {
	for _, fault := range []agentloop.Fault{"", agentloop.FaultLength, agentloop.FaultTime} {
		answerer, err := going.NewAnswerer(going.AnswererConfig{
			Model: agentloop.Model{ID: "test", Endpoint: agentloop.Endpoint{BaseURL: "http://unused", Token: func(context.Context) (string, error) { return "test", nil }}},
			Loop: func(context.Context, agentloop.Request) (agentloop.Result, error) {
				return agentloop.Result{Fault: fault, Text: "The deployment is safe"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		written, err := answerer.Prose(t.Context(), going.Bound{OutputTokens: 4000, Effort: "low"}, "system", "input", func(string) error { return nil })
		text := written.Words
		var said going.ProseFault
		if fault == "" {
			if err != nil || text != "The deployment is safe" {
				t.Errorf("a whole answer is %q with %v", text, err)
			}
			continue
		}
		if !errors.As(err, &said) || said.Fault != fault || text != "" {
			t.Errorf("a model fault of %q answers %q with %v, want that fault", fault, text, err)
		}
	}
}
