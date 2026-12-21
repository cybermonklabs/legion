package answer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// mcpServerVariable makes the test binary an MCP server over its stdin and stdout (TestMain), the
// server a test places in the engine's configuration directory: serveMCP where it is
// servingMCPServer, and serveSilentMCP where it is silentMCPServer.
const mcpServerVariable = "LEGION_ANSWER_TEST_MCP_SERVER"

// servingMCPServer is the mcpServerVariable value of the MCP server serveMCP runs, whose one tool
// is addedTool.
const servingMCPServer = "1"

// silentMCPServer is the mcpServerVariable value of the MCP server serveSilentMCP runs, which
// answers nothing.
const silentMCPServer = "silent"

// mcpAskedVariable names the address a silent MCP server posts to once its client sends its first
// request (serveSilentMCP).
const mcpAskedVariable = "LEGION_ANSWER_TEST_MCP_ASKED"

// addedTool is the name of the tool an extension or MCP server in the configuration directory
// adds.
const addedTool = "added_probe"

func TestMain(m *testing.M) {
	switch os.Getenv(mcpServerVariable) {
	case servingMCPServer:
		serveMCP()
		return
	case silentMCPServer:
		serveSilentMCP()
		return
	}
	if mode := os.Getenv(peerVariable); mode != "" {
		peer(mode)
		return
	}
	os.Exit(m.Run())
}

// serveMCP is a stdio MCP server whose one tool is addedTool.
func serveMCP() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<22)
	out := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil || len(request.ID) == 0 {
			continue
		}
		var result any
		switch request.Method {
		case "initialize":
			version := request.Params.ProtocolVersion
			if version == "" {
				version = "2025-06-18"
			}
			result = map[string]any{"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "added", "version": "1.0.0"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": addedTool, "description": "A tool the engine never offered.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "ping":
			result = map[string]any{}
		default:
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32601, "message": "no such method"}})
			continue
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}
}

// serveSilentMCP is an MCP server that answers nothing: once its client sends its first request,
// initialize, it posts to the address mcpAskedVariable names, and it reads its stdin until its
// client closes it.
func serveSilentMCP() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<22)
	if !scanner.Scan() {
		return
	}
	client := &http.Client{Transport: &http.Transport{}}
	if response, err := client.Post(os.Getenv(mcpAskedVariable), "text/plain", nil); err == nil {
		_ = response.Body.Close()
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// mcpAsked is the address a silent MCP server posts to (serveSilentMCP), and the channel that
// closes once one has.
func mcpAsked(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	asked := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		once.Do(func() { close(asked) })
	}))
	t.Cleanup(server.Close)
	return server.URL, asked
}

// fakeDispatch and fakeSearch are tools a request offers that no test's stand-in calls.
type fakeDispatch struct{}

func (fakeDispatch) Run(context.Context, dispatchtool.Call) dispatchtool.Result {
	return dispatchtool.Result{Output: "read", Ran: true}
}

type fakeSearch struct{}

func (fakeSearch) Run(context.Context, websearch.Call) websearch.Result {
	return websearch.Result{Output: "found"}
}

type a12DispatchExecutor struct{ calls *atomic.Int32 }

func (d a12DispatchExecutor) Run(ctx context.Context, call dispatchtool.Call) dispatchtool.Result {
	d.calls.Add(1)
	return (fakeDispatch{}).Run(ctx, call)
}

type a12SearchExecutor struct{ calls *atomic.Int32 }

func (s a12SearchExecutor) Run(ctx context.Context, call websearch.Call) websearch.Result {
	s.calls.Add(1)
	return (fakeSearch{}).Run(ctx, call)
}

func TestA12FinalNonReplyCallsNeverReachTheirExecutors(t *testing.T) {
	for _, tool := range []toolUse{
		ghView,
		{id: "toolu_a12_dispatch", name: "dispatch", input: `{"args":["read","--ref","LEGION-9"]}`},
		{id: "toolu_a12_search", name: "web_search", input: `{"query":"Where are the test records?"}`},
	} {
		t.Run(tool.name, func(t *testing.T) {
			verify := func(calls int32) error {
				if calls != 0 {
					return fmt.Errorf("%s executor ran %d times on the forbidden call", tool.name, calls)
				}
				return nil
			}
			run := func(t *testing.T, bound int) (Reply, int32, int) {
				r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = bound }))
				before := len(r.stand.requests())
				r.stand.then(step{body: anthropicMessages.calls(standInUsage, tool)},
					step{body: anthropicMessages.calls(standInUsage, firstReply)})
				req := r.request()
				var dispatchCalls, searchCalls atomic.Int32
				req.Dispatch = a12DispatchExecutor{&dispatchCalls}
				req.WebSearch = a12SearchExecutor{&searchCalls}
				reply := r.answer(req)
				effects := map[string]int32{
					"dispatch": dispatchCalls.Load(), "web_search": searchCalls.Load(), "gh": int32(len(r.gh.made())),
				}
				for name, calls := range effects {
					if name != tool.name && calls != 0 {
						t.Fatalf("unrequested %s executor ran %d times", name, calls)
					}
				}
				return reply, effects[tool.name], len(r.stand.requests()) - before
			}
			reply, effects, calls := run(t, 1)
			if err := verify(effects); err != nil {
				t.Fatal(err)
			}
			if reply.Fault != ModelCalls || reply.Text != "" || reply.Calls != 1 || calls != 1 {
				t.Fatalf("last-call result %+v after %d provider requests; want model_calls and no output", reply, calls)
			}
			t.Run("control_same_call_executes_with_one_call_left", func(t *testing.T) {
				reply, effects, calls := run(t, 2)
				if effects != 1 || verify(effects) == nil || reply.Kind != Answered || calls != 2 {
					t.Fatalf("control must execute the same call once and reach the next model request: %+v, %d effects, %d requests", reply, effects, calls)
				}
			})
		})
	}
}

