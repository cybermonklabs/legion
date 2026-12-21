package answerloop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// webSearchToolsFunc opens each answer's web_search tool with a function of the test's own.
type webSearchToolsFunc func(question string) (answer.WebSearch, error)

func (f webSearchToolsFunc) Open(question string) (answer.WebSearch, error) { return f(question) }

// anthropicStandIn is the Anthropic Messages endpoint every model call goes to, the agent's own
// session's, an answer's and its web searches': it answers each request with the next of its
// replies, a model call an event stream and a search a Messages response, and records each
// request's body. A token count and a model listing are answered and not recorded: neither is a
// model call.
type anthropicStandIn struct {
	*httptest.Server
	mu      sync.Mutex
	replies []string
	bodies  []string
}

func newAnthropicStandIn(t *testing.T, replies ...string) *anthropicStandIn {
	s := &anthropicStandIn{replies: replies}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
			return
		case r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		s.mu.Lock()
		s.bodies = append(s.bodies, string(body))
		if len(s.replies) == 0 {
			s.mu.Unlock()
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"no more replies"}}`, http.StatusBadRequest)
			return
		}
		next := s.replies[0]
		s.replies = s.replies[1:]
		s.mu.Unlock()
		if strings.HasPrefix(next, "event: ") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, next)
	}))
	t.Cleanup(s.Close)
	return s
}

// requestBodies are the bodies of the model calls and searches the stand-in got so far.
func (s *anthropicStandIn) requestBodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bodies)
}

// requestToolNames are the names of the tools a Messages request offers the model, sorted.
func requestToolNames(t *testing.T, body string) []string {
	t.Helper()
	var request struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("decode a model request: %v", err)
	}
	names := []string{}
	for _, tool := range request.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// anthropicEvents is the event stream of one Messages call whose one content block is block (a
// text block or a tool_use block), stopping for stopReason, with input and output its tokens.
func anthropicEvents(stopReason string, input, output int, block map[string]any) string {
	return a14AnthropicEvents(stopReason, input, output, 0, block)
}

func a14AnthropicEvents(stopReason string, input, output, cacheWrite int, block map[string]any) string {
	var b bytes.Buffer
	event := func(name string, v map[string]any) {
		encoded, _ := json.Marshal(v)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", name, encoded)
	}
	usage := map[string]any{"input_tokens": input, "output_tokens": output, "cache_creation_input_tokens": cacheWrite, "cache_read_input_tokens": 0}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_standin", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": usage,
	}})
	switch block["type"] {
	case "text":
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": block["text"]}})
	case "tool_use":
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}})
		input, _ := json.Marshal(block["input"])
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
	}
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": usage})
	event("message_stop", map[string]any{"type": "message_stop"})
	return b.String()
}

// An answer whose model calls web_search posts its reply as any answer does, the real engine on
// the pinned Oh My Pi and the real web_search tool against a stand-in Anthropic endpoint: the loop
// opens the answer's web_search tool for the question and hands it to the engine beside gh, the
// model is offered it, the search is recorded as the question's web_search call, and the day's
// spend holds the answer's whole cost, its model calls' tokens and its search's, tokens and fee. A
// loop with no web_search tool, a daemon whose answers configures none, hands the engine none.
func TestAnAnswerThatCallsWebSearchPostsItsReplyAndTheDaysSpendHoldsTheFee(t *testing.T) {
	search, err := json.Marshal(map[string]any{
		"id": "msg_search", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn",
		"content": []any{
			map[string]any{"type": "server_tool_use", "id": "srvtoolu_1", "name": "web_search", "input": map[string]any{"query": "when do plums ripen"}},
			map[string]any{"type": "web_search_tool_result", "tool_use_id": "srvtoolu_1", "content": []any{
				map[string]any{"type": "web_search_result", "url": "https://example.org/plums", "title": "Plums", "encrypted_content": "Eq"},
			}},
			map[string]any{"type": "text", "text": "Plums ripen in August.", "citations": []any{
				map[string]any{"type": "web_search_result_location", "url": "https://example.org/plums", "cited_text": "August"},
			}},
		},
		"usage": map[string]any{"input_tokens": 1000, "output_tokens": 200, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	const reply = "Plums ripen in August, says https://example.org/plums."
	r := newEngineRig(t, agentNoted,
		a14AnthropicEvents("tool_use", 10, 20, 80, map[string]any{"type": "tool_use", "id": "toolu_1", "name": "web_search", "input": map[string]any{"query": "when do plums ripen"}}),
		string(search),
		anthropicEvents("tool_use", 3, 15, map[string]any{"type": "tool_use", "id": "toolu_2", "name": "reply",
			"input": map[string]any{"kind": "answered", "text": reply, "needs": ""}}),
	)
	var opened []string
	var daemonLog bytes.Buffer
	r.cfg.Log = slog.New(slog.NewJSONHandler(&daemonLog, nil))
	r.cfg.WebSearchTools = webSearchToolsFunc(func(question string) (answer.WebSearch, error) {
		opened = append(opened, question)
		return websearch.Open(websearch.Host{
			Endpoint: r.anthropic, Model: standInModel, Price: standInPrice, PricePerSearch: 0.01, Bounds: r.cfg.Answers.Bounds,
			Calls: r.st, Log: slog.New(slog.DiscardHandler), Now: time.Now,
		}, question)
	})
	r.restart()
	session, _ := r.agentSession()
	before := len(r.endpoint.requestBodies())
	r.receive(messageHandoff(session, "m-1", 1, "When do plums ripen?"))
	r.drain()
	q := r.only()
	posts := r.dispatch.posts()
	if q.State != store.QuestionPosted || len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), reply+"\n\n"+intake.AnswerMarker+q.ID+" -->") {
		t.Fatalf("question %s, posts %s; want the reply from the web search posted", q.State, describe(posts))
	}
	if !slices.Equal(opened, []string{q.ID}) {
		t.Errorf("the web_search tool was opened for %v, want once for %s", opened, q.ID)
	}
	if bodies := r.endpoint.requestBodies()[before:]; len(bodies) != 3 || !slices.Equal(requestToolNames(t, bodies[0]), []string{"gh", "reply", "web_search"}) {
		t.Errorf("the answer's %d requests at the stand-in; want its two model calls, offered gh, reply and web_search, and the search between them", len(bodies))
	}
	call, ok, err := r.st.AnswerToolCall(r.ctx, q.ID, 1)
	if err != nil || !ok || call.Tool != store.ToolWebSearch || !slices.Equal(call.Args, []string{"when do plums ripen"}) || call.Result == nil ||
		!strings.Contains(*call.Result, "https://example.org/plums") || call.Exit == nil || *call.Exit != 0 {
		t.Fatalf("call 1 = %+v, %t, %v; want the web search recorded with its result", call, ok, err)
	}
	const want = (13*5+35*25+80*6.25)/1e6 + (1000*5+200*25)/1e6 + 0.01
	if spent, err := r.st.AnswerSpend(r.ctx, project, testNow); err != nil || math.Abs(spent-want) > 1e-9 {
		t.Fatalf("the day's spend = %v, %v; want the answer's %v, its search's fee included", spent, err, want)
	}
	var lines []a14CostLine
	for _, raw := range bytes.Split(bytes.TrimSpace(daemonLog.Bytes()), []byte{'\n'}) {
		var line a14CostLine
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("daemon log entry: %v", err)
		}
		if line.Msg == "answers: answered" && line.Question == q.ID {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("daemon log gave %d cost lines for %s, want one", len(lines), q.ID)
	}
	check := func(line a14CostLine) error {
		// Both model responses and the separately billed search fixture contribute.
		if line.Calls != 2 || line.InputTokens != 13 || line.OutputTokens != 35 ||
			line.CacheWriteTokens != 80 || math.Abs(line.CostUSD-want) > 1e-9 {
			return fmt.Errorf("cost line %+v, want both calls, 80 cache-write tokens and $%v", line, want)
		}
		return nil
	}
	if err := check(lines[0]); err != nil {
		t.Fatal(err)
	}
	t.Run("control_omits_earlier_call_charge_and_usage", func(t *testing.T) {
		line := lines[0]
		line.Calls, line.InputTokens, line.OutputTokens = 1, 3, 15
		line.CacheWriteTokens -= 80
		line.CostUSD -= (10*5 + 20*25 + 80*6.25) / 1e6
		if err := check(line); err == nil {
			t.Fatal("the cost read accepted the final call alone")
		}
	})
	t.Run("control_omits_only_the_cache_write_charge", func(t *testing.T) {
		line := lines[0]
		line.CostUSD -= 80 * 6.25 / 1e6
		if err := check(line); err == nil {
			t.Fatal("the cost read accepted the correct usage with its cache-write charge omitted")
		}
	})

	plain := newRig(t)
	plain.conversation("ses_tester", testerToken, 0)
	plain.answer = func(req answer.Request) (answer.Reply, error) {
		if req.WebSearch != nil {
			t.Errorf("a loop with no web_search tool handed the model loop %v", req.WebSearch)
		}
		return answered(req, "Plum."), nil
	}
	plain.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	plain.drain()
	if q := plain.only(); q.State != store.QuestionPosted {
		t.Fatalf("question = %s; want posted with no web_search tool", q.State)
	}
}

type a14CostLine struct {
	Msg, Question                                      string
	Calls, InputTokens, OutputTokens, CacheWriteTokens int
	CostUSD                                            float64
}

// A question the daemon stopped while a web search ran is answered again on restart with that
// call recorded as of unknown outcome, in the web_search tool's own words, neither made again by
// the loop nor looked up on GitHub, which holds nothing of a search: the gh call of unknown
// outcome beside it is looked up as before.
func TestARestartRecordsAnUnknownSearchAndLooksNothingUp(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "When do plums ripen?"))
	q := r.only()
	q.State, q.UpdatedAt = store.QuestionGenerating, testNow
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
		t.Fatal(err)
	}
	for _, call := range []store.AnswerToolCall{
		{Seq: 1, Tool: store.ToolWebSearch, Args: []string{"plum harvest"}},
		{Seq: 2, Tool: store.ToolGH, Args: []string{"pr", "comment", "7", "--body", "Done."}, App: "review", Owner: "o"},
	} {
		call.Question, call.StartedAt = q.ID, testNow
		if err := r.st.StartAnswerToolCall(r.ctx, call); err != nil {
			t.Fatal(err)
		}
	}
	r.restart()
	r.drain()
	if r.answerCount() != 1 {
		t.Fatalf("answers = %d; want the question answered again once", r.answerCount())
	}
	earlier := r.requests[0].Earlier
	if len(earlier) != 2 || earlier[0].Tool != store.ToolWebSearch || earlier[0].Result == nil || *earlier[0].Result != websearch.UnknownOutcome {
		t.Fatalf("earlier calls = %+v; want the web search of unknown outcome", earlier)
	}
	if call, _, _ := r.st.AnswerToolCall(r.ctx, q.ID, 1); call.Result == nil || *call.Result != websearch.UnknownOutcome || call.Exit != nil {
		t.Fatalf("call 1 = %+v; want its unknown outcome recorded as its result, no exit", call)
	}
	if looked := r.tool.lookedUp(); !slices.Equal(looked, []int{2}) {
		t.Fatalf("the gh tool looked up calls %v; want the gh call alone", looked)
	}
}
