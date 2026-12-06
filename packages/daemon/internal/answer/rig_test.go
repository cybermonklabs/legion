package answer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// toolUse is one tool call a stand-in's turn makes: its call id, the tool and its input (JSON).
type toolUse struct {
	id, name, input string
}

// usage is what a stand-in's turn says it used.
type usage struct {
	input, output, cacheRead, cacheWrite int
}

// standInUsage is the usage every stand-in turn reports unless a test gives its own.
var standInUsage = usage{input: 1000, output: 200, cacheRead: 300, cacheWrite: 50}

// The tokens Oh My Pi reports of one stand-in call with standInUsage, as the answer counts them: an
// Anthropic Messages call whole, one whose stream fails after its message_start, and an OpenAI
// Responses call whose response fails.
var (
	anthropicCallUsage       = Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 300, CacheWriteTokens: 50}
	anthropicFailedCallUsage = Usage{InputTokens: 1000, OutputTokens: 1, CacheReadTokens: 300, CacheWriteTokens: 50}
	responsesFailedCallUsage = Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 300}
)

// pastTheBound is the stand-in's answer to a model request Oh My Pi starts by itself past the
// answer's model_calls bound, before the engine's abort lands: a text turn that reports no tokens,
// so the answer's tokens hold the same whether that request is made and reported or not, and a test
// that reads them reads nothing of the order of the abort and that request.
func pastTheBound(api apiCase) step {
	return step{body: api.text("Nothing more.", usage{})}
}

// apiCase is one provider API an answer runs on, as a stand-in speaks it: the API's name, the
// provider name the routes give it, the model it serves, the path the base URL ends in, a turn that
// answers text, a turn that calls tools, and how a request names its output limit.
type apiCase struct {
	api, provider, model, suffix string
	text                         func(text string, u usage) string
	calls                        func(u usage, calls ...toolUse) string
	limitFields                  []string
}

var (
	anthropicMessages = apiCase{
		api: "anthropic-messages", provider: "anthropic", model: "claude-sonnet-5-5",
		text: func(text string, u usage) string {
			return anthropicStream("end_turn", u, anthropicText(text))
		},
		calls: func(u usage, calls ...toolUse) string {
			var blocks []sseBlock
			for _, call := range calls {
				blocks = append(blocks, anthropicToolUse(call))
			}
			return anthropicStream("tool_use", u, blocks...)
		},
		limitFields: []string{"max_tokens"},
	}
	openaiResponses = apiCase{
		api: "openai-responses", provider: "openai", model: "gpt-5.2", suffix: "/v1",
		text: func(text string, u usage) string {
			return responsesStream("gpt-5.2", u, responsesMessage("msg_1", text))
		},
		calls: func(u usage, calls ...toolUse) string {
			var items []responsesItem
			for i, call := range calls {
				items = append(items, responsesFunctionCall(fmt.Sprintf("fc_%d", i), call))
			}
			return responsesStream("gpt-5.2", u, items...)
		},
		limitFields: []string{"max_output_tokens"},
	}
	openaiCompletions = apiCase{
		api: "openai-completions", provider: "gateway", model: "kimi-k2", suffix: "/v1",
		text: func(text string, u usage) string {
			return completionStream("kimi-k2", u, `"role":"assistant","content":`+quote(text), "stop")
		},
		calls: func(u usage, calls ...toolUse) string {
			var deltas []string
			for i, call := range calls {
				deltas = append(deltas, fmt.Sprintf(`"tool_calls":[{"index":%d,"id":%s,"type":"function","function":{"name":%s,"arguments":%s}}]`,
					i, quote(call.id), quote(call.name), quote(call.input)))
			}
			return completionStream("kimi-k2", u, strings.Join(deltas, "\x00"), "tool_calls")
		},
		limitFields: []string{"max_completion_tokens", "max_tokens"},
	}
)

func quote(s string) string {
	encoded, _ := json.Marshal(s)
	return string(encoded)
}

// sseBlock is one content block of an Anthropic stream: its start and its deltas.
type sseBlock struct {
	start  string
	deltas []string
}