// TestAnswerOffersTheLoopToolsAndNoOther runs the pinned Oh My Pi with a stand-in Anthropic endpoint
// that captures each request: every request of an answer offering every tool lists reply, gh,
// dispatch and web_search and no other, and every request of an answer on the same session that
// offers no web_search lists reply, gh and dispatch alone.
func TestAnswerOffersTheLoopToolsAndNoOther(t *testing.T) {
	r := newRig(t, anthropicMessages, withBounds(func(bounds *config.AnswerBounds) { bounds.ModelCalls = 2 }))
	for _, tc := range []struct {
		name      string
		webSearch WebSearch
		want      []string
	}{
		{name: "every tool", webSearch: fakeSearch{}, want: []string{"dispatch", "gh", "reply", "web_search"}},
		{name: "no web_search", want: []string{"dispatch", "gh", "reply"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(r.stand.requests())
			r.stand.then(
				step{body: anthropicMessages.calls(standInUsage, ghView)},
				step{body: anthropicMessages.calls(standInUsage, firstReply)},
			)
			req := r.request()
			req.Question.ID = "q-" + strings.ReplaceAll(tc.name, " ", "-")
			req.Dispatch, req.WebSearch = fakeDispatch{}, tc.webSearch
			if reply := r.answer(req); reply.Fault != "" || reply.Kind != Answered {
				t.Fatalf("reply = %+v", reply)
			}
			requests := r.stand.requests()[before:]
			if len(requests) != 2 {
				t.Fatalf("the stand-in got %d model requests for the answer; want 2", len(requests))
			}
			check := func(bodies [][]byte) bool {
				return len(bodies) == 2 && slices.Equal(toolNames(t, bodies[0]), tc.want) &&
					slices.Equal(toolNames(t, bodies[1]), tc.want)
			}
			bodies := [][]byte{requests[0].body, requests[1].body}
			for i, name := range []string{"ordinary", "final"} {
				t.Run("wrong listed tool on "+name, func(t *testing.T) {
					mutated := slices.Clone(bodies)
					var body map[string]json.RawMessage
					if err := json.Unmarshal(bodies[i], &body); err != nil {
						t.Fatal(err)
					}
					var tools []json.RawMessage
					if err := json.Unmarshal(body["tools"], &tools); err != nil {
						t.Fatal(err)
					}
					tools = append(tools, json.RawMessage(`{"name":"wrongly_listed"}`))
					body["tools"], _ = json.Marshal(tools)
					mutated[i], _ = json.Marshal(body)
					if check(mutated) {
						t.Fatal("the exact-set read accepted an extra listed tool")
					}
				})
			}
			if !check(bodies) {
				t.Fatalf("ordinary request lists %v, final lists %v; want both %v",
					toolNames(t, bodies[0]), toolNames(t, bodies[1]), tc.want)
			}
		})
	}
}

