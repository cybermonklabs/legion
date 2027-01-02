//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const lateReply = "Standing by for the daemon's next task: the legion tool has answered."

const handoffReportMarker = "Task report identity: "

type handoffReportIdentity struct {
	Run          string `json:"run"`
	Launch       int    `json:"launch"`
	BindingID    string `json:"binding_id"`
	AfterReceipt string `json:"after_receipt,omitempty"`
	Phase        string `json:"phase"`
	Branch       string `json:"branch,omitempty"`
}

func taskReportIdentity(t *testing.T, task string) (*handoffReportIdentity, string) {
	t.Helper()
	var binding *handoffReportIdentity
	var carried string
	for line := range strings.SplitSeq(task, "\n") {
		if text, ok := strings.CutPrefix(strings.TrimSpace(line), handoffReportMarker); ok {
			if binding != nil {
				t.Fatal("one task contained multiple report identities")
			}
			var got handoffReportIdentity
			if err := json.Unmarshal([]byte(text), &got); err != nil || got.Run == "" || got.Launch <= 0 || got.BindingID == "" || got.Phase == "" {
				t.Fatalf("the delivered task did not carry a complete report identity: %v", err)
			}
			binding, carried = &got, text
		}
	}
	return binding, carried
}

func handoffTaskReport(t *testing.T, call *paneCall) *handoffReportIdentity {
	t.Helper()
	binding, carried := taskReportIdentity(t, call.task)
	if binding != nil {
		call.input["task_report"] = json.RawMessage(carried)
	}
	return binding
}

type completionStandin struct {
	*modelStandin
	harness runtime.Backend

	mu          sync.Mutex
	armed, made []*paneCall
	calls       int
}

type paneCall struct {
	pane    *completionStandin
	marker  string
	input   map[string]any
	id      string
	tool    string
	search  string
	refused chan string
	held    chan struct{}
	again   bool
	release func()
	reach   func()
	reached chan struct{}
	task    string
	result  chan toolResult
	next    *paneCall
}

type toolResult struct {
	text    string
	isError bool
}

func newCompletionStandin(t *testing.T, name string, harness runtime.Backend) *completionStandin {
	t.Helper()
	s := &completionStandin{modelStandin: &modelStandin{name: name}, harness: harness}
	s.serve(t, s)
	return s
}

func (s *completionStandin) arm(marker string, input map[string]any, held bool) *paneCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.newCall(marker, input, held)
	s.armed = append(s.armed, call)
	return call
}

func (c *paneCall) then(input map[string]any, held bool) *paneCall {
	s := c.pane
	s.mu.Lock()
	defer s.mu.Unlock()
	c.next = s.newCall(c.marker, input, held)
	return c.next
}

func (s *completionStandin) newCall(marker string, input map[string]any, held bool) *paneCall {
	s.calls++
	reached := make(chan struct{})
	call := &paneCall{
		pane: s, marker: marker, input: input, id: fmt.Sprintf("toolu_%s_%d", s.name, s.calls),
		release: func() {}, reach: sync.OnceFunc(func() { close(reached) }), reached: reached, result: make(chan toolResult, 1), refused: make(chan string, 1),
	}
	if held {
		hold := make(chan struct{})
		var once sync.Once
		call.held, call.release = hold, func() { once.Do(func() { close(hold) }) }
	}
	return call
}

func (s *completionStandin) goOn(call *paneCall) *paneCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := call.next
	if next == nil || slices.Contains(s.made, next) {
		return nil
	}
	next.tool, next.task = call.tool, call.task
	s.made = append(s.made, next)
	next.reach()
	return next
}

func (c *paneCall) awaitReached(t *testing.T, within time.Duration) string {
	t.Helper()
	select {
	case <-c.reached:
		for line := range strings.SplitSeq(c.task, "\n") {
			if strings.Contains(line, c.marker) {
				return line
			}
		}
		return c.task
	case <-time.After(within):
		t.Fatalf("no turn whose task carries %q reached the stand-in %s within %s; %s", c.marker, c.pane.name, within, c.pane.lastRequest())
		return ""
	}
}

func (s *completionStandin) lastRequest() string {
	s.modelStandin.mu.Lock()
	defer s.modelStandin.mu.Unlock()
	if len(s.requests) == 0 {
		return "it was asked nothing"
	}
	var request messagesRequest
	if err := json.Unmarshal([]byte(s.requests[len(s.requests)-1]), &request); err != nil {
		return fmt.Sprintf("it answered %d requests, the last of them no Messages request (%v)", len(s.requests), err)
	}
	tools := offeredNames(request.Tools)
	turn := turnOf(request)
	types := make([]string, 0, len(turn))
	for _, block := range turn {
		types = append(types, block.Type)
	}
	return fmt.Sprintf("it answered %d requests, the last offering tools %v with %d messages, whose turn holds blocks %v and the text %q",
		len(s.requests), tools, len(request.Messages), types, blocksText(turn))
}

func (c *paneCall) awaitResult(t *testing.T, within time.Duration) toolResult {
	t.Helper()
	select {
	case result := <-c.result:
		return result
	case refused := <-c.refused:
		t.Fatalf("the pane's turn could not make its legion call %s: %s", c.id, refused)
		return toolResult{}
	case <-time.After(within):
		t.Fatalf("the pane sent no result of its legion call %s within %s", c.id, within)
		return toolResult{}
	}
}

