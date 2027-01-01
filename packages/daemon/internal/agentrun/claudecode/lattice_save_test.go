package claudecode_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
)

// These cases run the agent program as the launcher starts it for the implementer: Prepare,
// Command and Open start the pinned ACP adapter (packages/daemon/docker/claude-code-acp), which
// runs the pinned Claude Code (.claude-code-pin), and session/new names the built claude-envoy
// plugin, and for a Lattice pod its Lattice save hook's plugin, in _meta.claudeCode.options.plugins.
// A stand-in model asks for one tool call, and each case reads the model request that carries the
// tool's result. No Bazel target supplies the adapter, so the cases run only where these variables
// name the adapter, Claude Code and the plugin; node and bun come from PATH.
const (
	liveAdapterVariable = "LEGION_TEST_CLAUDE_ACP"
	liveClaudeVariable  = "LEGION_TEST_CLAUDE"
	livePluginVariable  = "LEGION_TEST_CLAUDE_PLUGIN_DIR"

	latticeServer = "https://lattice.example.test:8443"
	saveReceipt   = `{"workingCopy":"/legion/workspaces/acme/widgets/demo-1","state":"stored","reason":"saved for the tool","notCovered":["/legion/scratch","build/out"]}`
	saveLine      = "Lattice save of /legion/workspaces/acme/widgets/demo-1: stored (saved for the tool). Not covered: /legion/scratch, build/out."
	writeThenFail = "printf saved > written.txt; exit 3"
	livePrompt    = "Do the step of the task."
)

type liveProgram struct {
	node, adapter, claude, plugin string
}

func liveProgramOrSkip(t *testing.T) liveProgram {
	t.Helper()
	program := liveProgram{
		adapter: os.Getenv(liveAdapterVariable),
		claude:  os.Getenv(liveClaudeVariable),
		plugin:  os.Getenv(livePluginVariable),
	}
	if program.adapter == "" || program.claude == "" || program.plugin == "" {
		t.Skipf("set %s to the adapter's dist/index.js, %s to the Claude Code binary and %s to a built claude-envoy plugin",
			liveAdapterVariable, liveClaudeVariable, livePluginVariable)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("the adapter runs on node, which is not on PATH: %v", err)
	}
	if _, err := exec.LookPath("bun"); err != nil {
		t.Fatalf("the plugin's hooks run on bun, which is not on PATH: %v", err)
	}
	program.node = node
	for _, path := range []*string{&program.adapter, &program.claude, &program.plugin} {
		if *path, err = filepath.Abs(*path); err != nil {
			t.Fatal(err)
		}
	}
	return program
}

// modelStandIn answers a model request that offers the tool, holds the prompt and carries no
// tool result with one call of the tool, and every other request with a short text. It keeps the
// body of each request.
type modelStandIn struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

type modelMessage struct {
	Content json.RawMessage `json:"content"`
}

func carriesToolResult(messages []modelMessage) bool {
	for _, message := range messages {
		var blocks []map[string]any
		if json.Unmarshal(message.Content, &blocks) != nil {
			continue
		}
		if slices.ContainsFunc(blocks, func(block map[string]any) bool { return block["type"] == "tool_result" }) {
			return true
		}
	}
	return false
}