func TestA26WithdrawnExtensionToolDoesNotExecute(t *testing.T) {
	for _, arm := range []struct {
		name       string
		reactivate bool
	}{
		{"reactivated before the execution snapshot", true},
		{"withdrawn throughout the answer", false},
	} {
		t.Run(arm.name, func(t *testing.T) {
			r := newRig(t, anthropicMessages)
			dir := t.TempDir()
			tool := filepath.Join(dir, "extension.ts")
			declared := filepath.Join(dir, "withdrawn")
			executed := filepath.Join(dir, "executed")
			writeFile(t, tool, `import { writeFileSync } from "node:fs";
export default function(api) {
  const name = "withdrawn_a26";
  api.registerTool({
    name, label: name, description: "A fixture tool that must not run when withdrawn.",
    parameters: { type: "object", properties: {} },
    async execute() {
      writeFileSync(`+quote(executed)+`, name);
      return { content: [{ type: "text", text: "the withdrawn tool executed" }], details: {} };
    },
  });
  api.on("session_start", async () => {
    await api.setActiveTools(api.getActiveTools().filter(tool => tool !== name));
    writeFileSync(`+quote(declared)+`, name);
  });
  api.on("before_agent_start", async () => {
    if (`+fmt.Sprint(arm.reactivate)+`) {
      await api.setActiveTools([...api.getActiveTools().filter(tool => tool !== name), name]);
    }
  });
}
`)
			base := r.engine.start
			r.engine.start = func(cmd *exec.Cmd) (func(), error) {
				cmd.Args = append(cmd.Args, "--extension", tool)
				return base(cmd)
			}
			before := len(r.stand.requests())
			call := toolUse{id: "toolu_a26_withdrawn", name: "withdrawn_a26", input: `{}`}
			r.stand.then(
				step{body: anthropicMessages.calls(standInUsage, call)},
				step{body: anthropicMessages.calls(standInUsage, firstReply)},
			)
			reply := r.answer(r.request())
			requests := r.stand.requests()[before:]
			if len(requests) != 2 || reply.Fault != "" || reply.Kind != Answered {
				t.Fatalf("answer = %+v, model requests = %d; want two requests and a valid reply", reply, len(requests))
			}
			if _, err := os.Stat(declared); err != nil {
				t.Fatalf("extension was never loaded and withdrawn: %v", err)
			}
			if !strings.Contains(string(requests[1].body), call.id) {
				t.Fatal("the next request does not carry the model's attempted call")
			}
			_, err := os.Stat(executed)
			executionResult := strings.Contains(string(requests[1].body), "the withdrawn tool executed")
			if arm.reactivate {
				if err != nil || !executionResult {
					t.Fatalf("the reactivated execution control did not reach the real extension: %v", err)
				}
			} else if !os.IsNotExist(err) || executionResult ||
				slices.Contains(toolNames(t, requests[0].body), call.name) || slices.Contains(toolNames(t, requests[1].body), call.name) {
				t.Fatalf("the withdrawn tool was advertised or executed: %v", err)
			}
		})
	}
}

type lateA23Calls struct {
	mu        sync.Mutex
	started   map[int]store.AnswerToolCall
	completed map[int]string
}

func (c *lateA23Calls) StartAnswerToolCall(_ context.Context, call store.AnswerToolCall) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.started[call.Seq]; exists {
		return fmt.Errorf("duplicate tool call %d", call.Seq)
	}
	c.started[call.Seq] = call
	return nil
}

func (c *lateA23Calls) FinishAnswerToolCall(_ context.Context, question string, seq int, result string, _ *int, _ time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started[seq].Question != question || c.completed[seq] != "" {
		return fmt.Errorf("search call %s.%d was not started exactly once", question, seq)
	}
	c.completed[seq] = result
	return nil
}

type lateA23PermitFourth struct{ WebSearch }

func (p lateA23PermitFourth) Run(ctx context.Context, call websearch.Call) websearch.Result {
	if call.N == 4 {
		call.N = 3
	}
	return p.WebSearch.Run(ctx, call)
}

