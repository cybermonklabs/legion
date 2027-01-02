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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghtool"
	"github.com/cybermonklabs/legion/packages/daemon/internal/omprpc"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type toolUse struct {
	id, name, input string
}

type usage struct {
	input, output, cacheRead, cacheWrite int
}

var standInUsage = usage{input: 1000, output: 200, cacheRead: 300, cacheWrite: 50}

var (
	anthropicCallUsage       = Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 300, CacheWriteTokens: 50}
	anthropicFailedCallUsage = Usage{InputTokens: 1000, OutputTokens: 1, CacheReadTokens: 300, CacheWriteTokens: 50}
	responsesFailedCallUsage = Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 300}
)

func pastTheBound(api apiCase) step {
	return step{body: api.text("Nothing more.", usage{})}
}

type apiCase struct {
	api, provider, model, suffix string
	text                         func(text string, u usage) string
	calls                        func(u usage, calls ...toolUse) string
	limitFields                  []string
	appendOnly                   bool
}

func responsesCase(model string) apiCase {
	return apiCase{
		api: "openai-responses", provider: "openai", model: model, suffix: "/v1",
		text: func(text string, u usage) string {
			return responsesStream(model, u, responsesMessage("msg_1", text))
		},
		calls: func(u usage, calls ...toolUse) string {
			var items []responsesItem
			for i, call := range calls {
				items = append(items, responsesFunctionCall(fmt.Sprintf("fc_%d", i), call))
			}
			return responsesStream(model, u, items...)
		},
		limitFields: []string{"max_output_tokens"},
	}
}

func appendOnlyResponses() apiCase {
	api := responsesCase("gpt-6.2-sol")
	api.appendOnly = true
	return api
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
	openaiResponses   = responsesCase("gpt-5.2")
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

func anthropicToolUseCut(call toolUse) sseBlock {
	block := anthropicToolUse(call)
	block.deltas = []string{`{"type":"input_json_delta","partial_json":` + quote(call.input[:len(call.input)/2]) + `}`}
	return block
}

func anthropicStream(stopReason string, u usage, blocks ...sseBlock) string {
	var b strings.Builder
	event := anthropicOpening(&b, u, blocks...)
	event("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":%d}}`, stopReason, u.output))
	event("message_stop", `{"type":"message_stop"}`)
	return b.String()
}

func anthropicStreamFailed(errorJSON string, u usage, blocks ...sseBlock) string {
	var b strings.Builder
	event := anthropicOpening(&b, u, blocks...)
	event("error", `{"type":"error","error":`+errorJSON+`}`)
	return b.String()
}

func anthropicMessageStart(u usage) string {
	var b strings.Builder
	anthropicOpening(&b, u, anthropicText("Looking at the pull request."))
	return b.String()
}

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

func responsesStream(model string, u usage, items ...responsesItem) string {
	return responsesEvents(model, u, "", items...)
}

func responsesStreamFailed(model string, u usage, errorJSON string, items ...responsesItem) string {
	return responsesEvents(model, u, errorJSON, items...)
}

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

type step struct {
	body    string
	opening string
	delay   time.Duration
	status  int
	during  func()
}

type captured struct {
	path      string
	header    http.Header
	body      []byte
	at        time.Time
	abandoned time.Time
}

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

func (s *standIn) then(steps ...step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = append(s.script, steps...)
}

func (s *standIn) accept(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key = key
}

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

func agentRoutes(api apiCase, baseURL string) string {
	model := "        reasoning: false\n"
	if api.appendOnly {
		model = "        reasoning: true\n        compat:\n          supportsDeveloperRole: true\n"
	}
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
		model +
		"        maxTokens: 128000\n" +
		"        omitMaxOutputTokens: true\n" +
		"  elsewhere:\n" +
		"    baseUrl: http://127.0.0.1:9/elsewhere\n" +
		"    api: anthropic-messages\n" +
		"    apiKey: elsewhere-key\n" +
		"    models:\n" +
		"      - id: other-model\n"
}

const agentKey = "engine-key-0f3a"

type rig struct {
	t           *testing.T
	omp         string
	stand       *standIn
	second      *standIn
	dir         string
	routes      string
	sessions    string
	dsnFile     string
	session     string
	sessionFile string
	agentNote   string
	agentRole   string
	agentTools  string
	engine      *Engine
	answers     config.Answers
	gh          *fakeGH
}

type rigOption func(*rig)

func withBounds(change func(*config.AnswerBounds)) rigOption {
	return func(r *rig) { change(&r.answers.Bounds) }
}

func withAgentNote(note string) rigOption { return func(r *rig) { r.agentNote = note } }

func withAgentRole(role string) rigOption { return func(r *rig) { r.agentRole = role } }

func withAgentTools(names string) rigOption { return func(r *rig) { r.agentTools = names } }

func withCredential(credential config.AnswerCredential) rigOption {
	return func(r *rig) {
		for provider, endpoint := range r.answers.Providers {
			endpoint.Credential = credential
			r.answers.Providers[provider] = endpoint
		}
	}
}

func withRoutes(routes func(api apiCase, baseURL string) string) rigOption {
	return func(r *rig) {
		r.answers.RoutesFile = filepath.Join(r.dir, "engine-models.yml")
		writeFile(r.t, r.answers.RoutesFile, routes(r.stand.api, r.stand.baseURL()))
	}
}

func withDatabase(dsnFile string) rigOption {
	return func(r *rig) { r.dsnFile = dsnFile }
}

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

func (r *rig) anotherAgentSession() (string, string) {
	r.t.Helper()
	other := *r
	other.dir = r.t.TempDir()
	return other.agentSession()
}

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
	flags := slices.Clone(offFlags)
	if r.agentTools != "" {
		flags[slices.Index(flags, "--no-tools")] = "--tools=" + r.agentTools
	}
	r.stand.then(step{body: r.stand.api.text(note, standInUsage)})
	client, err := omprpc.Start(omprpc.Spec{
		Path: r.omp, Args: append(args, flags...), Env: env, Dir: work, Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := testwait.Context(t)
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
	ctx := testwait.Context(t)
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

func (r *rig) answer(req Request) Reply {
	r.t.Helper()
	reply, err := r.engine.Answer(testwait.Context(r.t), req)
	if err != nil {
		r.t.Fatal(err)
	}
	return reply
}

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
	ctx := testwait.Context(t)
	if _, err := client.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if err := read(ctx, client); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) readSession() []omprpc.Message {
	r.t.Helper()
	var messages []omprpc.Message
	r.resume(func(ctx context.Context, client *omprpc.Client) (err error) {
		messages, err = client.GetMessages(ctx)
		return err
	})
	return messages
}

func (r *rig) readState() omprpc.State {
	r.t.Helper()
	var state omprpc.State
	r.resume(func(ctx context.Context, client *omprpc.Client) (err error) {
		state, err = client.GetState(ctx)
		return err
	})
	return state
}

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

func holds(body []byte, text string) bool {
	encoded, _ := json.Marshal(text)
	return bytes.Contains(body, encoded[1:len(encoded)-1])
}