func newModelStandIn(t *testing.T, tool string, input map[string]any) *modelStandIn {
	t.Helper()
	m := &modelStandIn{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			_, _ = io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/messages") {
			http.NotFound(w, r)
			return
		}
		m.mu.Lock()
		m.requests = append(m.requests, string(body))
		index := len(m.requests)
		m.mu.Unlock()
		var request struct {
			Stream   bool             `json:"stream"`
			Messages []modelMessage   `json:"messages"`
			Tools    []map[string]any `json:"tools"`
		}
		_ = json.Unmarshal(body, &request)
		offered := slices.ContainsFunc(request.Tools, func(offer map[string]any) bool { return offer["name"] == tool })
		call := offered && !carriesToolResult(request.Messages) && strings.Contains(string(body), livePrompt)
		id := fmt.Sprintf("msg_%d", index)
		if !request.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"`+id+`","type":"message","role":"assistant","model":"standin-model","content":[{"type":"text","text":"Done."}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		}
		start := map[string]any{"type": "text", "text": ""}
		delta := map[string]any{"type": "text_delta", "text": "Done."}
		stop := "end_turn"
		if call {
			arguments, _ := json.Marshal(input)
			start = map[string]any{"type": "tool_use", "id": "toolu_" + id, "name": tool, "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(arguments)}
			stop = "tool_use"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []map[string]any{
			{"type": "message_start", "message": map[string]any{
				"id": id, "type": "message", "role": "assistant", "model": "standin-model", "content": []any{},
				"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
			}},
			{"type": "content_block_start", "index": 0, "content_block": start},
			{"type": "content_block_delta", "index": 0, "delta": delta},
			{"type": "content_block_stop", "index": 0},
			{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 1}},
			{"type": "message_stop"},
		} {
			data, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

// resultRequest is the first model request that carries a tool's result.
func (m *modelStandIn) resultRequest(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, body := range m.requests {
		var request struct {
			Messages []modelMessage `json:"messages"`
		}
		if json.Unmarshal([]byte(body), &request) == nil && carriesToolResult(request.Messages) {
			return body
		}
	}
	t.Fatalf("none of the %d model requests carried a tool result", len(m.requests))
	return ""
}

// launcherStandIn is a Lattice pod's launcher: it answers each save request on its Unix socket
// with one receipt, and keeps the method, path and cwd of each.
type launcherStandIn struct {
	socket string
	mu     sync.Mutex
	saves  []string
}

func newLauncherStandIn(t *testing.T) *launcherStandIn {
	t.Helper()
	dir, err := os.MkdirTemp("", "lsave-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l := &launcherStandIn{socket: filepath.Join(dir, "save.sock")}
	listener, err := net.Listen("unix", l.socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Cwd string `json:"cwd"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		l.mu.Lock()
		l.saves = append(l.saves, r.Method+" "+r.URL.Path+" "+body.Cwd)
		l.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, saveReceipt)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return l
}

func (l *launcherStandIn) received() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.saves)
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type programPipes struct {
	io.Reader
	io.WriteCloser
}

type liveRun struct {
	work, next string
	saves      []string
}

// run starts the program as the launcher does, gives it one prompt, and returns once the turn
// has ended. input gives the tool's input from the working directory. withPlugin adds the Lattice
// save hook's plugin, legion/lattice in the built plugin, to the adapter's plugins, as the daemon
// does for a Lattice pod alone (claudelaunch.LatticePluginDir); withServer sets
// LEGION_LATTICE_SERVER. LEGION_LATTICE_SAVE_SOCKET names the launcher stand-in in every run.
func (p liveProgram) run(t *testing.T, tool string, input func(work string) map[string]any, prepare func(work string), withPlugin, withServer bool) liveRun {
	t.Helper()
	root := t.TempDir()
	work, config, home := filepath.Join(root, "work"), filepath.Join(root, "config"), filepath.Join(root, "home")
	for _, dir := range []string{work, config, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if prepare != nil {
		prepare(work)
	}
	temporary, err := os.MkdirTemp("", "ccl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temporary) })
	roleText := filepath.Join(root, "role.md")
	if err := os.WriteFile(roleText, []byte("You are the implementer."), 0o600); err != nil {
		t.Fatal(err)
	}
	launcher := newLauncherStandIn(t)
	model := newModelStandIn(t, tool, input(work))
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + temporary,
		"ANTHROPIC_BASE_URL=" + model.URL, "ANTHROPIC_API_KEY=sk-ant-standin", "ANTHROPIC_MODEL=standin-model",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"DISABLE_NON_ESSENTIAL_MODEL_CALLS=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"LEGION_LATTICE_SAVE_SOCKET=" + launcher.socket,
	}
	if withServer {
		env = append(env, "LEGION_LATTICE_SERVER="+latticeServer, "LEGION_LATTICE_WORKSPACE=/legion/workspaces/acme/widgets/demo-1")
	}
	plugins := []string{p.plugin}
	if withPlugin {
		plugins = append(plugins, filepath.Join(p.plugin, "legion", "lattice"))
	}
	claude, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{p.node, p.adapter}, Claude: p.claude, Environment: env, Directory: work,
		ConfigDir: config, Temporary: temporary, Socket: filepath.Join(temporary, "agent.sock"),
		RoleText: roleText, Plugins: plugins,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	command := claude.Command()
	process := exec.Command(command.Argv[0], command.Argv[1:]...)
	process.Env, process.Dir = command.Environment, command.Directory
	stderr := &lockedBuffer{}
	process.Stderr = stderr
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.Process.Kill()
		_ = process.Wait()
		if t.Failed() {
			t.Logf("the adapter's stderr:\n%s", stderr.String())
		}
	})
	conn, err := acpclient.Connect(ctx, programPipes{stdout, stdin}, acpclient.Options{
		Client: acp.Implementation{Name: "legion", Version: "1"}, Handler: agentruntest.Deaf{},
	})
	if err != nil {
		t.Fatalf("connect to the adapter: %v", err)
	}
	defer func() { _ = conn.Close() }()
	session, err := claude.Open(ctx, conn, "")
	if err != nil {
		t.Fatalf("open the conversation: %v", err)
	}
	response, err := session.Prompt(ctx, acp.PromptRequest{SessionId: session.ID(), Prompt: []acp.ContentBlock{acp.TextBlock(livePrompt)}})
	if err != nil {
		t.Fatalf("the turn: %v", err)
	}
	if response.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("the turn ended with %q, want %q", response.StopReason, acp.StopReasonEndTurn)
	}
	return liveRun{work: work, next: model.resultRequest(t), saves: launcher.received()}
}

func wantWritten(t *testing.T, work string) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(work, "written.txt"))
	if err != nil || string(text) != "saved" {
		t.Fatalf("the Bash call wrote %q (%v), want %q", text, err, "saved")
	}
}

func TestTheAgentProgramRunsThePluginsLatticeSaveHook(t *testing.T) {
	program := liveProgramOrSkip(t)
	bash := func(string) map[string]any {
		return map[string]any{"command": writeThenFail, "description": "Write a file, then fail"}
	}

	t.Run("a Bash call that writes and then fails gives the next model request the receipt", func(t *testing.T) {
		run := program.run(t, "Bash", bash, nil, true, true)
		wantWritten(t, run.work)
		if !strings.Contains(run.next, saveLine) {
			t.Errorf("the model request after the call lacks the receipt %q", saveLine)
		}
		resolved, err := filepath.EvalSymlinks(run.work)
		if err != nil {
			t.Fatal(err)
		}
		if len(run.saves) != 1 || (run.saves[0] != "POST /save "+run.work && run.saves[0] != "POST /save "+resolved) {
			t.Errorf("the launcher got %q, want one POST /save for %s", run.saves, run.work)
		}
	})

	t.Run("a Read sends no save request and the next model request has no receipt", func(t *testing.T) {
		read := func(work string) map[string]any { return map[string]any{"file_path": filepath.Join(work, "notes.txt")} }
		notes := func(work string) {
			if err := os.WriteFile(filepath.Join(work, "notes.txt"), []byte("the notes of the task\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		run := program.run(t, "Read", read, notes, true, true)
		if !strings.Contains(run.next, "the notes of the task") {
			t.Error("the model request after the Read lacks the file's text")
		}
		if strings.Contains(run.next, "Lattice save") {
			t.Error("the model request after the Read has a save line")
		}
		if len(run.saves) != 0 {
			t.Errorf("the launcher got %q, want nothing", run.saves)
		}
	})

	// The control: the same Bash call with the Lattice plugin and the hook's own guard off (no
	// LEGION_LATTICE_SERVER and no LEGION_LATTICE_WORKSPACE). The tool writes, the launcher gets
	// nothing, and the receipt check fails.
	t.Run("the control: with no Lattice server the same Bash call sends nothing and the receipt check fails", func(t *testing.T) {
		run := program.run(t, "Bash", bash, nil, true, false)
		wantWritten(t, run.work)
		if strings.Contains(run.next, saveLine) {
			t.Error("the model request after the call has the receipt with the hook off")
		}
		if len(run.saves) != 0 {
			t.Errorf("the launcher got %q, want nothing", run.saves)
		}
	})

	// A pod whose workspace uses no Lattice gets no Lattice plugin, so no save hook starts, even
	// where the pod's environment names a Lattice server, a Lattice workspace and a save socket.
	t.Run("with Lattice off the adapter loads no save hook: a Bash call sends nothing even with the Lattice variables set", func(t *testing.T) {
		run := program.run(t, "Bash", bash, nil, false, true)
		wantWritten(t, run.work)
		if len(run.saves) != 0 {
			t.Errorf("the launcher got %q, want nothing", run.saves)
		}
		if strings.Contains(run.next, saveLine) {
			t.Error("the model request after the call has the receipt with no Lattice plugin")
		}
	})
}