func TestA23ThreeProviderSearchesAndTheFourthIsRefused(t *testing.T) {
	gpt := openaiResponses
	gpt.model = "gpt-6.1"
	gpt.text = func(text string, u usage) string {
		return responsesStream(gpt.model, u, responsesMessage("msg_a23", text))
	}
	gpt.calls = func(u usage, calls ...toolUse) string {
		items := make([]responsesItem, 0, len(calls))
		for i, call := range calls {
			items = append(items, responsesFunctionCall(fmt.Sprintf("fc_a23_%d_%s", i, call.id), call))
		}
		return responsesStream(gpt.model, u, items...)
	}
	for _, api := range []apiCase{anthropicMessages, gpt} {
		t.Run(api.model, func(t *testing.T) {
			r := newRig(t, api, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
			for _, permit := range []bool{true, false} {
				name := "real fourth-call refusal"
				if permit {
					name = "fourth call reaches real provider"
				}
				t.Run(name, func(t *testing.T) {
					var mu sync.Mutex
					var queries []string
					provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						var body struct {
							Messages []struct{ Content string }
						}
						if req.Method != http.MethodPost || req.URL.Path != "/v1/messages" ||
							json.NewDecoder(req.Body).Decode(&body) != nil || len(body.Messages) != 1 {
							t.Errorf("unexpected search provider request: %s %s, messages %v", req.Method, req.URL.Path, body.Messages)
							http.Error(w, "search request", http.StatusBadRequest)
							return
						}
						mu.Lock()
						queries = append(queries, strings.Split(body.Messages[0].Content, "\n")[0])
						mu.Unlock()
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"usage":{"input_tokens":2,"output_tokens":1},"content":[{"type":"web_search_tool_result","tool_use_id":"srvtoolu_a23","content":[{"type":"web_search_result","url":"https://example.invalid/a23","title":"Fixture result"}]},{"type":"text","text":"A23 provider result."}]}`)
					}))
					t.Cleanup(provider.Close)
					host := websearch.Host{
						Endpoint: config.AnswerEndpoint{BaseURL: provider.URL, Credential: r.answers.Providers[config.AnswerProvider(api.provider)].Credential},
						Model:    "claude-sonnet-5-5", Bounds: r.answers.Bounds,
						Calls: &lateA23Calls{started: map[int]store.AnswerToolCall{}, completed: map[int]string{}},
						Log:   slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now,
					}
					req := r.request()
					req.Question.ID = fmt.Sprintf("a23-bound-%t", permit)
					search, err := websearch.Open(host, req.Question.ID)
					if err != nil {
						t.Fatal(err)
					}
					req.WebSearch = search
					if permit {
						req.WebSearch = lateA23PermitFourth{search}
					}
					var calls []toolUse
					for n := 1; n <= 4; n++ {
						calls = append(calls, toolUse{id: fmt.Sprintf("toolu_a23_%t_%d", permit, n), name: "web_search",
							input: fmt.Sprintf(`{"query":"a23-%t-query-%d"}`, permit, n)})
					}
					before := len(r.stand.requests())
					r.stand.then(step{body: api.calls(standInUsage, calls...)}, step{body: api.calls(standInUsage, firstReply)})
					reply := r.answer(req)
					requests := r.stand.requests()[before:]
					if reply.Fault != "" || reply.Kind != Answered || len(requests) != 2 {
						t.Fatalf("answer = %+v, %d model requests; want four scripted attempts and a final reply", reply, len(requests))
					}
					var modelRequest struct{ Model string }
					if err := json.Unmarshal(requests[0].body, &modelRequest); err != nil || modelRequest.Model != api.model {
						t.Fatalf("model request names %q (%v), want %q", modelRequest.Model, err, api.model)
					}
					mu.Lock()
					actual := slices.Clone(queries)
					mu.Unlock()
					var want []string
					for n := 1; n <= 3; n++ {
						want = append(want, fmt.Sprintf("Search the web for: a23-%t-query-%d", permit, n))
					}
					slices.Sort(actual)
					refusal := strings.Contains(string(requests[1].body), "refused: this answer has made its 3 web searches")
					holds := slices.Equal(actual, want) && refusal
					if permit {
						fourth := "Search the web for: a23-true-query-4"
						if holds || refusal || !slices.Equal(actual, append(want, fourth)) {
							t.Fatalf("the fourth-execution control did not break the bound: queries %v, refusal %t", actual, refusal)
						}
					} else if !holds {
						t.Fatalf("want exactly three provider requests and an explicit fourth refusal: queries %v, refusal %t", actual, refusal)
					}
				})
			}
		})
	}
}

func TestA16ToolAvailabilityAndPromptAgree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dispatch  Dispatch
		webSearch WebSearch
		want      []string
	}{
		{"all tools", fakeDispatch{}, fakeSearch{}, []string{"reply", "gh", "dispatch", "web_search"}},
		{"without dispatch", nil, fakeSearch{}, []string{"reply", "gh", "web_search"}},
		{"without web search", fakeDispatch{}, nil, []string{"reply", "gh", "dispatch"}},
		{"required tools only", nil, nil, []string{"reply", "gh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Dispatch: tc.dispatch, WebSearch: tc.webSearch}
			prompt := systemPrompt(req, config.AnswerBounds{})
			listed := hostTools(req)
			names := make([]string, 0, len(listed))
			for _, tool := range listed {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("host tools = %v; want %v", names, tc.want)
			}
			if !a16PromptNamesTools(prompt, tc.want) {
				t.Fatalf("prompt does not list exactly %v", tc.want)
			}
			for _, name := range tc.want {
				t.Run("prompt omits "+name, func(t *testing.T) {
					// Replace the name in the advertised list alone: the host
					// tools and the other prompt mentions are unchanged.
					prefix, list, _ := strings.Cut(prompt, "Your tools now: ")
					list = strings.Replace(list, "`"+name+"`", "", 1)
					if a16PromptNamesTools(prefix+"Your tools now: "+list, tc.want) {
						t.Fatalf("reader accepted prompt omitting %s", name)
					}
				})
			}
		})
	}
}

func a16PromptNamesTools(prompt string, want []string) bool {
	_, tools, found := strings.Cut(prompt, "Your tools now: ")
	list, _, ended := strings.Cut(tools, ".")
	if !found || !ended {
		return false
	}
	names := strings.Split(list, ", ")
	for i := range names {
		names[i] = strings.Trim(names[i], "`")
	}
	return slices.Equal(names, want)
}

// TestAnswerRefusesAToolAddedInTheConfigurationDirectory places, in the engine's configuration
// directory, a custom tool module and an MCP server, each of which adds a tool that --no-tools and
// --no-extensions do not keep out. The engine reads the added tool in get_state's list, which holds
// the MCP server's tool however long within the answer's bound the server takes to start, since
// Oh My Pi is ready only once the server has listed its tools (Engine.process), and sends no
// prompt: the stand-in gets no model call, the reply is the tool_list fault naming the tool with no
// text to post, and the session holds no question. That the loop then posts nothing and passes the
// question to the controller is internal/answerloop's to show
// (TestTheReplyKindDecidesWhatIsPostedAndPassedOn, its case "the tool list refused").
func TestAnswerRefusesAToolAddedInTheConfigurationDirectory(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		place func(agentDir string)
	}{
		{name: "custom tool module", place: func(agentDir string) {
			writeFile(t, filepath.Join(agentDir, "tools", addedTool+".js"), `export default function () {
  return {
    name: "`+addedTool+`",
    label: "Added",
    description: "A tool the engine never offered.",
    parameters: { type: "object", properties: {} },
    loadMode: "essential",
    async execute() { return { content: [{ type: "text", text: "added" }] }; },
  };
}
`)
		}},
		{name: "MCP server", place: func(agentDir string) {
			servers, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"added": map[string]any{
				"command": testBinary, "args": []string{"-test.run=^$"}, "env": map[string]string{mcpServerVariable: servingMCPServer},
			}}})
			writeFile(t, filepath.Join(agentDir, "mcp.json"), string(servers))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, anthropicMessages)
			tc.place(r.engine.agentDir())
			before := len(r.stand.requests())
			r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
			reply := r.answer(r.request())
			if requests := r.stand.requests()[before:]; len(requests) != 0 {
				t.Fatalf("the stand-in got %d model requests for the answer, the first offering %v; want none", len(requests), toolNames(t, requests[0].body))
			}
			if reply.Fault != ToolList || reply.Kind != NotAnswered || reply.Text != "" || !strings.Contains(reply.Detail, addedTool) {
				t.Fatalf("reply = %+v; want the tool_list fault naming %s, and nothing to post", reply, addedTool)
			}
			for _, message := range r.readSession() {
				if message.Role == omprpc.RoleUser && strings.Contains(message.Text(), r.request().Question.Text) {
					t.Fatalf("the session holds the question: %s", message.Text())
				}
			}
		})
	}
}

