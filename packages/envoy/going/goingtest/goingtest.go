package goingtest

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
)

const defaultChunk = 8

type Reply struct {
	Text         string
	Final        *Final
	RefuseFormat bool
	ToolCalls    []ToolCall
	Chunk        int
	Pause        time.Duration
	Hold         <-chan struct{}
	HoldAfter    int
	Silent       bool
	Status       int
	Message      string
	RetryAfter   string
	Usage        json.RawMessage
}

type Final struct {
	Answer string
	Block  Block
}

type Block struct {
	Kind  string
	Title string
	Spec  string
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type Message struct {
	Role       string
	Content    string
	ToolCalls  []ToolCall
	ToolCallID string
}

type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type ReceivedRequest struct {
	Model          string
	Messages       []Message
	Tools          []Tool
	ResponseFormat json.RawMessage
	MaxTokens      int
	Authorization  string
	Path           string
	RawQuery       string
	Body           json.RawMessage
}

func (r ReceivedRequest) Structured() bool { return len(r.ResponseFormat) > 0 }

type Model struct {
	URL string

	replies []Reply

	mu        sync.Mutex
	requests  []ReceivedRequest
	abandoned int
}

func NewModel(t testing.TB, replies ...Reply) *Model {
	t.Helper()
	model := &Model{replies: replies}
	server := httptest.NewServer(http.HandlerFunc(model.serve))
	t.Cleanup(server.Close)
	model.URL = server.URL
	return model
}

func NewInProcessModel(replies ...Reply) (*Model, http.RoundTripper) {
	model := &Model{URL: "http://model.invalid", replies: replies}
	return model, modelTransport{model: model}
}

// NewStreamingInProcessModel is NewInProcessModel whose replies reach the caller piece by piece,
// as the model writes them, rather than whole once it has written them all, so a test can hold a
// caller that reads a reply while it is still coming.
func NewStreamingInProcessModel(replies ...Reply) (*Model, http.RoundTripper) {
	model := &Model{URL: "http://model.invalid", replies: replies}
	return model, streamingTransport{model: model}
}

type streamingTransport struct{ model *Model }

func (m streamingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	read, write := io.Pipe()
	w := &pipedResponse{header: http.Header{}, body: write, started: make(chan struct{})}
	go func() {
		if req.Body != nil {
			defer req.Body.Close()
		}
		m.model.serve(w, req)
		w.WriteHeader(http.StatusOK)
		_ = write.Close()
	}()
	select {
	case <-w.started:
	case <-req.Context().Done():
		_ = read.CloseWithError(req.Context().Err())
		return nil, req.Context().Err()
	}
	stop := context.AfterFunc(req.Context(), func() { _ = read.CloseWithError(req.Context().Err()) })
	return &http.Response{StatusCode: w.status, Header: w.header, Body: stoppedBody{read, stop}, Request: req}, nil
}

type pipedResponse struct {
	header  http.Header
	body    *io.PipeWriter
	status  int
	once    sync.Once
	started chan struct{}
}

func (w *pipedResponse) Header() http.Header { return w.header }

func (w *pipedResponse) WriteHeader(status int) {
	w.once.Do(func() {
		w.status = status
		close(w.started)
	})
}

func (w *pipedResponse) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}

func (w *pipedResponse) Flush() {}

type stoppedBody struct {
	*io.PipeReader
	stop func() bool
}

func (b stoppedBody) Close() error {
	b.stop()
	return b.PipeReader.Close()
}

type modelTransport struct{ model *Model }

func (m modelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	recorder := httptest.NewRecorder()
	m.model.serve(recorder, req)
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	resp := recorder.Result()
	resp.Request = req
	return resp, nil
}

func (m *Model) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func (m *Model) Requests() []ReceivedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]ReceivedRequest(nil), m.requests...)
}

func (m *Model) Abandoned() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.abandoned
}

func (m *Model) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body wireRequest
	_ = json.Unmarshal(raw, &body)
	received := ReceivedRequest{
		Model:          body.Model,
		Messages:       body.messages(),
		Tools:          body.tools(),
		ResponseFormat: body.ResponseFormat,
		MaxTokens:      body.MaxTokens,
		Authorization:  r.Header.Get("Authorization"),
		Path:           r.URL.Path,
		RawQuery:       r.URL.RawQuery,
		Body:           raw,
	}
	m.mu.Lock()
	m.requests = append(m.requests, received)
	call := len(m.requests)
	m.mu.Unlock()

	reply := Reply{}
	if len(m.replies) > 0 {
		reply = m.replies[min(call, len(m.replies))-1]
	}
	switch {
	case reply.Status != 0:
		if reply.RetryAfter != "" {
			w.Header().Set("Retry-After", reply.RetryAfter)
		}
		refuse(w, reply.Status, cmp.Or(reply.Message, "the model service refused this call"))
	case reply.RefuseFormat && received.Structured():
		refuse(w, http.StatusBadRequest, "response_format is not supported by this model")
	case reply.Silent:
		<-r.Context().Done()
	default:
		if !stream(r, w, reply, reply.content(received.Structured())) {
			m.mu.Lock()
			m.abandoned++
			m.mu.Unlock()
		}
	}
}

func refuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body, _ := json.Marshal(map[string]any{"error": map[string]any{
		"code": "simulated_failure", "type": "invalid_request_error", "message": message,
	}})
	_, _ = w.Write(body)
}

