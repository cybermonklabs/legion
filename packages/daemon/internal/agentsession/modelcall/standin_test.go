package modelcall

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// standIn is an Anthropic Messages server that answers each request the way its test asks: a
// streamed reply, a stream cut part way, or an error status.
type standIn struct {
	server *httptest.Server
	answer func(w http.ResponseWriter)
	mu     sync.Mutex
	bodies [][]byte
}

func newStandIn(t *testing.T, answer func(w http.ResponseWriter)) *standIn {
	t.Helper()
	s := &standIn{answer: answer}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	s.server = &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()
		s.answer(w)
	})}}
	s.server.Start()
	t.Cleanup(s.server.Close)
	return s
}

func (s *standIn) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

type sse struct{ w http.ResponseWriter }

func (s sse) event(name string, data any) {
	encoded, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, encoded); err != nil {
		return
	}
	s.w.(http.Flusher).Flush()
}

func startStream(w http.ResponseWriter, model string) sse {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	s := sse{w}
	s.event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 12, "output_tokens": 1},
	}})
	return s
}

// textAndCall streams a text block and a bash tool call, ending on tool_use.
func textAndCall(model string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		s := startStream(w, model)
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "I will list the files."}})
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": map[string]any{}}})
		s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"command":"ls"}`}})
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1})
		s.event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 20}})
		s.event("message_stop", map[string]any{"type": "message_stop"})
	}
}

// stopsWith streams one text block and ends on reason, as a refusal or an overflow does.
func stopsWith(model, reason string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		s := startStream(w, model)
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "No."}})
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		s.event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 2}})
		s.event("message_stop", map[string]any{"type": "message_stop"})
	}
}

// cutMidReply starts a reply, streams part of its text, then drops the connection.
func cutMidReply(model string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		s := startStream(w, model)
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "Partial te"}})
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
}

// status answers code with an Anthropic error body.
func status(code int, kind, message string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
	}
}

// deployment is a table whose provider pN calls the Nth stand-in, each with a token file of its
// own, and routes is its route to each stand-in's model mN, in order.
func deployment(t *testing.T, standIns ...*standIn) (agentdef.Deployment, []Route) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := agentdef.Deployment{Providers: map[string]agentdef.Provider{}}
	var models []string
	for i, s := range standIns {
		name := fmt.Sprintf("p%d", i+1)
		d.Providers[name] = agentdef.Provider{API: agentloop.AnthropicMessages, BaseURL: s.server.URL, TokenFile: token,
			Account: "account-" + name, APIVersion: "2023-06-01"}
		models = append(models, fmt.Sprintf("%s/m%d", name, i+1))
	}
	routes, err := Routes(d, agentdef.Definition{Name: "worker", Models: models})
	if err != nil {
		t.Fatal(err)
	}
	return d, routes
}