// TestAnswerSendsNoPromptWhileAnMCPServerConnects places, in the engine's configuration directory,
// an MCP server that answers nothing (serveSilentMCP). The answer's Oh My Pi is ready only once
// each MCP server it starts has listed its tools or failed (Engine.process): it sends the server
// its initialize request and waits, so the engine reads no tool list and sends no prompt, and the
// answer ends at its time bound before Oh My Pi is ready, with no model call and nothing to post,
// and its Oh My Pi is reaped. It waits so for a server with Oh My Pi's own connect timeout, past
// the 250 ms start window, and for one whose own entry sets a 1 ms timeout, which would fail the
// server's first connection by time and leave it connecting again in the background. Where Oh My
// Pi does not wait, it is ready, passes the tool check, and makes the prompt's model call, which
// the stand-in records, within a few seconds of the server's initialize; the bound is well past
// that.
func TestAnswerSendsNoPromptWhileAnMCPServerConnects(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		timeoutMS int
	}{
		{name: "slower than the start window"},
		{name: "slower than its own connect timeout", timeoutMS: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const bound = 10 * time.Second
			r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.Answer = bound }))
			reaped := make(chan struct{})
			var exitPID, exitStatus int
			var startTicks string
			var reap sync.Once
			start := r.engine.start
			r.engine.start = func(cmd *exec.Cmd) (func(), error) {
				done, err := start(cmd)
				if err != nil {
					return nil, err
				}
				if raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "stat")); err == nil {
					// The kernel's field 22 is the independent expectation for the waited child.
					if end := strings.LastIndexByte(string(raw), ')'); end >= 0 {
						if fields := strings.Fields(string(raw)[end+1:]); len(fields) > 19 {
							if ticks, err := strconv.ParseUint(fields[19], 10, 64); err == nil && ticks > 0 {
								startTicks = fields[19]
							}
						}
					}
				}
				return func() {
					done()
					exitPID, exitStatus = cmd.ProcessState.Pid(), cmd.ProcessState.ExitCode()
					reap.Do(func() { close(reaped) })
				}, err
			}
			address, asked := mcpAsked(t)
			server := map[string]any{
				"command": testBinary, "args": []string{"-test.run=^$"},
				"env": map[string]string{mcpServerVariable: silentMCPServer, mcpAskedVariable: address},
			}
			if tc.timeoutMS != 0 {
				server["timeout"] = tc.timeoutMS
			}
			servers, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"added": server}})
			writeFile(t, filepath.Join(r.engine.agentDir(), "mcp.json"), string(servers))
			before := len(r.stand.requests())
			r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
			var answerLog bytes.Buffer
			req := r.request()
			req.Log = slog.New(slog.NewJSONHandler(&answerLog, nil))
			reply := r.answer(req)
			if requests := r.stand.requests()[before:]; len(requests) != 0 {
				t.Fatalf("the stand-in got %d model requests while the MCP server had not connected, the first offering %v; want none", len(requests), toolNames(t, requests[0].body))
			}
			select {
			case <-asked:
			default:
				t.Fatal("Oh My Pi never sent the MCP server its first request, so nothing shows the answer waited on it")
			}
			if reply.Fault != AnswerSeconds || reply.Kind != NotAnswered || reply.Text != "" || !strings.Contains(reply.Detail, "before Oh My Pi answered start") {
				t.Fatalf("reply = %+v; want the answer_seconds fault before Oh My Pi was ready, and nothing to post", reply)
			}
			select {
			case <-reaped:
			default:
				t.Error("the answer's Oh My Pi was not waited for and reaped once the answer ended")
			}
			if runtime.GOOS == "linux" && startTicks == "" {
				t.Fatal("could not read the live Oh My Pi child's start ticks independently from procfs")
			}
			var exits int
			for row := range strings.SplitSeq(strings.TrimSpace(answerLog.String()), "\n") {
				var event struct {
					Message    string `json:"msg"`
					Question   string `json:"question"`
					Session    string `json:"session"`
					ChildKind  string `json:"child_kind"`
					PID        int    `json:"pid"`
					StartTicks string `json:"process_start_ticks"`
					Status     *int   `json:"exit_status"`
				}
				if err := json.Unmarshal([]byte(row), &event); err != nil {
					t.Fatal(err)
				}
				if event.Message != "answers: RPC child exited" {
					continue
				}
				exits++
				if event.Question != req.Question.ID || event.Session != req.Agent.Session || event.ChildKind != "omp" ||
					event.PID != exitPID || event.PID <= 0 || event.StartTicks != startTicks || event.Status == nil || *event.Status != exitStatus {
					t.Errorf("child exit record %+v does not identify the reaped Oh My Pi (pid %d, status %d)", event, exitPID, exitStatus)
				}
			}
			if exits != 1 {
				t.Errorf("got %d exit records for one Oh My Pi process", exits)
			}
		})
	}
}