func anthropicText(text string) sseBlock {
	return sseBlock{start: `{"type":"text","text":""}`, deltas: []string{`{"type":"text_delta","text":` + quote(text) + `}`}}
}

func anthropicToolUse(call toolUse) sseBlock {
	return sseBlock{
		start:  `{"type":"tool_use","id":` + quote(call.id) + `,"name":` + quote(call.name) + `,"input":{}}`,
		deltas: []string{`{"type":"input_json_delta","partial_json":` + quote(call.input) + `}`},
	}
}

// anthropicToolUseCut is call's tool_use block with its input JSON stopped halfway, so that it is
// no JSON: the block a stream cut at the output bound leaves, or one a model wrote out of JSON.
func anthropicToolUseCut(call toolUse) sseBlock {
	block := anthropicToolUse(call)
	block.deltas = []string{`{"type":"input_json_delta","partial_json":` + quote(call.input[:len(call.input)/2]) + `}`}
	return block
}

// anthropicStream is an Anthropic Messages streaming response of blocks.
func anthropicStream(stopReason string, u usage, blocks ...sseBlock) string {
	var b strings.Builder
	event := anthropicOpening(&b, u, blocks...)
	event("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":%d}}`, stopReason, u.output))
	event("message_stop", `{"type":"message_stop"}`)
	return b.String()
}

// anthropicStreamFailed is an Anthropic Messages streaming response of blocks that then fails, as
// Anthropic fails a stream it has begun: an error event whose error is errorJSON, and no
// message_delta or message_stop.
func anthropicStreamFailed(errorJSON string, u usage, blocks ...sseBlock) string {
	var b strings.Builder
	event := anthropicOpening(&b, u, blocks...)
	event("error", `{"type":"error","error":`+errorJSON+`}`)
	return b.String()
}

// anthropicMessageStart is an Anthropic Messages stream's opening alone: its message_start, with
// u's input and cache tokens, and one text block whole: a model call under way whose provider then
// stalls.
func anthropicMessageStart(u usage) string {
	var b strings.Builder
	anthropicOpening(&b, u, anthropicText("Looking at the pull request."))
	return b.String()
}

// anthropicOpening writes into b an Anthropic Messages stream's message_start and each of blocks
// whole, and answers the writer of the stream's further events.
func anthropicOpening(b *strings.Builder, u usage, blocks ...sseBlock) func(name, data string) {
	event := func(name, data string) { fmt.Fprintf(b, "event: %s\ndata: %s\n\n", name, data) }
	event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5",`+
		`"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`,
		u.input, min(u.output, 1), u.cacheRead, u.cacheWrite))
	for i, block := range blocks {
		event("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, i, block.start))
		for _, delta := range block.deltas {
			event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, i, delta))
		}
		event("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
	}
	return event
}

// responsesItem is one output item of an OpenAI Responses stream, as response.output_item.added
// announces it and as response.output_item.done completes it.
type responsesItem struct {
	added, done string
}

