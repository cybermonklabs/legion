package codex

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/localsocket"
	"github.com/sjawhar/envoy/envoytools"
)

type viewRegistrar struct {
	session   string
	described atomic.Int32
}

func (r *viewRegistrar) Register(context.Context, abi.Registration) (abi.Answer, error) {
	return abi.Answer{}, nil
}
func (r *viewRegistrar) Follow(context.Context, []string) (abi.FollowAnswer, error) {
	return abi.FollowAnswer{}, nil
}
func (r *viewRegistrar) Unfollow(context.Context, []string) (abi.FollowAnswer, error) {
	return abi.FollowAnswer{}, nil
}
func (r *viewRegistrar) Role(context.Context, string) (abi.RoleAnswer, error) {
	return abi.RoleAnswer{}, nil
}
func (r *viewRegistrar) End(context.Context) error { return nil }
func (r *viewRegistrar) Describe(context.Context) (abi.SessionView, error) {
	r.described.Add(1)
	return abi.SessionView{Session: r.session, MachineID: "pod-1", Dir: "/work/project", Title: "codex", Connected: true}, nil
}

func shortRuntime(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func enabledEnvironment(t *testing.T, runtime string) map[string]string {
	t.Helper()
	settings := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(settings, []byte(`{"envoy":{"enabled":true,"url":"http://127.0.0.1:9","token":"t"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"ENVOY_CONFIG_FILE": settings, "XDG_RUNTIME_DIR": runtime, "HOME": t.TempDir()}
}

func lookupOf(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) { v, ok := env[key]; return v, ok }
}

func serveThreadSocket(t *testing.T, env map[string]string, thread string) *viewRegistrar {
	t.Helper()
	path, err := ThreadSocket(thread, func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	reg := &viewRegistrar{session: thread}
	if err := localsocket.Start(t.Context(), path, thread, func(string) localsocket.Binding {
		return localsocket.Binding{Registrar: reg, Recent: func(int) []abi.Message { return nil }}
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

type runner interface {
	Run(context.Context, mcp.Transport) error
}

func connect(t *testing.T, server runner) *mcp.ClientSession {
	t.Helper()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Run(ctx, serverSide) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "codex", Version: "0.171.0"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func resultText(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func call(t *testing.T, session *mcp.ClientSession, name string, meta mcp.Meta, args any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Meta: meta, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

var testDispatchTool = &mcp.Tool{Name: "dispatch", Description: "Run dispatch.", InputSchema: map[string]any{"type": "object"}}

func serverFor(t *testing.T, env map[string]string, dispatch func(thread string) mcp.ToolHandler) *Server {
	t.Helper()
	options := ServerOptions{Version: "1.2.3", Lookup: lookupOf(env)}
	if dispatch != nil {
		options.DispatchTool, options.Dispatch = testDispatchTool, dispatch
	}
	server, err := NewServer(options)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func TestEachThreadCallsThroughItsOwnSocket(t *testing.T) {
	env := enabledEnvironment(t, shortRuntime(t))
	parent := serveThreadSocket(t, env, threadA)
	child := serveThreadSocket(t, env, threadB)
	session := connect(t, serverFor(t, env, nil))
	for _, row := range []struct {
		caller, thread, other string
		reg                   *viewRegistrar
	}{
		{threadA, threadA, threadB, parent},
		{threadB, threadB, threadA, child},
		{strings.ToUpper(threadB), threadB, threadA, child},
		{threadA, threadA, threadB, parent},
	} {
		before := row.reg.described.Load()
		result := call(t, session, "envoy_whoami", mcp.Meta{"threadId": row.caller}, map[string]any{})
		text := resultText(result)
		if result.IsError || !strings.Contains(text, row.thread) || strings.Contains(text, row.other) {
			t.Fatalf("envoy_whoami from thread %s answered (error %t):\n%s", row.caller, result.IsError, text)
		}
		if row.reg.described.Load() == before {
			t.Fatalf("the call from thread %s did not reach that thread's socket", row.caller)
		}
	}
}

func TestACallThatNamesNoThreadRunsNothing(t *testing.T) {
	env := enabledEnvironment(t, shortRuntime(t))
	reg := serveThreadSocket(t, env, threadA)
	var dispatched atomic.Int32
	session := connect(t, serverFor(t, env, func(string) mcp.ToolHandler {
		return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			dispatched.Add(1)
			return &mcp.CallToolResult{}, nil
		}
	}))
	for _, meta := range []mcp.Meta{nil, {"threadId": ""}, {"threadId": "../x"}, {"threadId": "a b"}, {"threadId": 7}} {
		for _, name := range []string{"envoy_whoami", "dispatch"} {
			result := call(t, session, name, meta, map[string]any{"args": []string{"whoami"}})
			if !result.IsError || !strings.Contains(resultText(result), "thread") {
				t.Fatalf("%s with _meta %v = error %t, %q; want a refusal that names the missing thread", name, meta, result.IsError, resultText(result))
			}
		}
	}
	if reg.described.Load() != 0 || dispatched.Load() != 0 {
		t.Fatalf("calls with no thread reached a socket %d times and the dispatch tool %d times", reg.described.Load(), dispatched.Load())
	}
}

func TestDispatchRunsOnTheCallingThreadsRunner(t *testing.T) {
	env := enabledEnvironment(t, shortRuntime(t))
	var mu sync.Mutex
	var made []string
	session := connect(t, serverFor(t, env, func(bound string) mcp.ToolHandler {
		mu.Lock()
		made = append(made, bound)
		mu.Unlock()
		return func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "bound=" + bound + " meta=" + req.Params.Meta["threadId"].(string) + " args=" + string(req.Params.Arguments)}}}, nil
		}
	}))
	for _, thread := range []string{threadB, threadA, threadB} {
		got := resultText(call(t, session, "dispatch", mcp.Meta{"threadId": thread}, map[string]any{"args": []string{"issue", "read", "INFRA-1"}}))
		want := "bound=" + thread + " meta=" + thread + ` args={"args":["issue","read","INFRA-1"]}`
		if got != want {
			t.Fatalf("dispatch from %s = %q, want %q", thread, got, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(made, []string{threadB, threadA}) {
		t.Fatalf("dispatch runners were made for %v, want one for each calling thread in the order of first call", made)
	}
}

func TestTheConnectionListsTheEnvoyCatalogueAndTheDispatchTool(t *testing.T) {
	env := enabledEnvironment(t, shortRuntime(t))
	session := connect(t, serverFor(t, env, func(string) mcp.ToolHandler { return nil }))
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	var want []string
	for _, tool := range envoytools.Tools() {
		want = append(want, tool.Name)
	}
	want = append(want, "dispatch")
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) || !slices.Contains(names, "envoy_whoami") {
		t.Fatalf("listed tools %v, want %v", names, want)
	}
	if got := session.InitializeResult().Instructions; !strings.Contains(got, "use the `dispatch` tool") {
		t.Fatalf("the Codex instructions %q do not point Dispatch work at the dispatch tool", got)
	}
	without := connect(t, serverFor(t, env, nil))
	listed, err = without.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "dispatch" {
			t.Fatal("a server with no dispatch runner lists the dispatch tool")
		}
	}
}

func TestACancelledCallStopsTheThreadsCall(t *testing.T) {
	env := enabledEnvironment(t, shortRuntime(t))
	entered, stopped := make(chan struct{}), make(chan struct{})
	session := connect(t, serverFor(t, env, func(string) mcp.ToolHandler {
		return func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			close(entered)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		}
	}))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "dispatch", Meta: mcp.Meta{"threadId": threadA}, Arguments: map[string]any{"args": []string{"search"}}})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the dispatch call never reached the thread's runner")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the client's call did not cancel the thread's call")
	}
	if err := <-done; err == nil {
		t.Fatal("the cancelled call returned no error to the client")
	}
}

func TestThreadSocketIsStableShortAndPrivate(t *testing.T) {
	shape := regexp.MustCompile(`^/run/user/1000/codex-envoy/cx-[0-9a-f]{16}\.sock$`)
	env := func(key string) string {
		return map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000", "HOME": "/home/u"}[key]
	}
	a, err := ThreadSocket(threadA, env)
	if err != nil || !shape.MatchString(a) {
		t.Fatalf("ThreadSocket(%s) = %q, %v", threadA, a, err)
	}
	if again, _ := ThreadSocket(threadA, env); again != a {
		t.Fatalf("the socket of one thread moved: %q then %q", a, again)
	}
	if upper, _ := ThreadSocket(strings.ToUpper(threadA), env); upper != a {
		t.Fatalf("the upper-case id of a thread names another socket: %q, not %q", upper, a)
	}
	if b, _ := ThreadSocket(threadB, env); b == a {
		t.Fatal("two threads share one socket")
	}
	long := "/" + strings.Repeat("r", 90)
	fallback, err := ThreadSocket(threadA, func(key string) string {
		return map[string]string{"XDG_RUNTIME_DIR": long, "HOME": "/home/u"}[key]
	})
	if err != nil || !strings.HasPrefix(fallback, "/home/u/.codex/codex-envoy/cx-") || len(fallback) > 100 {
		t.Fatalf("with a long runtime directory, ThreadSocket = %q, %v; want the home fallback within 100 bytes", fallback, err)
	}
	codexHome, err := ThreadSocket(threadA, func(key string) string {
		return map[string]string{"XDG_RUNTIME_DIR": long, "CODEX_HOME": "/home/u/.config/codex", "HOME": "/home/u"}[key]
	})
	if err != nil || !strings.HasPrefix(codexHome, "/home/u/.config/codex/codex-envoy/cx-") {
		t.Fatalf("with CODEX_HOME set and a long runtime directory, ThreadSocket = %q, %v", codexHome, err)
	}
	for _, bad := range []string{"", "../x", "a/b", "a b"} {
		if got, err := ThreadSocket(bad, env); err == nil {
			t.Fatalf("ThreadSocket(%q) = %q with no error", bad, got)
		}
	}
	if got, err := ThreadSocket(threadA, func(string) string { return "" }); err == nil {
		t.Fatalf("with no private base, ThreadSocket = %q with no error", got)
	}
}