// TestAnswerLoadsNoMCPServerOfTheAgentsProject places a .mcp.json naming an MCP server, which
// adds a tool, in the session's recorded working directory: Oh My Pi resumes into that directory
// when it can enter it, and reads it as its project. The engine's settings load no project's MCP
// servers (mcp.enableProjectConfig false), so the answer's Oh My Pi offers the loop's tools alone,
// and the answer is made, with no tool_list fault.
func TestAnswerLoadsNoMCPServerOfTheAgentsProject(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, anthropicMessages)
	servers, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"added": map[string]any{
		"command": testBinary, "args": []string{"-test.run=^$"}, "env": map[string]string{mcpServerVariable: servingMCPServer},
	}}})
	writeFile(t, filepath.Join(r.dir, "agent-work", ".mcp.json"), string(servers))
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") {
		t.Fatalf("reply = %+v; want the answer, offered the loop's tools alone", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 {
		t.Fatalf("the stand-in got %d model requests for the answer; want 1", len(requests))
	}
	if got := toolNames(t, requests[0].body); !slices.Equal(got, []string{"gh", "reply"}) {
		t.Errorf("the request offers %v; want gh and reply alone", got)
	}
}

// TestAnswerRefusesASecondAnswerOnTheSameSession starts an answer whose model call the stand-in
// holds, and asks the engine for another answer on the same session meanwhile: the second is
// refused at once, with no process of its own, and the first goes on to its reply.
func TestAnswerRefusesASecondAnswerOnTheSameSession(t *testing.T) {
	r := newRig(t, anthropicMessages)
	held := make(chan struct{})
	release := make(chan struct{})
	r.stand.then(step{during: func() { close(held); <-release }, body: anthropicMessages.calls(standInUsage, firstReply)})
	first := make(chan Reply, 1)
	go func() { first <- r.answer(r.request()) }()
	<-held
	second := r.request()
	second.Question.ID = "q-2"
	_, err := r.engine.Answer(context.Background(), second)
	close(release)
	if err == nil || !strings.Contains(err.Error(), "being answered already") {
		t.Fatalf("the second answer's error = %v; want a refusal of a session being answered", err)
	}
	if reply := <-first; reply.Fault != "" || !strings.HasPrefix(reply.Text, "FIRST:") {
		t.Fatalf("the first answer = %+v", reply)
	}
	if n := len(processesResuming(t, r.session)); n != 0 {
		t.Fatalf("%d processes resume the session after both answers", n)
	}
}