func responsesMessage(id, text string) responsesItem {
	return responsesItem{
		added: `{"id":"` + id + `","type":"message","role":"assistant","status":"in_progress","content":[]}`,
		done:  `{"id":"` + id + `","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + quote(text) + `,"annotations":[]}]}`,
	}
}

func responsesFunctionCall(id string, call toolUse) responsesItem {
	return responsesItem{
		added: `{"id":"` + id + `","type":"function_call","status":"in_progress","call_id":` + quote(call.id) + `,"name":` + quote(call.name) + `,"arguments":""}`,
		done:  `{"id":"` + id + `","type":"function_call","status":"completed","call_id":` + quote(call.id) + `,"name":` + quote(call.name) + `,"arguments":` + quote(call.input) + `}`,
	}
}

// responsesStream is an OpenAI Responses streaming response of items.
func responsesStream(model string, u usage, items ...responsesItem) string {
	return responsesEvents(model, u, "", items...)
}

// responsesStreamFailed is an OpenAI Responses streaming response of items that then fails, as
// OpenAI fails a response it has begun: response.failed, its response's status failed and its error
// errorJSON.
func responsesStreamFailed(model string, u usage, errorJSON string, items ...responsesItem) string {
	return responsesEvents(model, u, errorJSON, items...)
}

// responsesEvents is an OpenAI Responses streaming response of items, ending in response.completed
// where errorJSON is empty, else in response.failed with errorJSON as its response's error.
func responsesEvents(model string, u usage, errorJSON string, items ...responsesItem) string {
	var b strings.Builder
	sequence := 0
	event := func(name, data string) {
		fmt.Fprintf(&b, "event: %s\ndata: {\"type\":%q,\"sequence_number\":%d,%s}\n\n", name, name, sequence, data)
		sequence++
	}
	response := func(status, failure string) string {
		if failure != "" {
			failure = `"error":` + failure + `,`
		}
		return fmt.Sprintf(`"response":{"id":"resp_1","object":"response","created_at":1,"status":%q,%s"model":%q,"output":[],`+
			`"usage":{"input_tokens":%d,"output_tokens":%d,"total_tokens":%d,"input_tokens_details":{"cached_tokens":%d},"output_tokens_details":{"reasoning_tokens":0}}}`,
			status, failure, model, u.input+u.cacheRead, u.output, u.input+u.cacheRead+u.output, u.cacheRead)
	}
	event("response.created", response("in_progress", ""))
	for i, item := range items {
		event("response.output_item.added", fmt.Sprintf(`"output_index":%d,"item":%s`, i, item.added))
		event("response.output_item.done", fmt.Sprintf(`"output_index":%d,"item":%s`, i, item.done))
	}
	if errorJSON != "" {
		event("response.failed", response("failed", errorJSON))
		return b.String()
	}
	event("response.completed", response("completed", ""))
	return b.String()
}

// completionStream is an OpenAI chat completion stream: one chunk per delta (deltas joined by NUL),
// then the chunk that finishes it, then the usage chunk.
func completionStream(model string, u usage, deltas, finish string) string {
	var b strings.Builder
	chunk := func(delta, finish string) {
		reason := "null"
		if finish != "" {
			reason = quote(finish)
		}
		fmt.Fprintf(&b, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,"+
			"\"choices\":[{\"index\":0,\"delta\":{%s},\"finish_reason\":%s}]}\n\n", model, delta, reason)
	}
	for _, delta := range strings.Split(deltas, "\x00") {
		chunk(delta, "")
	}
	chunk("", finish)
	fmt.Fprintf(&b, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[],"+
		"\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d,\"total_tokens\":%d,\"prompt_tokens_details\":{\"cached_tokens\":%d}}}\n\n",
		model, u.input+u.cacheRead, u.output, u.input+u.cacheRead+u.output, u.cacheRead)
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

// step is one model call's answer a stand-in gives: an SSE body after a delay, or an error status
// with a JSON body.
type step struct {
	body string
	// opening is streamed, and flushed, before the delay, as a stream's first events are; body
	// follows the delay.
	opening string
	delay   time.Duration
	status  int
	// during runs before the stand-in answers, while the model call is open.
	during func()
}

// captured is one model request a stand-in got: its path, headers and body, and when the caller
// gave up on it before the stand-in answered (zero when it did not).
type captured struct {
	path      string
	header    http.Header
	body      []byte
	at        time.Time
	abandoned time.Time
}

// standIn is a model endpoint of one API that records every model request it gets and answers each
// with the next step of its script, and a text turn once the script is spent. A token-count request
// and a model listing are answered and not recorded: neither is a model call. Once a test gives it
// a key (accept), it answers a model request that does not carry that key 401, as a provider
// refuses a key, and takes no step of the script for it.
type standIn struct {
	t      *testing.T
	api    apiCase
	server *httptest.Server
	mu     sync.Mutex
	script []step
	got    []*captured
	key    string
}

func newStandIn(t *testing.T, api apiCase) *standIn {
	t.Helper()
	s := &standIn{t: t, api: api}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

// then appends steps to the script.
func (s *standIn) then(steps ...step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = append(s.script, steps...)
}

// accept makes key the one key the stand-in takes: a model request whose Authorization is not
// `Bearer <key>` is answered 401.
func (s *standIn) accept(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key = key
}

// baseURL is the base URL the routes give the stand-in's provider.
func (s *standIn) baseURL() string { return s.server.URL + s.api.suffix }

func (s *standIn) serve(w http.ResponseWriter, r *http.Request) {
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
	request := &captured{path: r.URL.Path, header: r.Header.Clone(), body: body, at: time.Now()}
	s.mu.Lock()
	s.got = append(s.got, request)
	if s.key != "" && r.Header.Get("Authorization") != "Bearer "+s.key {
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
		return
	}
	next := step{body: s.api.text("Nothing more.", standInUsage)}
	if len(s.script) > 0 {
		next, s.script = s.script[0], s.script[1:]
	}
	s.mu.Unlock()
	if next.during != nil {
		next.during()
	}
	if next.opening != "" {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, next.opening)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
	if next.delay > 0 {
		select {
		case <-time.After(next.delay):
		case <-r.Context().Done():
			s.mu.Lock()
			request.abandoned = time.Now()
			s.mu.Unlock()
			return
		}
	}
	if next.status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(next.status)
		_, _ = io.WriteString(w, next.body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, next.body)
}

// requests are the model requests the stand-in got so far.
func (s *standIn) requests() []*captured {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := make([]*captured, len(s.got))
	for i, request := range s.got {
		copied := *request
		got[i] = &copied
	}
	return got
}

// toolNames are the names of the tools a request offers the model, sorted.
func toolNames(t *testing.T, body []byte) []string {
	t.Helper()
	var request struct {
		Tools []struct {
			Name     string `json:"name"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode a model request: %v", err)
	}
	names := []string{}
	for _, tool := range request.Tools {
		name := tool.Name
		if name == "" {
			name = tool.Function.Name
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// outputLimit is the output limit a request carries, in the member the API names it in.
func outputLimit(t *testing.T, api apiCase, body []byte) int {
	t.Helper()
	var request map[string]json.RawMessage
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode a model request: %v", err)
	}
	for _, field := range api.limitFields {
		if raw, ok := request[field]; ok {
			var limit int
			if err := json.Unmarshal(raw, &limit); err != nil {
				t.Fatalf("decode %s: %v", field, err)
			}
			return limit
		}
	}
	t.Fatalf("the %s request carries none of %v:\n%.2000s", api.api, api.limitFields, body)
	return 0
}

// agentRoutes is the agents' model-routes file a test writes (answers.routes_file): api's provider
// at baseURL with the agents' own key and header, and a second provider the engine's settings do
// not name.
func agentRoutes(api apiCase, baseURL string) string {
	return "providers:\n" +
		"  " + api.provider + ":\n" +
		"    baseUrl: " + baseURL + "\n" +
		"    auth: apiKey\n" +
		"    api: " + api.api + "\n" +
		"    apiKey: agents-own-key\n" +
		"    headers:\n" +
		"      X-Api-Key: agents-own-key\n" +
		"      X-Team: legion\n" +
		"    models:\n" +
		"      - id: " + api.model + "\n" +
		"        name: Stand-in\n" +
		"        reasoning: false\n" +
		"        maxTokens: 128000\n" +
		"        omitMaxOutputTokens: true\n" +
		"  elsewhere:\n" +
		"    baseUrl: http://127.0.0.1:9/elsewhere\n" +
		"    api: anthropic-messages\n" +
		"    apiKey: elsewhere-key\n" +
		"    models:\n" +
		"      - id: other-model\n"
}

// agentKey is the key every rig's engine gives its provider, in a file (config.AnswerCredential.File)
// that Oh My Pi reads through the route's key command (keyCommand).
const agentKey = "engine-key-0f3a"

// rig is one test's stand-in, the agent's session it made on a files store or, with
// withDatabase, on a database store, and the engine.
type rig struct {
	t     *testing.T
	omp   string
	stand *standIn
	// second is the stand-in of a second provider the engine routes to (withSecondProvider); nil
	// where it routes to the rig's provider alone.
	second   *standIn
	dir      string
	routes   string
	sessions string
	// dsnFile is the file holding the URL of the session database the agent's Oh My Pi keeps its
	// session in (withDatabase); "" is the files store under sessions.
	dsnFile string
	session string
	// sessionFile is the agent's session file as the agent's Oh My Pi reports it in its state
	// (omprpc.State.SessionFile): on a database store, the session table's key of the session's row.
	sessionFile string
	// agentNote is what the stand-in answers the agent's own prompt with as the agent's session is
	// made (agentSession, withAgentNote); "" is a short note.
	agentNote string
	// agentRole names the model role the agent selects at start (withAgentRole).
	agentRole string
	engine    *Engine
	answers   config.Answers
	gh        *fakeGH
}

// rigOption changes the engine's settings (rig.answers), a file they name, or the store the agent
// keeps its session in (withDatabase), before the agent's session is made (agentSession) and
// before New.
type rigOption func(*rig)

func withBounds(change func(*config.AnswerBounds)) rigOption {
	return func(r *rig) { change(&r.answers.Bounds) }
}

// withAgentNote makes note the stand-in's answer to the agent's own prompt as its session is made.
func withAgentNote(note string) rigOption { return func(r *rig) { r.agentNote = note } }

// withAgentRole has the agent select role, assigned its usual model, so the session records the
// live role hint before either the answer or a reference run resumes it.
func withAgentRole(role string) rigOption { return func(r *rig) { r.agentRole = role } }

// withCredential gives the rig's provider credential in place of the key file newRig writes.
func withCredential(credential config.AnswerCredential) rigOption {
	return func(r *rig) {
		for provider, endpoint := range r.answers.Providers {
			endpoint.Credential = credential
			r.answers.Providers[provider] = endpoint
		}
	}
}

// withRoutes gives the engine a routes file of its own (answers.routes_file), routes of the rig's
// API and the stand-in's base URL, in place of the agents' routes file (agentRoutes), which the
// agent's own Oh My Pi still reads (agentSession).
func withRoutes(routes func(api apiCase, baseURL string) string) rigOption {
	return func(r *rig) {
		r.answers.RoutesFile = filepath.Join(r.dir, "engine-models.yml")
		writeFile(r.t, r.answers.RoutesFile, routes(r.stand.api, r.stand.baseURL()))
	}
}

// withDatabase has the agent's Oh My Pi keep its session as a row of the session database whose
// URL dsnFile holds, in place of a file under the rig's sessions directory (agentSession).
func withDatabase(dsnFile string) rigOption {
	return func(r *rig) { r.dsnFile = dsnFile }
}

// withProviders gives the engine answers.providers and answers.prices of its own in place of
// newRig's, which name the rig's provider alone and price the rig's model alone: each provider of
// providers at the stand-in's base URL with the rig's provider credential, and each model of prices
// (`<provider>/<model>`, as answers.prices keys it) at the rig's model's price.
func withProviders(providers []string, prices ...string) rigOption {
	return func(r *rig) {
		endpoint := r.answers.Providers[config.AnswerProvider(r.stand.api.provider)]
		price := r.answers.Prices[r.stand.api.provider+"/"+r.stand.api.model]
		r.answers.Providers = map[config.AnswerProvider]config.AnswerEndpoint{}
		for _, provider := range providers {
			r.answers.Providers[config.AnswerProvider(provider)] = endpoint
		}
		r.answers.Prices = map[string]config.AnswerPrice{}
		for _, model := range prices {
			r.answers.Prices[model] = price
		}
	}
}

// withSecondProvider gives the engine a second provider, api's, at a stand-in of its own (rig.second)
// with a base URL of its own: in the engine's routes file (answers.routes_file), beside the rig's
// provider, and in answers.providers with the rig's provider credential. Where price is not nil,
// answers.prices prices api's model at it; else answers.prices does not price it. The agent's own
// Oh My Pi still reads the agents' routes file, with the rig's provider alone (agentSession).
func withSecondProvider(api apiCase, price *config.AnswerPrice) rigOption {
	return func(r *rig) {
		r.second = newStandIn(r.t, api)
		r.answers.RoutesFile = filepath.Join(r.dir, "engine-models.yml")
		writeFile(r.t, r.answers.RoutesFile, agentRoutes(r.stand.api, r.stand.baseURL())+
			"  "+api.provider+":\n"+
			"    baseUrl: "+r.second.baseURL()+"\n"+
			"    auth: apiKey\n"+
			"    api: "+api.api+"\n"+
			"    apiKey: agents-own-key\n"+
			"    models:\n"+
			"      - id: "+api.model+"\n"+
			"        name: Second stand-in\n"+
			"        reasoning: false\n"+
			"        maxTokens: 128000\n")
		endpoint := r.answers.Providers[config.AnswerProvider(r.stand.api.provider)]
		endpoint.BaseURL = r.second.baseURL()
		r.answers.Providers[config.AnswerProvider(api.provider)] = endpoint
		if price != nil {
			r.answers.Prices[api.provider+"/"+api.model] = *price
		}
	}
}

// newRig makes the stand-in, the engine's settings, the agent's session (agentSession) and the
// engine.
func newRig(t *testing.T, api apiCase, options ...rigOption) *rig {
	t.Helper()
	r := &rig{t: t, omp: testbin.OMP(t), stand: newStandIn(t, api), dir: t.TempDir(), gh: &fakeGH{output: "PR #7 is OPEN; its head is 4f2a9c1."}}
	r.routes = filepath.Join(r.dir, "agents-models.yml")
	writeFile(t, r.routes, agentRoutes(api, r.stand.baseURL()))
	r.sessions = filepath.Join(r.dir, "sessions")
	keyFile := filepath.Join(r.dir, "engine.key")
	writeFile(t, keyFile, agentKey+"\n")
	r.answers = config.Answers{
		RoutesFile: r.routes,
		Providers: map[config.AnswerProvider]config.AnswerEndpoint{
			config.AnswerProvider(api.provider): {BaseURL: r.stand.baseURL(), Credential: config.AnswerCredential{File: keyFile}},
		},
		Prices: map[string]config.AnswerPrice{api.provider + "/" + api.model: {Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3}},
		Bounds: config.AnswerBounds{
			Answer: 2 * time.Minute, ModelCalls: 8, OutputTokens: 4000, GHCall: 30 * time.Second, GHOutputChars: 60000, GHCalls: 20,
		},
	}
	for _, option := range options {
		option(r)
	}
	r.session, r.sessionFile = r.agentSession()
	engineDir := filepath.Join(r.dir, "engine")
	testbin.OMPHome(t, r.omp, filepath.Join(engineDir, "home"))
	host, err := ReadHostOMP(context.Background(), "", envOf(map[string]string{"LEGION_OMP_PATH": r.omp, "PATH": "/usr/bin:/bin"}), procgroup.NoReaper)
	if err != nil {
		t.Fatal(err)
	}
	r.engine, err = New(Config{OMP: host, Dir: engineDir, Answers: r.answers, Environ: []string{"PATH=/usr/bin:/bin"}, Start: procgroup.NoReaper})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// anotherAgentSession makes a second session in the same store, through the same stand-in. Its
// home and working directory are new: OMPHome links natives into a home only once.
func (r *rig) anotherAgentSession() (string, string) {
	r.t.Helper()
	other := *r
	other.dir = r.t.TempDir()
	return other.agentSession()
}

// agentSession makes the agent's own session as a pane's Oh My Pi would: the pinned Oh My Pi in RPC
// mode with its built-in tools off, in a home and a working directory of the agent's own, routed to
// the stand-in by the agents' routes file, given one prompt the stand-in answers. On a files store
// it writes the session under r.sessions (--session-dir). On a database store (withDatabase) it
// runs as a pod's Oh My Pi does, with OMP_SESSION_STORAGE=sql and OMP_SESSION_SQL_DSN_FILE naming
// r.dsnFile and no --session-dir, so the session is a row of that database's session table keyed
// by the path its file would have had: in the folder of the agent's working directory under the
// agent home's sessions directory. It answers the session's full id and its file as the agent's Oh
// My Pi reports it (omprpc.State.SessionFile).
func (r *rig) agentSession() (string, string) {
	t := r.t
	t.Helper()
	home := filepath.Join(r.dir, "agent-home")
	testbin.OMPHome(t, r.omp, home)
	agent := filepath.Join(home, ".omp", "agent")
	writeFile(t, filepath.Join(agent, "models.yml"), agentRoutes(r.stand.api, r.stand.baseURL()))
	roleSettings := "modelRoles:\n  default: " + r.stand.api.provider + "/" + r.stand.api.model + "\n"
	if r.agentRole != "" {
		roleSettings += "  " + r.agentRole + ": " + r.stand.api.provider + "/" + r.stand.api.model + "\n"
	}
	writeFile(t, filepath.Join(agent, "config.yml"), roleSettings)
	work := filepath.Join(r.dir, "agent-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--mode", "rpc", "--session-dir", r.sessions}
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
	if r.dsnFile != "" {
		args = []string{"--mode", "rpc"}
		env = append(env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+r.dsnFile)
	}
	if r.agentRole != "" {
		args = append(args, "--model", r.agentRole)
	}
	note := r.agentNote
	if note == "" {
		note = "Noted: the code word is plum."
	}
	r.stand.then(step{body: r.stand.api.text(note, standInUsage)})
	client, err := omprpc.Start(omprpc.Spec{
		Path: r.omp, Args: append(args, offFlags...), Env: env, Dir: work, Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := client.Prompt(ctx, "Remember this: the code word is plum.")
	if err != nil {
		t.Fatal(err)
	}
	waitPromptResult(t, ctx, client, id)
	state, err := client.GetState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.SessionID == "" || state.SessionFile == "" {
		t.Fatalf("the agent's Oh My Pi named the session %q in the file %q; want both named", state.SessionID, state.SessionFile)
	}
	if r.agentRole != "" {
		response, err := client.Call(ctx, "get_entries", nil)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Entries []struct {
				Type string `json:"type"`
				Role string `json:"role"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(response.Data, &recorded); err != nil {
			t.Fatal(err)
		}
		role := ""
		for _, entry := range recorded.Entries {
			if entry.Type == "model_change" {
				role = entry.Role
			}
		}
		if role != r.agentRole {
			t.Fatalf("the session's last model change names role %q; want %q", role, r.agentRole)
		}
	}
	return state.SessionID, state.SessionFile
}

// referenceFallback resumes a copied session as the agent does, in its own home, with the original
// input objects in an independent overlay. It uses neither settings nor the answer's settings file,
// so a broken answer writer cannot change the reference. Its routes reach the same two stand-ins.
func (r *rig) referenceFallback(sessions, overlay, question string) omprpc.PromptResult {
	t := r.t
	t.Helper()
	home := filepath.Join(r.dir, "agent-home")
	routes, err := os.ReadFile(r.answers.RoutesFile)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".omp", "agent", "models.yml"), string(routes))
	path := filepath.Join(t.TempDir(), "reference.json")
	writeFile(t, path, overlay)
	args := []string{"--mode", "rpc", "--resume", r.session, "--session-dir", sessions, "--config", path}
	client, err := omprpc.Start(omprpc.Spec{
		Path: r.omp, Args: append(args, offFlags...),
		Env: []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TMPDIR=" + os.Getenv("TMPDIR"), "AWS_EC2_METADATA_DISABLED=true"},
		Dir: filepath.Join(r.dir, "agent-work"), Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := client.Prompt(ctx, question)
	if err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case frame, ok := <-client.Events():
			if !ok {
				t.Fatalf("the reference Oh My Pi exited: %s", client.Stderr())
			}
			if frame.Type != omprpc.TypePromptResult {
				continue
			}
			var result omprpc.PromptResult
			if err := frame.Decode(&result); err != nil {
				t.Fatal(err)
			}
			if result.ID == id {
				return result
			}
		case <-ctx.Done():
			t.Fatalf("the reference prompt did not end: %v; %s", ctx.Err(), client.Stderr())
		}
	}
}

// waitPromptResult reads client's events until the prompt id's result, which must be completed.
func waitPromptResult(t *testing.T, ctx context.Context, client *omprpc.Client, id string) {
	t.Helper()
	for {
		select {
		case frame, ok := <-client.Events():
			if !ok {
				t.Fatalf("Oh My Pi exited: %s", client.Stderr())
			}
			if frame.Type != omprpc.TypePromptResult {
				continue
			}
			var result omprpc.PromptResult
			if err := frame.Decode(&result); err != nil || result.ID != id {
				continue
			}
			if result.Status != omprpc.PromptCompleted {
				t.Fatalf("the prompt ended %s: %+v", result.Status, result.Error)
			}
			return
		case <-ctx.Done():
			t.Fatalf("no prompt_result: %v", ctx.Err())
		}
	}
}

// request is the question every test asks the agent, on the rig's session.
func (r *rig) request() Request {
	return Request{
		Agent: Agent{
			Role: claim.RoleImplementer, Issue: "INFRA-7", Session: r.session, Phase: "implement",
			GHUsage: ghtool.Usage{Repository: ghrepo.MustParse("acme/widgets"), PullRequest: 7},
		},
		Store:      Store{SessionDir: r.sessions},
		ChangeNote: "Status: in_review. Phase: review. Pull request acme/widgets#7: open, head 4f2a9c1.",
		Question:   Question{ID: "q-1", Text: "What is the code word, and is the pull request still open?", Asker: "Sami", Where: "a comment thread on INFRA-7"},
		GH:         r.gh,
	}
}

// answer runs the engine on req within a generous deadline.
func (r *rig) answer(req Request) Reply {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	reply, err := r.engine.Answer(ctx, req)
	if err != nil {
		r.t.Fatal(err)
	}
	return reply
}

// resume starts a new Oh My Pi process on the agent's session, as the engine's own would resume it
// (Engine.writeAnswerSettings, Engine.process, Engine.launch), hands its client, once ready, to
// read, and ends it.
func (r *rig) resume(read func(ctx context.Context, client *omprpc.Client) error) {
	t := r.t
	t.Helper()
	req, work := r.request(), t.TempDir()
	if err := r.engine.writeAnswerSettings(req, work); err != nil {
		t.Fatal(err)
	}
	p := r.engine.process(req, work)
	path, args := r.engine.launch(p)
	client, err := omprpc.Start(omprpc.Spec{Path: path, Args: args, Env: p.env, Dir: p.dir, Start: procgroup.NoReaper})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if err := read(ctx, client); err != nil {
		t.Fatal(err)
	}
}

// readSession reads the agent's session through RPC with a new Oh My Pi process (resume) and
// answers its messages.
func (r *rig) readSession() []omprpc.Message {
	r.t.Helper()
	var messages []omprpc.Message
	r.resume(func(ctx context.Context, client *omprpc.Client) (err error) {
		messages, err = client.GetMessages(ctx)
		return err
	})
	return messages
}

// readState reads the state a new Oh My Pi process resumes the agent's session in (resume): among
// the rest the session's model as the engine's routes give it, its output limit included.
func (r *rig) readState() omprpc.State {
	r.t.Helper()
	var state omprpc.State
	r.resume(func(ctx context.Context, client *omprpc.Client) (err error) {
		state, err = client.GetState(ctx)
		return err
	})
	return state
}

// fakeGH is a gh tool that records each call and answers output.
type fakeGH struct {
	mu     sync.Mutex
	output string
	calls  []GHCall
}

func (g *fakeGH) Run(_ context.Context, call GHCall) ghtool.Result {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
	return ghtool.Result{Output: g.output, Ran: true}
}

func (g *fakeGH) made() []GHCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// envOf is a getenv over values.
func envOf(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// holds says whether a request's body holds text, in any member.
func holds(body []byte, text string) bool {
	encoded, _ := json.Marshal(text)
	return bytes.Contains(body, encoded[1:len(encoded)-1])
}