func (r Reply) content(structured bool) string {
	if r.Final == nil {
		return r.Text
	}
	if !structured {
		return r.Final.Answer
	}
	kind := r.Final.Block.Kind
	if kind == "" {
		kind = going.BlockNone
	}
	final := struct {
		Answer string `json:"answer"`
		Block  struct {
			Kind  string `json:"kind"`
			Title string `json:"title"`
			Spec  string `json:"spec"`
		} `json:"block"`
	}{Answer: r.Final.Answer}
	final.Block.Kind, final.Block.Title, final.Block.Spec = kind, r.Final.Block.Title, r.Final.Block.Spec
	out, _ := json.Marshal(final)
	return string(out)
}

func stream(r *http.Request, w http.ResponseWriter, reply Reply, content string) bool {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	control := http.NewResponseController(w)
	_ = control.Flush()
	chunk := reply.Chunk
	if chunk <= 0 {
		chunk = defaultChunk
	}
	wrote := false
	gone := false
	write := func(choice wireChoice) {
		if gone {
			return
		}
		if wrote && reply.Pause > 0 {
			select {
			case <-r.Context().Done():
			case <-time.After(reply.Pause):
			}
		}
		if r.Context().Err() != nil {
			gone = true
			return
		}
		wrote = true
		frame, _ := json.Marshal(wireFrame{
			ID: "chatcmpl-goingtest", Object: "chat.completion.chunk", Created: 1, Model: "goingtest",
			Choices: []wireChoice{choice},
		})
		_, _ = w.Write([]byte("data: " + string(frame) + "\n\n"))
		_ = control.Flush()
	}
	write(wireChoice{Delta: wireDelta{Role: "assistant"}})
	for index, piece := range pieces(content, chunk) {
		write(wireChoice{Delta: wireDelta{Content: piece}})
		if reply.Hold != nil && index+1 == reply.HoldAfter && !gone {
			select {
			case <-reply.Hold:
			case <-r.Context().Done():
			}
		}
	}
	for index, call := range reply.ToolCalls {
		arguments := pieces(call.Arguments, chunk)
		head := wireToolCallDelta{Index: index, ID: call.ID, Type: "function"}
		head.Function.Name = call.Name
		if len(arguments) > 0 {
			head.Function.Arguments = arguments[0]
		}
		write(wireChoice{Delta: wireDelta{ToolCalls: []wireToolCallDelta{head}}})
		for _, piece := range arguments[min(1, len(arguments)):] {
			tail := wireToolCallDelta{Index: index}
			tail.Function.Arguments = piece
			write(wireChoice{Delta: wireDelta{ToolCalls: []wireToolCallDelta{tail}}})
		}
	}
	finish := "stop"
	if len(reply.ToolCalls) > 0 {
		finish = "tool_calls"
	}
	write(wireChoice{FinishReason: &finish})
	if len(reply.Usage) > 0 && !gone && r.Context().Err() == nil {
		frame, _ := json.Marshal(wireFrame{
			ID: "chatcmpl-goingtest", Object: "chat.completion.chunk", Created: 1, Model: "goingtest",
			Choices: []wireChoice{}, Usage: reply.Usage,
		})
		_, _ = w.Write([]byte("data: " + string(frame) + "\n\n"))
	}
	if gone {
		return false
	}
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	_ = control.Flush()
	return true
}

func pieces(text string, size int) []string {
	runes := []rune(text)
	var out []string
	for start := 0; start < len(runes); start += size {
		out = append(out, string(runes[start:min(start+size, len(runes))]))
	}
	return out
}

type wireRequest struct {
	Model          string          `json:"model"`
	Stream         bool            `json:"stream"`
	Messages       []wireMessage   `json:"messages"`
	Tools          []wireTool      `json:"tools"`
	ResponseFormat json.RawMessage `json:"response_format"`
	MaxTokens      int             `json:"max_tokens"`
}

type wireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []wireToolCall  `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
}

func (m wireMessage) text() string {
	var whole string
	if json.Unmarshal(m.Content, &whole) == nil {
		return whole
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Content, &parts)
	var out strings.Builder
	for _, part := range parts {
		if part.Type == "text" {
			out.WriteString(part.Text)
		}
	}
	return out.String()
}

type wireToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireTool struct {
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

func (r wireRequest) messages() []Message {
	var messages []Message
	for _, message := range r.Messages {
		converted := Message{Role: message.Role, Content: message.text(), ToolCallID: message.ToolCallID}
		for _, call := range message.ToolCalls {
			converted.ToolCalls = append(converted.ToolCalls, ToolCall{
				ID:        call.ID,
				Name:      call.Function.Name,
				Arguments: call.Function.Arguments,
			})
		}
		messages = append(messages, converted)
	}
	return messages
}

func (r wireRequest) tools() []Tool {
	var tools []Tool
	for _, tool := range r.Tools {
		tools = append(tools, Tool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			Parameters:  tool.Function.Parameters,
		})
	}
	return tools
}

type wireFrame struct {
	ID      string          `json:"id"`
	Object  string          `json:"object"`
	Created int64           `json:"created"`
	Model   string          `json:"model"`
	Choices []wireChoice    `json:"choices"`
	Usage   json.RawMessage `json:"usage,omitempty"`
}

type wireChoice struct {
	Index        int       `json:"index"`
	Delta        wireDelta `json:"delta"`
	FinishReason *string   `json:"finish_reason"`
}

type wireDelta struct {
	Role      string              `json:"role,omitempty"`
	Content   string              `json:"content,omitempty"`
	ToolCalls []wireToolCallDelta `json:"tool_calls,omitempty"`
}

type wireToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}