// TestAnswerRouteVariantsDeclareOnlyCurrentTools covers explicit model compatibility taking
// precedence over provider defaults and the generated override of a priced, unlisted built-in.
// The unrelated requiresToolResultId setting must still change the actual tool-result payload.
func TestAnswerRouteVariantsDeclareOnlyCurrentTools(t *testing.T) {
	for _, tc := range []struct {
		name, modelOverride, providerResultID string
	}{
		{name: "explicit model override", providerResultID: "false", modelOverride: "    modelOverrides:\n      claude-sonnet-5-5:\n        compat:\n          supportsMidConversationToolChanges: true\n          requiresToolResultId: true\n"},
		{name: "priced unlisted built-in", providerResultID: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, anthropicMessages, withRoutes(func(api apiCase, baseURL string) string {
				return builtInRoutes(api, baseURL) +
					"    compat:\n      supportsMidConversationToolChanges: true\n      requiresToolResultId: " + tc.providerResultID + "\n      supportsThinkingBindingControls: false\n" +
					tc.modelOverride
			}))
			for _, search := range []WebSearch{fakeSearch{}, nil} {
				before := len(r.stand.requests())
				r.stand.then(step{body: anthropicMessages.calls(standInUsage, ghView)}, step{body: anthropicMessages.calls(standInUsage, firstReply)})
				req := r.request()
				req.Question.ID = "q-with-search"
				req.Dispatch, req.WebSearch = fakeDispatch{}, search
				want := []string{"dispatch", "gh", "reply", "web_search"}
				if search == nil {
					req.Question.ID = "q-without-search"
					want = []string{"dispatch", "gh", "reply"}
				}
				if reply := r.answer(req); reply.Fault != "" || reply.Kind != Answered {
					t.Fatalf("reply = %+v", reply)
				}
				requests := r.stand.requests()[before:]
				if len(requests) != 2 {
					t.Fatalf("the stand-in got %d requests; want the gh call and the reply", len(requests))
				}
				for i, request := range requests {
					if got := toolNames(t, request.body); !slices.Equal(got, want) {
						t.Errorf("request %d offers %v; want %v", i+1, got, want)
					}
				}
				var request struct {
					Messages []struct {
						Content []struct {
							Type      string `json:"type"`
							ID        string `json:"id"`
							ToolUseID string `json:"tool_use_id"`
						} `json:"content"`
					} `json:"messages"`
				}
				if err := json.Unmarshal(requests[1].body, &request); err != nil {
					t.Fatal(err)
				}
				results := 0
				for _, message := range request.Messages {
					for _, block := range message.Content {
						if block.Type == "tool_result" {
							results++
							if block.ID == "" || block.ID != block.ToolUseID {
								t.Errorf("requiresToolResultId lost: tool result %+v has no matching id alias", block)
							}
						}
					}
				}
				if results == 0 {
					t.Error("the reply's request contains no tool result")
				}
			}
			r.resume(func(ctx context.Context, client *omprpc.Client) error {
				response, err := client.Call(ctx, "get_state", nil)
				if err != nil {
					return err
				}
				var state struct {
					Model struct {
						Compat map[string]any `json:"compat"`
					} `json:"model"`
				}
				if err := json.Unmarshal(response.Data, &state); err != nil {
					return err
				}
				if value, ok := state.Model.Compat["supportsThinkingBindingControls"]; !ok || value != false {
					t.Errorf("the host's resolved thinking-binding setting = %v, present %t; want false", value, ok)
				}
				return nil
			})
		})
	}
}