func (s *completionStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, ok := s.take(w, req)
	if !ok {
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	if isSideQuestion(body) {
		streamAnthropicText(w, s.name, "PROCEEDING")
		return
	}
	var request messagesRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil || len(request.Messages) == 0 {
		streamAnthropicText(w, s.name, lateReply)
		return
	}
	turn := turnOf(request)
	if call, result, answered := s.resultIn(turn); answered {
		select {
		case call.result <- result:
		default:
		}
		if next := s.goOn(call); next != nil {
			s.makeCall(w, req, next)
			return
		}
		streamAnthropicText(w, s.name, lateReply)
		return
	}
	if call, search, searched := s.searchedIn(request, turn); searched {
		if call.tool == "" {
			select {
			case call.refused <- fmt.Sprintf("its ToolSearch call %s was answered (error %t) %s, and the next request still offers only tools %v",
				call.search, search.IsError, search.Content, offeredNames(request.Tools)):
			default:
			}
			streamAnthropicText(w, s.name, lateReply)
			return
		}
		s.makeCall(w, req, call)
		return
	}
	if call, deferred := s.callFor(request, turn); call != nil {
		call.reach()
		if deferred != "" {
			streamAnthropicToolUse(w, s.name, call.search, claudeToolSearch, map[string]any{"query": "select:" + deferred})
			return
		}
		s.makeCall(w, req, call)
		return
	}
	streamAnthropicText(w, s.name, lateReply)
}

func (s *completionStandin) makeCall(w http.ResponseWriter, req *http.Request, call *paneCall) {
	if call.held != nil {
		select {
		case <-call.held:
		case <-req.Context().Done():
			return
		}
	}
	if call.again {
		s.mu.Lock()
		s.armed = slices.DeleteFunc(s.armed, func(armed *paneCall) bool { return armed == call })
		s.mu.Unlock()
	}
	streamAnthropicToolUse(w, s.name, call.id, call.tool, call.input)
}

func (s *completionStandin) resultIn(turn []requestBlock) (*paneCall, toolResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, block := range turn {
		if block.Type != "tool_result" {
			continue
		}
		for _, call := range s.made {
			if call.id == block.ToolUseID {
				return call, toolResult{text: blocksText(contentBlocks(block.Content)), isError: block.IsError}, true
			}
		}
	}
	return nil, toolResult{}, false
}

func (s *completionStandin) searchedIn(request messagesRequest, turn []requestBlock) (*paneCall, requestBlock, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, block := range turn {
		if block.Type != "tool_result" {
			continue
		}
		for _, call := range s.made {
			if call.search != "" && call.search == block.ToolUseID {
				if at := s.legionAt(request); at >= 0 {
					call.tool = request.Tools[at].Name
				}
				return call, block, true
			}
		}
	}
	return nil, requestBlock{}, false
}

const (
	claudeToolSearch    = "ToolSearch"
	claudeDeferredTools = "The following deferred tools are now available via ToolSearch."
)

func (s *completionStandin) callFor(request messagesRequest, turn []requestBlock) (*paneCall, string) {
	if slices.ContainsFunc(turn, func(block requestBlock) bool { return block.Type == "tool_result" }) {
		return nil, ""
	}
	at := s.legionAt(request)
	if at < 0 && s.harness != runtime.BackendClaude {
		return nil, ""
	}
	text := blocksText(turn)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, call := range s.armed {
		if !strings.Contains(text, call.marker) {
			continue
		}
		deferred := ""
		if at < 0 {
			if deferred = deferredLegion(request); deferred == "" {
				return nil, ""
			}
		}
		if !call.again {
			s.armed = slices.Delete(s.armed, i, i+1)
		}
		if !slices.Contains(s.made, call) {
			s.made = append(s.made, call)
			call.task = text
		}
		if at >= 0 {
			call.tool = request.Tools[at].Name
		} else {
			call.search = call.id + "_search"
		}
		return call, deferred
	}
	return nil, ""
}

func (s *completionStandin) legionAt(request messagesRequest) int {
	names := ompTools[2]
	if s.harness == runtime.BackendClaude {
		names = claudeTools[2]
	}
	return slices.IndexFunc(request.Tools, func(tool offeredTool) bool {
		return slices.Contains(names, strings.TrimLeft(tool.Name, "_"))
	})
}

func deferredLegion(request messagesRequest) string {
	if !slices.ContainsFunc(request.Tools, func(tool offeredTool) bool { return tool.Name == claudeToolSearch }) {
		return ""
	}
	var blocks []requestBlock
	for _, message := range request.Messages {
		blocks = append(blocks, contentBlocks(message.Content)...)
	}
	_, listed, found := strings.Cut(blocksText(blocks), claudeDeferredTools)
	if !found {
		return ""
	}
	_, listed, _ = strings.Cut(listed, "\n")
	for line := range strings.SplitSeq(listed, "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			break
		}
		if slices.Contains(claudeTools[2], name) {
			return name
		}
	}
	return ""
}

type messagesRequest struct {
	Tools    []offeredTool `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

type offeredTool struct {
	Name string `json:"name"`
}

func offeredNames(tools []offeredTool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func turnOf(request messagesRequest) []requestBlock {
	start := 0
	for i, message := range request.Messages {
		if message.Role == "assistant" {
			start = i + 1
		}
	}
	var turn []requestBlock
	for _, message := range request.Messages[start:] {
		turn = append(turn, contentBlocks(message.Content)...)
	}
	return turn
}

type requestBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func contentBlocks(raw json.RawMessage) []requestBlock {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []requestBlock{{Type: "text", Text: text}}
	}
	var blocks []requestBlock
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}

func blocksText(blocks []requestBlock) string {
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}
