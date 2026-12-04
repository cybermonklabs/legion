package answer

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// mcpServerVariable makes the test binary an MCP server over its stdin and stdout (TestMain), the
// server a test places in the engine's configuration directory.
const mcpServerVariable = "LEGION_ANSWER_TEST_MCP_SERVER"

// addedTool is the name of the tool an extension or MCP server in the configuration directory
// adds.
const addedTool = "added_probe"

func TestMain(m *testing.M) {
	if os.Getenv(mcpServerVariable) == "1" {
		serveMCP()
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

// fakeDispatch and fakeSearch are tools a request offers that no test's stand-in calls.
type fakeDispatch struct{}

func (fakeDispatch) Run(context.Context, dispatchtool.Call) dispatchtool.Result {
	return dispatchtool.Result{Output: "read", Ran: true}
}

type fakeSearch struct{}

func (fakeSearch) Run(context.Context, websearch.Call) websearch.Result {
	return websearch.Result{Output: "found"}
}

// TestAnswerOffersTheLoopToolsAndNoOther runs the pinned Oh My Pi with a stand-in Anthropic endpoint
// that captures each request: every request of an answer offering every tool lists reply, gh,
// dispatch and web_search and no other, and every request of an answer on the same session that
// offers no web_search lists reply, gh and dispatch alone.
func TestAnswerOffersTheLoopToolsAndNoOther(t *testing.T) {
	r := newRig(t, anthropicMessages)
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
			for i, request := range requests {
				if got := toolNames(t, request.body); !slices.Equal(got, tc.want) {
					t.Errorf("request %d offers %v; want %v", i+1, got, tc.want)
				}
			}
		})
	}
}

// TestAnswerRefusesAToolAddedInTheConfigurationDirectory places, in the engine's configuration
// directory, a custom tool module and an MCP server, each of which adds a tool that --no-tools and
// --no-extensions do not keep out. The engine reads the added tool in get_state's list and sends no
// prompt: the stand-in gets no model call, the reply is the tool_list fault naming the tool with
// no text to post, and the session holds no question. That the loop then posts nothing and passes
// the question to the controller is internal/answerloop's to show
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
			config, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"added": map[string]any{
				"command": testBinary, "args": []string{"-test.run=^$"}, "env": map[string]string{mcpServerVariable: "1"},
			}}})
			writeFile(t, filepath.Join(agentDir, "mcp.json"), string(config))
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
	config, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"added": map[string]any{
		"command": testBinary, "args": []string{"-test.run=^$"}, "env": map[string]string{mcpServerVariable: "1"},
	}}})
	writeFile(t, filepath.Join(r.dir, "agent-work", ".mcp.json"), string(config))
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