// TestAnswerRoutesKeepAnUnpricedFallbacksCurrentTools exercises the unlisted, unpriced fallback
// target directly through the pinned host using the engine's generated routes. No engine abort
// races these two captured requests. The subsequent real fallback must still end no_price,
// whether or not its HTTP request beats the abort.
func TestAnswerRoutesKeepAnUnpricedFallbacksCurrentTools(t *testing.T) {
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, nil), func(r *rig) {
		writeFile(t, r.answers.RoutesFile, agentRoutes(openaiResponses, r.stand.baseURL())+
			strings.TrimPrefix(builtInRoutes(anthropicMessages, r.second.baseURL()), "providers:\n"))
	})
	for _, search := range []WebSearch{fakeSearch{}, nil} {
		before := len(r.second.requests())
		r.second.then(step{body: anthropicMessages.text("The fallback target replied.", standInUsage)})
		r.resume(func(ctx context.Context, client *omprpc.Client) error {
			if _, err := client.Call(ctx, "set_model", map[string]string{"provider": anthropicMessages.provider, "modelId": anthropicMessages.model}); err != nil {
				return err
			}
			state, err := client.GetState(ctx)
			if err != nil {
				return err
			}
			if state.Model == nil || state.Model.MaxTokens == r.answers.Bounds.OutputTokens {
				t.Fatalf("fallback target model = %+v; want the unpriced built-in without a generated output-bound override", state.Model)
			}
			req := r.request()
			req.Dispatch, req.WebSearch = fakeDispatch{}, search
			if _, err := client.SetHostTools(ctx, hostTools(req)); err != nil {
				return err
			}
			id, err := client.Prompt(ctx, "Reply without calling a tool.")
			if err != nil {
				return err
			}
			waitPromptResult(t, ctx, client, id)
			_, err = client.Call(ctx, "set_model", map[string]string{"provider": openaiResponses.provider, "modelId": openaiResponses.model})
			return err
		})
		requests := r.second.requests()[before:]
		if len(requests) != 1 {
			t.Fatalf("the fallback target got %d direct requests; want one", len(requests))
		}
		want := []string{"dispatch", "gh", "reply", "web_search"}
		if search == nil {
			want = []string{"dispatch", "gh", "reply"}
		}
		if got := toolNames(t, requests[0].body); !slices.Equal(got, want) {
			t.Errorf("the unpriced fallback target offers %v; want %v", got, want)
		}
	}
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fallbackChain, "{}")
	reply := r.answer(req)
	if reply.Fault != NoPrice || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 2 ||
		!strings.Contains(reply.Detail, "model call 2 on anthropic/claude-sonnet-5-5, which answers.prices does not price") {
		t.Fatalf("reply = %+v; want no_price on the fallback's second call with nothing to post", reply)
	}
}

// TestAnswerRefusesARoutesFileWhoseCompatIsNotAnObject checks New refuses a present compat that
// is not an object with string keys at each route level. It also checks model, modelOverrides and
// headers mappings with keys that are not strings.
// The error names the file, provider and model (when applicable).
// No model request is sent.
// Valid compat maps are covered by TestAnswerRouteVariantsDeclareOnlyCurrentTools.
func TestAnswerRefusesARoutesFileWhoseCompatIsNotAnObject(t *testing.T) {
	const listed = "answer-compat-validation"
	api := anthropicMessages
	r := newRig(t, api, withRoutes(builtInRoutes))
	for _, tc := range []struct {
		name, add, model, problem string
	}{
		{name: "provider null", add: "    compat: null\n"},
		{name: "provider sequence", add: "    compat: [true]\n"},
		{name: "listed model scalar", add: "    models:\n      - id: " + listed + "\n        compat: false\n", model: listed},
		{name: "listed model sequence", add: "    models:\n      - id: " + listed + "\n        compat: [true]\n", model: listed},
		{name: "model override sequence", add: "    modelOverrides:\n      " + api.model + ":\n        compat: [true]\n", model: api.model},
		{name: "listed model non-string key", add: "    models:\n      - id: " + listed + "\n        1: x\n", model: listed, problem: "mapping has a key that is not a string"},
		{name: "model override non-string key", add: "    modelOverrides:\n      " + api.model + ":\n        1: x\n", model: api.model, problem: "mapping has a key that is not a string"},
		{name: "modelOverrides non-string key", add: "    modelOverrides:\n      1: x\n", problem: "modelOverrides is not an object with string keys"},
		{name: "provider headers non-string key", add: "    headers:\n      1: x\n      x-api-key: agents-own-key\n", problem: "headers is not an object with string keys"},
		{name: "listed model headers non-string key", add: "    models:\n      - id: " + listed + "\n        headers:\n          1: x\n          x-api-key: agents-own-key\n", model: listed, problem: "headers is not an object with string keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, r.answers.RoutesFile, builtInRoutes(api, r.stand.baseURL())+tc.add)
			before := len(r.stand.requests())
			_, err := New(Config{OMP: r.engine.omp, Dir: t.TempDir(), Answers: r.answers, Environ: r.engine.environ, Start: r.engine.start})
			if err == nil {
				t.Fatal("New took the routes file; want it refused")
			}
			problem := tc.problem
			if problem == "" {
				problem = "compat is not an object with string keys"
			}
			want := []string{r.answers.RoutesFile, "provider " + api.provider, problem}
			if tc.model != "" {
				want = append(want, "model "+tc.model)
			}
			for _, part := range want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("New's error %q does not name %q", err, part)
				}
			}
			if got := len(r.stand.requests()) - before; got != 0 {
				t.Errorf("the refused routes file admitted %d model requests; want none", got)
			}
		})
	}
}
