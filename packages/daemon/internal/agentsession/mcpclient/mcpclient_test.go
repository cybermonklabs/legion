package mcpclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// serverBinaryEnv names the test server binary's runfile under Bazel (BUILD.bazel); go test builds
// it.
const serverBinaryEnv = "LEGION_MCPTESTSERVER"

var serverBuild struct {
	once      sync.Once
	dir, path string
	err       error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if serverBuild.dir != "" {
		if err := os.RemoveAll(serverBuild.dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove the built test server:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

// serverBinary is the path of the mcptestserver binary, in a directory every user may enter, so a
// tool user can run it.
func serverBinary(t testing.TB) string {
	t.Helper()
	if path := os.Getenv(serverBinaryEnv); path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
		}
		return path
	}
	serverBuild.once.Do(func() {
		dir, err := os.MkdirTemp("", "mcptestserver-")
		if err == nil {
			err = os.Chmod(dir, 0o755)
		}
		if err != nil {
			serverBuild.err = err
			return
		}
		serverBuild.dir, serverBuild.path = dir, filepath.Join(dir, "mcptestserver")
		if out, err := exec.Command("go", "build", "-o", serverBuild.path, "./testserver/mcptestserver").CombinedOutput(); err != nil {
			serverBuild.err = fmt.Errorf("go build the test server: %v\n%s", err, out)
		}
	})
	if serverBuild.err != nil {
		t.Fatal(serverBuild.err)
	}
	return serverBuild.path
}

var (
	rootID    = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	parentID  = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	sessionID = uuid.MustParse("33333333-3333-4333-8333-333333333333")
)

// allTools is the test server's tools as List sorts them.
var allTools = []string{"a", "add_tool", "b", "big", "block", "echo"}

// recordPath is a record file in a directory of the test's own that every user may write.
func recordPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "record.jsonl")
}

// stdioSpec runs the test server on stdio, speaking protocols and appending to record, with one
// environment variable of its own.
func stdioSpec(t testing.TB, name string, protocols []string, record string) ServerSpec {
	return ServerSpec{
		Name: name, Type: TypeStdio, Command: serverBinary(t),
		Args: []string{"--protocols", strings.Join(protocols, ","), "--record", record},
		Env:  map[string]string{"MCP_TEST_SPEC": "1"}, Placement: hooks.PlacementExecutor,
		Source: hooks.Source{Kind: hooks.SourceDeployment, Name: hooks.SourceDeployment},
	}
}

// httpServer is the test server on Streamable HTTP in this process, and its endpoint and record.
func httpServer(t *testing.T, protocols []string) (*testserver.Server, string, string) {
	t.Helper()
	record := recordPath(t)
	s, err := testserver.New(protocols).Record(record)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	// Cleanups run last first: a block call still waiting ends before the server's close waits for
	// its connection.
	t.Cleanup(s.Release)
	return s, ts.URL + "/mcp", record
}

func httpSpec(name, endpoint string) ServerSpec {
	return ServerSpec{Name: name, Type: TypeHTTP, URL: endpoint, Placement: hooks.PlacementDriver,
		Source: hooks.Source{Kind: hooks.SourceDeployment, Name: hooks.SourceDeployment}}
}

// spec is a server named name on transport, speaking protocols, with the record it appends to.
func spec(t *testing.T, transport, name string, protocols []string) (ServerSpec, string) {
	t.Helper()
	if transport == TypeStdio {
		record := recordPath(t)
		return stdioSpec(t, name, protocols, record), record
	}
	_, endpoint, record := httpServer(t, protocols)
	return httpSpec(name, endpoint), record
}

// newManager is a Manager whose connections close when the test ends.
func newManager(t *testing.T, o Options) *Manager {
	t.Helper()
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))
	}
	m := NewManager(o)
	t.Cleanup(m.Shutdown)
	return m
}

func readRecord(t *testing.T, path string) []testserver.Line {
	t.Helper()
	lines, err := testserver.ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// linesOf is the lines of kind, and for calls of tool when tool is set.
func linesOf(lines []testserver.Line, kind, tool string) []testserver.Line {
	var out []testserver.Line
	for _, l := range lines {
		if l.Kind == kind && (tool == "" || l.Tool == tool) {
			out = append(out, l)
		}
	}
	return out
}

// lineFor is the line of kind for the JSON-RPC request id, once it is in the record.
func lineFor(t *testing.T, record, kind string, id json.RawMessage) testserver.Line {
	t.Helper()
	return testwait.Until(t, kind+" line of request "+string(id)+" in "+record, func() (testserver.Line, bool) {
		for _, l := range linesOf(readRecord(t, record), kind, "") {
			if bytes.Equal(l.ID, id) {
				return l, true
			}
		}
		return testserver.Line{}, false
	})
}

func toolNames(tools []Tool) []string {
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

// A server is listed at the protocol it negotiates: 2026-07-28 when it speaks it, 2025-11-25 when
// that is its newest, and below that it is unavailable, naming its version, with no tools.
func TestProtocols(t *testing.T) {
	t.Parallel()
	cases := []struct {
		protocol, err string
	}{
		{"2026-07-28", ""},
		{"2025-11-25", ""},
		{"2025-06-18", "protocol 2025-06-18 below 2025-11-25"},
	}
	for _, transport := range []string{TypeStdio, TypeHTTP} {
		for _, c := range cases {
			t.Run(transport+"/"+c.protocol, func(t *testing.T) {
				t.Parallel()
				s, _ := spec(t, transport, "srv", []string{c.protocol})
				got := newManager(t, Options{}).List(testwait.Context(t), ConnKey{Server: s.Name}, s)
				if got.Server != "srv" || got.Protocol != c.protocol || got.Placement != s.Placement {
					t.Fatalf("List = %+v; want server srv, protocol %s, placement %s", got.ServerStatus, c.protocol, s.Placement)
				}
				if c.err != "" {
					if got.Status != StatusUnavailable || got.Error != c.err || len(got.Tools) != 0 {
						t.Fatalf("List = %+v, %d tools; want unavailable %q and no tools", got.ServerStatus, len(got.Tools), c.err)
					}
					return
				}
				if got.Status != StatusOK || got.Error != "" || !slices.Equal(toolNames(got.Tools), allTools) {
					t.Fatalf("List = %+v, tools %v; want ok and %v", got.ServerStatus, toolNames(got.Tools), allTools)
				}
				echo := got.Tools[slices.Index(allTools, "echo")]
				var schema map[string]any
				if err := json.Unmarshal(echo.InputSchema, &schema); err != nil || schema["required"] == nil || echo.Description == "" {
					t.Fatalf("echo = %+v; want its description and input schema", echo)
				}
			})
		}
	}
}

// Every call carries the session's identity in _meta: a child's call the six keys and
// traceparent, with subagent a JSON bool, and a root's call no parentSessionId.
func TestMeta(t *testing.T) {
	t.Parallel()
	child := Meta{Session: sessionID, Root: rootID, Parent: &parentID, Subagent: true, Agent: "reviewer", CallID: "t1s1_toolu_1",
		Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}
	root := Meta{Session: rootID, Root: rootID, Agent: "implementer", CallID: "t2s1_toolu_2"}
	want := map[string]map[string]any{
		"child": {
			legionacp.KeySessionID: sessionID.String(), legionacp.KeyRootSessionID: rootID.String(), legionacp.KeyParentSessionID: parentID.String(),
			legionacp.KeySubagent: true, legionacp.KeyAgent: "reviewer", legionacp.KeyToolCallID: "t1s1_toolu_1", MetaTraceparent: child.Traceparent,
		},
		"root": {
			legionacp.KeySessionID: rootID.String(), legionacp.KeyRootSessionID: rootID.String(), legionacp.KeySubagent: false,
			legionacp.KeyAgent: "implementer", legionacp.KeyToolCallID: "t2s1_toolu_2",
		},
	}
	for _, transport := range []string{TypeStdio, TypeHTTP} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			s, record := spec(t, transport, "srv", nil)
			m := newManager(t, Options{})
			for _, meta := range []Meta{child, root} {
				if out, err := m.Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "echo", json.RawMessage(`{"text":"hi"}`), meta); err != nil || out.Status != StatusOK {
					t.Fatalf("Call = %+v, %v; want ok", out, err)
				}
			}
			calls := linesOf(readRecord(t, record), testserver.KindCall, "echo")
			if len(calls) != 2 {
				t.Fatalf("the server recorded %d echo calls, want 2", len(calls))
			}
			for i, name := range []string{"child", "root"} {
				got := map[string]any{}
				for k, v := range calls[i].Meta {
					if strings.HasPrefix(k, legionacp.Namespace+"/") || k == MetaTraceparent {
						got[k] = v
					}
				}
				if v, ok := got[legionacp.KeySubagent].(bool); !ok {
					t.Fatalf("the %s call's subagent is %T, want bool", name, got[legionacp.KeySubagent])
				} else if v != want[name][legionacp.KeySubagent] {
					t.Fatalf("the %s call's subagent is %v, want %v", name, v, want[name][legionacp.KeySubagent])
				}
				if !maps.Equal(got, want[name]) {
					t.Fatalf("the %s call's _meta = %v, want %v", name, got, want[name])
				}
			}
		})
	}
}

// A tool's model name is mcp__<server>__<tool> with every character outside [A-Za-z0-9_-] made _,
// the same every time, and List names each tool so.
func TestNames(t *testing.T) {
	t.Parallel()
	if got := ModelName("a.b", "x-y"); got != "mcp__a_b__x-y" {
		t.Fatalf(`ModelName("a.b", "x-y") = %q, want "mcp__a_b__x-y"`, got)
	}
	if a, b := ModelName("srv one", "do/it"), ModelName("srv one", "do/it"); a != b || a != "mcp__srv_one__do_it" {
		t.Fatalf("ModelName gave %q and %q, want mcp__srv_one__do_it twice", a, b)
	}
	s, _ := spec(t, TypeStdio, "a.b", nil)
	got := newManager(t, Options{}).List(testwait.Context(t), ConnKey{Server: s.Name}, s)
	if got.Status != StatusOK || len(got.Tools) != len(allTools) {
		t.Fatalf("List = %+v; want ok and %d tools", got.ServerStatus, len(allTools))
	}
	for _, tool := range got.Tools {
		if tool.Server != "a.b" || tool.ModelName != "mcp__a_b__"+tool.Name {
			t.Fatalf("tool %+v; want server a.b and model name mcp__a_b__%s", tool, tool.Name)
		}
	}
}

// A call's outcome says whether it ran: an answer is ok with the bytes the server sent, a JSON-RPC
// error is an error, a server that dies during the call leaves it may_have_run with one request
// sent, a server that cannot be reached is an error, and a call past its timeout is cancelled at
// the server and is a timeout.
func TestCallOutcomes(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{TypeStdio, TypeHTTP} {
		t.Run(transport+"/ok", func(t *testing.T) {
			t.Parallel()
			s, record := spec(t, transport, "srv", nil)
			out, err := newManager(t, Options{}).Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "big", json.RawMessage(`{"n":70000}`), Meta{Session: rootID, Root: rootID})
			if err != nil || out.Status != StatusOK || out.Result == nil || len(out.Result.Content) != 1 {
				t.Fatalf("Call = %+v, %v; want ok with one content block", out, err)
			}
			if text, ok := out.Result.Content[0].(*mcp.TextContent); !ok || text.Text != strings.Repeat("x", 70000)+"\x00" {
				t.Fatalf("the result is %T, not 70000 x and a NUL", out.Result.Content[0])
			}
			call := linesOf(readRecord(t, record), testserver.KindCall, "big")
			if len(call) != 1 {
				t.Fatalf("the server recorded %d big calls, want 1", len(call))
			}
			sent := lineFor(t, record, testserver.KindResponse, call[0].ID)
			if !bytes.Equal(out.Raw, sent.Result) || !bytes.Contains(out.Raw, []byte(`\u0000`)) {
				t.Fatalf("Raw holds %d bytes, the server sent %d: they differ", len(out.Raw), len(sent.Result))
			}
		})
		t.Run(transport+"/json-rpc error", func(t *testing.T) {
			t.Parallel()
			s, _ := spec(t, transport, "srv", nil)
			out, err := newManager(t, Options{}).Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "nope", nil, Meta{Session: rootID, Root: rootID})
			if err == nil || out.Status != StatusError || !bytes.Contains(out.Raw, []byte(`"code"`)) {
				t.Fatalf("Call of an unknown tool = %+v, %v; want error with the server's error object as Raw", out, err)
			}
		})
		t.Run(transport+"/connect refused", func(t *testing.T) {
			t.Parallel()
			s := httpSpec("gone", "http://127.0.0.1:1/mcp")
			if transport == TypeStdio {
				s = stdioSpec(t, "gone", nil, recordPath(t))
				s.Command = filepath.Join(t.TempDir(), "no-such-server")
			}
			out, err := newManager(t, Options{}).Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "echo", json.RawMessage(`{"text":"hi"}`), Meta{Session: rootID, Root: rootID})
			if err == nil || out.Status != StatusError || !strings.Contains(err.Error(), "server unavailable") {
				t.Fatalf("Call = %+v, %v; want error naming the server unavailable", out, err)
			}
		})
	}
	// On stdio and on a 2025-11-25 HTTP session the SDK cancels a call with notifications/cancelled;
	// a 2026-07-28 call over HTTP is cancelled by the end of its request, which ends the tool's
	// context.
	for _, c := range []struct {
		transport string
		protocols []string
		cause     string
	}{
		{TypeStdio, nil, "notifications/cancelled"},
		{TypeHTTP, nil, context.Canceled.Error()},
		{TypeHTTP, []string{"2025-11-25"}, "notifications/cancelled"},
	} {
		t.Run(fmt.Sprintf("%s %v/timeout", c.transport, c.protocols), func(t *testing.T) {
			t.Parallel()
			s, record := spec(t, c.transport, "srv", c.protocols)
			s.CallTimeout = time.Second
			out, err := newManager(t, Options{}).Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "block", nil, Meta{Session: rootID, Root: rootID})
			if err == nil || out.Status != StatusTimeout {
				t.Fatalf("Call of block past its timeout = %+v, %v; want timeout", out, err)
			}
			call := linesOf(readRecord(t, record), testserver.KindCall, "block")
			if len(call) != 1 {
				t.Fatalf("the server recorded %d block calls, want 1", len(call))
			}
			testwait.Eventually(t, "the server sees block's call "+string(call[0].ID)+" cancelled by "+c.cause, func() bool {
				return slices.ContainsFunc(linesOf(readRecord(t, record), testserver.KindCancelled, ""), func(l testserver.Line) bool {
					return bytes.Equal(l.ID, call[0].ID) && l.Cause == c.cause
				})
			})
		})
	}
	t.Run("stdio/server killed during the call", func(t *testing.T) {
		t.Parallel()
		record := recordPath(t)
		s := stdioSpec(t, "srv", nil, record)
		s.CallTimeout = 8 * time.Second
		m := newManager(t, Options{})
		done := make(chan Outcome, 1)
		go func() {
			out, _ := m.Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "block", nil, Meta{Session: rootID, Root: rootID})
			done <- out
		}()
		testwait.Eventually(t, "the server records the block call", func() bool {
			return len(linesOf(readRecord(t, record), testserver.KindCall, "block")) == 1
		})
		started := linesOf(readRecord(t, record), testserver.KindStarted, "")
		if err := syscall.Kill(started[0].PID, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		out := testwait.Receive(t, "the call's outcome", done)
		if calls := linesOf(readRecord(t, record), testserver.KindCall, "block"); len(calls) != 1 {
			t.Fatalf("the servers recorded %d block calls, want the one call sent once", len(calls))
		}
		if out.Status != StatusMayHaveRun {
			t.Fatalf("Call whose server died = %+v; want may_have_run", out)
		}
	})
	t.Run("http/connection cut during the call", func(t *testing.T) {
		t.Parallel()
		record := recordPath(t)
		srv, err := testserver.New(nil).Record(record)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		t.Cleanup(srv.Release)
		s := httpSpec("srv", ts.URL+"/mcp")
		s.CallTimeout = 8 * time.Second
		m := newManager(t, Options{})
		done := make(chan Outcome, 1)
		go func() {
			out, _ := m.Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "block", nil, Meta{Session: rootID, Root: rootID})
			done <- out
		}()
		testwait.Eventually(t, "the server records the block call", func() bool {
			return len(linesOf(readRecord(t, record), testserver.KindCall, "block")) == 1
		})
		ts.CloseClientConnections()
		out := testwait.Receive(t, "the call's outcome", done)
		if calls := linesOf(readRecord(t, record), testserver.KindCall, "block"); len(calls) != 1 {
			t.Fatalf("the server recorded %d block calls, want the one call sent once", len(calls))
		}
		if out.Status != StatusMayHaveRun {
			t.Fatalf("Call whose connection was cut = %+v; want may_have_run", out)
		}
	})
}

// A stdio server starts as a child of the Manager's process in a process group of its own, in the
// connection's workspace, with exactly its spec's environment.
func TestStdioProcess(t *testing.T) {
	t.Parallel()
	record := recordPath(t)
	s := stdioSpec(t, "srv", nil, record)
	workspace := t.TempDir()
	if got := newManager(t, Options{}).List(testwait.Context(t), ConnKey{Server: s.Name, Workspace: workspace}, s); got.Status != StatusOK {
		t.Fatalf("List = %+v; want ok", got.ServerStatus)
	}
	started := linesOf(readRecord(t, record), testserver.KindStarted, "")
	if len(started) != 1 {
		t.Fatalf("%d started lines, want 1", len(started))
	}
	l := started[0]
	if !slices.Equal(l.Env, []string{"MCP_TEST_SPEC"}) {
		t.Fatalf("the server's environment is %v, want only MCP_TEST_SPEC", l.Env)
	}
	if l.PPID != os.Getpid() || l.PGID != l.PID || l.Cwd != workspace {
		t.Fatalf("the server started with ppid %d, pgid %d (pid %d), cwd %s; want ppid %d, its own group, cwd %s",
			l.PPID, l.PGID, l.PID, l.Cwd, os.Getpid(), workspace)
	}
}

// The credential container runs the Manager as root. The control starts it without ToolCred as
// that same user; the protected case starts it under a different Unix user.
func TestStdioCredential(t *testing.T) {
	t.Parallel()
	name := os.Getenv("LEGION_TEST_TOOL_USER")
	if name == "" {
		t.Skip("run with the Bazel credential container target")
	}
	if os.Geteuid() != 0 {
		t.Fatal("the MCP credential scenario must run as container root")
	}
	account, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		t.Fatalf("invalid tool UID %q: %v", account.Uid, err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		t.Fatalf("invalid tool GID %q: %v", account.Gid, err)
	}
	// Straight under the temporary root, which every user may cross: the directories t.TempDir makes
	// are 0700 under a 0700 parent that root owns, and Bazel's runfiles sit under its output base.
	// The tool user writes its record here, runs the server's copy from here, and starts here.
	open, err := os.MkdirTemp("", "mcp-credential-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(open) })
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile(serverBinary(t))
	if err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(open, "mcptestserver")
	if err := os.WriteFile(command, server, 0o755); err != nil {
		t.Fatal(err)
	}
	const fixtureText = "executor-owned credential fixture"
	credentialPath := filepath.Join(open, "credential")
	if err := os.WriteFile(credentialPath, []byte(fixtureText), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]string{"path": credentialPath})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, record string
		cred         *syscall.Credential
		uid          int
	}{
		{"control: no tool user", "control.jsonl", nil, 0},
		{"the tool user", "tool.jsonl", &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, int(uid)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(open, tc.record)
			s := stdioSpec(t, "srv", nil, record)
			s.Command = command
			s.Args = append(s.Args, "--tools", "cat")
			k := ConnKey{Server: s.Name, Workspace: open}
			m := newManager(t, Options{ToolCred: tc.cred})
			if got := m.List(testwait.Context(t), k, s); got.Status != StatusOK {
				t.Fatalf("List = %+v; want ok", got.ServerStatus)
			}
			out, err := m.Call(testwait.Context(t), k, s, "cat", args, Meta{Session: rootID, Root: rootID})
			if out.Result == nil || len(out.Result.Content) != 1 {
				t.Fatalf("cat did not return the credential read outcome: %+v, %v", out, err)
			}
			content, ok := out.Result.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("cat returned %T, want text", out.Result.Content[0])
			}
			if tc.cred == nil {
				if err != nil || out.Status != StatusOK || content.Text != fixtureText {
					t.Fatalf("without ToolCred, cat must read the credential fixture: %+v, %v", out, err)
				}
			} else if out.Status != StatusError || !out.Result.IsError ||
				!strings.Contains(content.Text, "permission denied") || strings.Contains(content.Text, fixtureText) {
				t.Fatalf("with ToolCred, cat must not read the credential fixture: %q (%s, %v)", content.Text, out.Status, err)
			}
			if started := linesOf(readRecord(t, record), testserver.KindStarted, ""); len(started) != 1 || started[0].UID != tc.uid {
				t.Fatalf("started lines %+v; want one with uid %d", started, tc.uid)
			}
		})
	}
	t.Run("ambient capabilities stay with the host", func(t *testing.T) {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		helper := filepath.Join(open, "mcp-ambient-host")
		if err := os.WriteFile(helper, data, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(testwait.Context(t), helper, "-test.run=^TestStdioAmbientHost$")
		cmd.Env = append(os.Environ(), "LEGION_TEST_STDIO_AMBIENT_HOST="+strconv.FormatUint(uid, 10))
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential:  &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)},
			AmbientCaps: []uintptr{unix.CAP_DAC_OVERRIDE, unix.CAP_SETUID, unix.CAP_SETGID},
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ambient host: %v\n%s", err, out)
		}
	})
}

func TestStdioAmbientHost(t *testing.T) {
	hostUID := os.Getenv("LEGION_TEST_STDIO_AMBIENT_HOST")
	if hostUID == "" {
		t.Skip("run by TestStdioCredential")
	}
	if os.Getuid() == 0 || strconv.Itoa(os.Geteuid()) != hostUID {
		t.Fatalf("ambient host uid=%d euid=%d; want non-root uid %s", os.Getuid(), os.Geteuid(), hostUID)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// A plain launch must inherit CAP_DAC_OVERRIDE from the non-root host; otherwise
	// the clean launch would not distinguish stripping ambient caps from doing nothing.
	wantDAC := uint64(1 << unix.CAP_DAC_OVERRIDE)
	readStatus := func(data []byte, field string) uint64 {
		t.Helper()
		for line := range strings.Lines(string(data)) {
			if value, ok := strings.CutPrefix(line, field+":"); ok {
				n, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Fatalf("process did not report %s", field)
		return 0
	}
	plain := func() {
		t.Helper()
		out, err := exec.CommandContext(testwait.Context(t), "/bin/cat", "/proc/self/status").Output()
		if err != nil || readStatus(out, "CapAmb")&wantDAC == 0 {
			t.Fatalf("plain launch from uid %s did not inherit CAP_DAC_OVERRIDE: %v\n%s", hostUID, err, out)
		}
	}
	plain()
	// Different non-root UID and GID, with no supplementary groups.
	target := &syscall.Credential{Uid: uint32(os.Getuid()) + 1, Gid: uint32(os.Getgid()) + 1}
	m := newManager(t, Options{ToolCred: target})
	p, err := m.start(ConnKey{Workspace: "/"}, ServerSpec{Command: "/bin/cat", Args: []string{"/proc/self/status"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop()
	out, err := io.ReadAll(p.stdout)
	if err != nil {
		t.Fatal(err)
	}
	_, ids, found := strings.Cut(string(out), "\nUid:")
	line, _, _ := strings.Cut(ids, "\n")
	uids := strings.Fields(line)
	if !found || len(uids) != 4 || uids[1] != strconv.FormatUint(uint64(target.Uid), 10) {
		t.Fatalf("MCP server did not start as uid %d: %q", target.Uid, line)
	}
	if got := readStatus(out, "CapEff") | readStatus(out, "CapPrm") | readStatus(out, "CapAmb"); got != 0 {
		t.Fatalf("MCP server inherited host capabilities: %#x", got)
	}
	plain()
}

// parentHelperEnv marks this test binary's run by TestStdioServerDiesWithItsParent, for
// TestStdioServerDiesWithItsParentHelper alone; its value is the record file.
const parentHelperEnv = "LEGION_MCPCLIENT_TEST_PARENT"

// gone reports whether pid has exited: no such process, or a zombie no one has reaped yet.
func gone(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

// A stdio server dies with the process that started it, so a crashed executor leaves no server
// behind. The helper, a copy of this test binary, lists a server and waits to be killed.
func TestStdioServerDiesWithItsParent(t *testing.T) {
	t.Parallel()
	record := recordPath(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestStdioServerDiesWithItsParentHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), parentHelperEnv+"="+record, serverBinaryEnv+"="+serverBinary(t))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	started := testwait.Until(t, "the helper's server starts", func() (testserver.Line, bool) {
		lines := linesOf(readRecord(t, record), testserver.KindStarted, "")
		if len(lines) == 0 {
			return testserver.Line{}, false
		}
		return lines[0], true
	})
	testwait.Eventually(t, "the helper's server answers its list", func() bool { return !gone(started.PID) && fileHas(record, `"kind":"response"`) })
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, fmt.Sprintf("the server (pid %d) exits after its parent (pid %d) is killed", started.PID, cmd.Process.Pid), func() bool { return gone(started.PID) })
}

func fileHas(path, text string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && bytes.Contains(raw, []byte(text))
}

// TestStdioServerDiesWithItsParentHelper is TestStdioServerDiesWithItsParent's helper.
func TestStdioServerDiesWithItsParentHelper(t *testing.T) {
	// Not parallel: a helper that TestStdioServerDiesWithItsParent runs in a process of its own and
	// kills; here it returns at once.
	record := os.Getenv(parentHelperEnv)
	if record == "" {
		return
	}
	s := stdioSpec(t, "srv", nil, record)
	if got := NewManager(Options{}).List(context.Background(), ConnKey{Server: s.Name}, s); got.Status != StatusOK {
		t.Fatalf("List = %+v; want ok", got.ServerStatus)
	}
	select {}
}

// A connection no list or call used for the Manager's idle time is closed, its server's process
// with it, and the next use starts the server again.
func TestIdleServerStops(t *testing.T) {
	t.Parallel()
	record := recordPath(t)
	s := stdioSpec(t, "srv", nil, record)
	m := newManager(t, Options{})
	m.idle = 300 * time.Millisecond
	k := ConnKey{Server: s.Name}
	if got := m.List(testwait.Context(t), k, s); got.Status != StatusOK {
		t.Fatalf("List = %+v; want ok", got.ServerStatus)
	}
	first := linesOf(readRecord(t, record), testserver.KindStarted, "")[0]
	testwait.Eventually(t, "the idle server exits", func() bool { return gone(first.PID) })
	if got := m.List(testwait.Context(t), k, s); got.Status != StatusOK {
		t.Fatalf("List after the idle stop = %+v; want ok", got.ServerStatus)
	}
	if started := linesOf(readRecord(t, record), testserver.KindStarted, ""); len(started) != 2 || started[1].PID == first.PID {
		t.Fatalf("started lines %+v; want a second server", started)
	}
}

// headerAuth is a SessionAuth that sends each session's id in SessionHeader.
type headerAuth struct{}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (headerAuth) Transport(session uuid.UUID, base http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set(testserver.SessionHeader, session.String())
		return base.RoundTrip(r)
	})
}

// A server of auth session gets each session's own credential from SessionAuth, on a connection of
// that session's own; without a SessionAuth it is unavailable.
func TestSessionAuth(t *testing.T) {
	t.Parallel()
	_, endpoint, record := httpServer(t, nil)
	s := httpSpec("srv", endpoint)
	s.Auth = AuthSession
	m := newManager(t, Options{SessionAuth: headerAuth{}})
	for _, session := range []uuid.UUID{rootID, sessionID} {
		out, err := m.Call(testwait.Context(t), ConnKey{Server: s.Name, Session: session}, s, "echo", json.RawMessage(`{"text":"hi"}`), Meta{Session: session, Root: session})
		if err != nil || out.Status != StatusOK {
			t.Fatalf("Call as %s = %+v, %v; want ok", session, out, err)
		}
	}
	calls := linesOf(readRecord(t, record), testserver.KindCall, "echo")
	if len(calls) != 2 || calls[0].Session != rootID.String() || calls[1].Session != sessionID.String() {
		t.Fatalf("the calls carried %+v; want %s then %s", calls, rootID, sessionID)
	}
	without := newManager(t, Options{})
	if got := without.List(testwait.Context(t), ConnKey{Server: s.Name, Session: rootID}, s); got.Status != StatusUnavailable || got.Error != "no session credential source" {
		t.Fatalf("List without a SessionAuth = %+v; want unavailable: no session credential source", got.ServerStatus)
	}
	if out, err := without.Call(testwait.Context(t), ConnKey{Server: s.Name, Session: rootID}, s, "echo", json.RawMessage(`{"text":"hi"}`), Meta{Session: rootID, Root: rootID}); out.Status != StatusError || err == nil || !strings.Contains(err.Error(), "no session credential source") {
		t.Fatalf("Call without a SessionAuth = %+v, %v; want an error naming the missing source", out, err)
	}
}

// oauthRig is a migrated harness database with a login per role, an authorization server, and an
// MCP server that takes its tokens.
type oauthRig struct {
	admin    *pgxpool.Pool
	dsn      string
	logins   map[string]string // role to its login's DSN
	as       *testserver.OAuthServer
	server   ServerSpec
	record   string
	loginKey TokenKey
}

func newOAuthRig(t *testing.T) *oauthRig {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_mcpclient")
	log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	r := &oauthRig{admin: admin, dsn: dsn, logins: map[string]string{}}
	for _, role := range []string{"driver", "gateway", "executor", "reader"} {
		name := "agentsession_test_" + role + "_" + hex.EncodeToString(uuid.New().NodeID())
		password := hex.EncodeToString(uuid.New().NodeID())
		if _, err := admin.Exec(ctx, fmt.Sprintf(`create role %s login password '%s' in role agentsession_%s`, name, password, role)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			drop, cancel := testwait.TeardownContext(t)
			defer cancel()
			_, _ = admin.Exec(drop, "drop role "+name)
		})
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.User = url.UserPassword(name, password)
		r.logins[role] = u.String()
	}
	r.as = testserver.NewOAuthServer(map[string]string{"legion": ""})
	asServer := httptest.NewServer(r.as)
	t.Cleanup(asServer.Close)
	r.as.SetIssuer(asServer.URL)
	r.record = recordPath(t)
	srv, err := testserver.New(nil).Record(r.record)
	if err != nil {
		t.Fatal(err)
	}
	mcpServer := httptest.NewServer(srv.Protected(r.as))
	t.Cleanup(mcpServer.Close)
	t.Cleanup(srv.Release)
	r.server = httpSpec("oauthsrv", mcpServer.URL+"/mcp")
	r.server.Auth = AuthOAuth
	r.server.OAuth = &OAuthSpec{ClientID: "legion"}
	return r
}

// tokens is a TokenStore on a pool of role's login.
func (r *oauthRig) tokens(t *testing.T, role string) TokenStore {
	t.Helper()
	pool, err := pgxpool.New(testwait.Context(t), r.logins[role])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewTokenStore(pg.Wrap(pool))
}

// browse is a person's browser: it opens the authorization URL and follows its redirects, to the
// login's callback.
func browse(ctx context.Context, authURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the browser got %s", resp.Status)
	}
	return nil
}

func (r *oauthRig) login(t *testing.T, tokens TokenStore) TokenKey {
	t.Helper()
	key, err := Login(testwait.Context(t), r.server, tokens, LoginOptions{Open: browse})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// row is the token row of key as the database holds it, and whether there is one.
func (r *oauthRig) row(t *testing.T, key TokenKey) (oauth2.Token, time.Time, bool) {
	t.Helper()
	var raw []byte
	var updated time.Time
	err := r.admin.QueryRow(testwait.Context(t), `select token, updated_at from mcp_tokens where issuer = $1 and client_id = $2 and resource = $3`,
		key.Issuer, key.ClientID, key.Resource).Scan(&raw, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauth2.Token{}, time.Time{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var tok oauth2.Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		t.Fatal(err)
	}
	return tok, updated, true
}

// expire makes the stored token of key expired an hour ago.
func expire(t *testing.T, tokens TokenStore, key TokenKey) {
	t.Helper()
	tok, err := tokens.Get(testwait.Context(t), key)
	if err != nil || tok == nil {
		t.Fatalf("Get = %v, %v; want the token", tok, err)
	}
	tok.Expiry = time.Now().Add(-time.Hour)
	if err := tokens.Put(testwait.Context(t), key, tok); err != nil {
		t.Fatal(err)
	}
}

// An OAuth server is unavailable until a login stores its token through the driver's login; then a
// call succeeds, an expired token is refreshed and its row updated, and with the row deleted the
// server is unavailable again, naming the login command. Only the driver's login reads the table,
// and it deletes nothing.
func TestOAuth(t *testing.T) {
	t.Parallel()
	r := newOAuthRig(t)
	tokens := r.tokens(t, "driver")
	m := newManager(t, Options{Tokens: tokens})
	k := ConnKey{Server: r.server.Name}
	meta := Meta{Session: rootID, Root: rootID}
	const loginNeeded = "login needed: legion harness mcp login oauthsrv"
	if got := m.List(testwait.Context(t), k, r.server); got.Status != StatusUnavailable || got.Error != loginNeeded {
		t.Fatalf("List before a login = %+v; want unavailable: %s", got.ServerStatus, loginNeeded)
	}
	key := r.login(t, tokens)
	if want := (TokenKey{Issuer: r.as.Issuer(), ClientID: "legion", Resource: r.server.URL}); key != want {
		t.Fatalf("Login stored the token under %+v, want %+v", key, want)
	}
	first, firstAt, ok := r.row(t, key)
	if !ok || first.AccessToken == "" || first.RefreshToken == "" {
		t.Fatalf("the login stored %+v; want an access and a refresh token", first)
	}
	if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"hi"}`), meta); err != nil || out.Status != StatusOK {
		t.Fatalf("Call after the login = %+v, %v; want ok", out, err)
	}
	expire(t, tokens, key)
	if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"hi"}`), meta); err != nil || out.Status != StatusOK {
		t.Fatalf("Call with an expired token = %+v, %v; want ok", out, err)
	}
	refreshed, refreshedAt, ok := r.row(t, key)
	if n := r.as.Count(testserver.EventRefresh); n != 1 || !ok || refreshed.AccessToken == first.AccessToken ||
		refreshed.RefreshToken == first.RefreshToken || !refreshedAt.After(firstAt) || !refreshed.Valid() {
		t.Fatalf("after the expired call: %d refreshes, row %+v at %s (first at %s); want one refresh and a new valid token in the row", n, refreshed, refreshedAt, firstAt)
	}
	if _, err := r.admin.Exec(testwait.Context(t), `delete from mcp_tokens`); err != nil {
		t.Fatal(err)
	}
	if got := m.List(testwait.Context(t), k, r.server); got.Status != StatusUnavailable || got.Error != loginNeeded {
		t.Fatalf("List with the row deleted = %+v; want unavailable: %s", got.ServerStatus, loginNeeded)
	}
	if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"hi"}`), meta); out.Status != StatusError || err == nil || !strings.Contains(err.Error(), loginNeeded) {
		t.Fatalf("Call with the row deleted = %+v, %v; want an error naming %q", out, err, loginNeeded)
	}
	for role, may := range map[string]bool{"driver": true, "gateway": false, "executor": false, "reader": false} {
		pool, err := pgxpool.New(testwait.Context(t), r.logins[role])
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := pool.Exec(testwait.Context(t), `select * from mcp_tokens`)
		_, deleteErr := pool.Exec(testwait.Context(t), `delete from mcp_tokens`)
		pool.Close()
		if denied := isPermissionDenied(readErr); denied == may || !isPermissionDenied(deleteErr) {
			t.Fatalf("the %s login read mcp_tokens: %v, deleted from it: %v; want the read allowed only to the driver and no delete", role, readErr, deleteErr)
		}
	}
}

func isPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// Two Managers on one database that find one expired token at once refresh it once, under the
// row's lock, so the rotating refresh token is spent once and both calls succeed.
func TestOAuthConcurrentRefresh(t *testing.T) {
	t.Parallel()
	r := newOAuthRig(t)
	r.as.RefreshDelay = 500 * time.Millisecond
	tokens := []TokenStore{r.tokens(t, "driver"), r.tokens(t, "driver")}
	key := r.login(t, tokens[0])
	managers := []*Manager{newManager(t, Options{Tokens: tokens[0]}), newManager(t, Options{Tokens: tokens[1]})}
	k, meta := ConnKey{Server: r.server.Name}, Meta{Session: rootID, Root: rootID}
	for _, m := range managers {
		if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"warm"}`), meta); err != nil || out.Status != StatusOK {
			t.Fatalf("first Call = %+v, %v; want ok", out, err)
		}
	}
	expire(t, tokens[0], key)
	start := make(chan struct{})
	type result struct {
		out Outcome
		err error
	}
	results := make(chan result, len(managers))
	for _, m := range managers {
		go func() {
			<-start
			out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"at once"}`), meta)
			results <- result{out, err}
		}()
	}
	close(start)
	for range managers {
		if got := testwait.Receive(t, "a call's outcome", results); got.err != nil || got.out.Status != StatusOK {
			t.Fatalf("a Call at the same time = %+v, %v; want ok", got.out, got.err)
		}
	}
	if refreshes, reused := r.as.Count(testserver.EventRefresh), r.as.Count(testserver.EventRefreshReused); refreshes != 1 || reused != 0 {
		t.Fatalf("the authorization server saw %d refreshes and %d reused refresh tokens; want 1 and 0", refreshes, reused)
	}
}

// memTokens is a TokenStore in memory, for a test whose subject is not the store.
type memTokens struct {
	mu     sync.Mutex
	tokens map[TokenKey]*oauth2.Token
}

func (s *memTokens) Get(_ context.Context, k TokenKey) (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokens[k], nil
}

func (s *memTokens) Put(_ context.Context, k TokenKey, t *oauth2.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = map[TokenKey]*oauth2.Token{}
	}
	s.tokens[k] = t
	return nil
}

func (s *memTokens) Refresh(ctx context.Context, k TokenKey, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error) {
	return s.refreshIf(k, func(t *oauth2.Token) bool { return !t.Valid() }, refresh)
}

func (s *memTokens) RefreshRejected(ctx context.Context, k TokenKey, rejected string, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error) {
	return s.refreshIf(k, func(t *oauth2.Token) bool { return t.AccessToken == rejected }, refresh)
}

func (s *memTokens) refreshIf(k TokenKey, needs func(*oauth2.Token) bool, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tokens[k]
	if t == nil {
		return nil, ErrNoToken
	}
	if !needs(t) {
		return t, nil
	}
	next, err := refresh(t)
	if err == nil {
		s.tokens[k] = next
	}
	return next, err
}

// A token the server refuses before it expires is refreshed once under the row's lock and the call
// sent once more, which then succeeds; when the refreshed token is refused too and its refresh
// fails, the call is an error that names the login command, and it never reached the tool.
func TestOAuthRefusedTokenRefreshesOnce(t *testing.T) {
	t.Parallel()
	r := newOAuthRig(t)
	tokens := r.tokens(t, "driver")
	m := newManager(t, Options{Tokens: tokens})
	k, meta := ConnKey{Server: r.server.Name}, Meta{Session: rootID, Root: rootID}
	key := r.login(t, tokens)
	if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"warm"}`), meta); err != nil || out.Status != StatusOK {
		t.Fatalf("first Call = %+v, %v; want ok", out, err)
	}
	first, _, _ := r.row(t, key)
	r.as.Revoke(first.AccessToken)
	if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"after a refusal"}`), meta); err != nil || out.Status != StatusOK {
		t.Fatalf("Call whose valid token the server refuses = %+v, %v; want ok after one refresh", out, err)
	}
	refreshed, _, _ := r.row(t, key)
	if n := r.as.Count(testserver.EventRefresh); n != 1 || refreshed.AccessToken == first.AccessToken || !refreshed.Valid() {
		t.Fatalf("after the refused call: %d refreshes and row %+v; want one refresh and a new valid token", n, refreshed)
	}
	r.as.Revoke(refreshed.AccessToken)
	r.as.Revoke(refreshed.RefreshToken)
	out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"refused again"}`), meta)
	if out.Status != StatusError || err == nil || !strings.Contains(err.Error(), "login needed: legion harness mcp login oauthsrv") {
		t.Fatalf("Call whose token is refused and cannot be refreshed = %+v, %v; want an error naming the login command", out, err)
	}
	if calls := linesOf(readRecord(t, r.record), testserver.KindCall, "echo"); len(calls) != 2 {
		t.Fatalf("the tool ran %d times, want 2: the refused attempts never reach it", len(calls))
	}
}

// A login against an authorization server that offers Client ID Metadata Documents and dynamic
// registration uses the pre-registered client alone: no registration request and no client id that
// names a metadata document reach the server.
func TestLoginNoRegistration(t *testing.T) {
	t.Parallel()
	as := testserver.NewOAuthServer(map[string]string{"legion": ""})
	as.AdvertiseCIMD, as.AdvertiseDCR = true, true
	asServer := httptest.NewServer(as)
	t.Cleanup(asServer.Close)
	as.SetIssuer(asServer.URL)
	srv := testserver.New(nil)
	mcpServer := httptest.NewServer(srv.Protected(as))
	t.Cleanup(mcpServer.Close)
	t.Cleanup(srv.Release)
	s := httpSpec("oauthsrv", mcpServer.URL+"/mcp")
	s.Auth, s.OAuth = AuthOAuth, &OAuthSpec{ClientID: "legion"}
	tokens := &memTokens{}
	key, err := Login(testwait.Context(t), s, tokens, LoginOptions{Open: browse})
	if err != nil {
		t.Fatalf("Login = %v; the authorization server saw %v", err, as.Events())
	}
	if tok, _ := tokens.Get(testwait.Context(t), key); tok == nil {
		t.Fatalf("the login stored no token under %+v", key)
	}
	events := as.Events()
	if as.Count(testserver.EventAuthorize) != 1 || slices.ContainsFunc(events, func(e string) bool {
		return e == testserver.EventRegister || strings.HasPrefix(e, testserver.EventMetadataDocument)
	}) {
		t.Fatalf("the authorization server saw %v; want one authorization by the pre-registered client, no registration and no metadata document", events)
	}
}

// An ACP client's http server becomes a spec with its headers, run with the driver; a stdio server
// is refused by name.
func TestFromACP(t *testing.T) {
	t.Parallel()
	specs, err := FromACP([]acp.McpServer{{Http: &acp.McpServerHttpInline{Name: "dispatch", Type: "http", Url: "https://dispatch.example/mcp",
		Headers: []acp.HttpHeader{{Name: "Authorization", Value: "Bearer grant"}, {Name: "X-Run", Value: "r1"}}}}})
	want := ServerSpec{Name: "dispatch", Type: TypeHTTP, URL: "https://dispatch.example/mcp",
		Headers: map[string]string{"Authorization": "Bearer grant", "X-Run": "r1"}, Placement: hooks.PlacementDriver,
		Source: hooks.Source{Kind: SourceClient, Name: "acp"}}
	if err != nil || len(specs) != 1 || specs[0].Name != want.Name || specs[0].Type != want.Type || specs[0].URL != want.URL ||
		!maps.Equal(specs[0].Headers, want.Headers) || specs[0].Placement != want.Placement || specs[0].Source != want.Source {
		t.Fatalf("FromACP = %+v, %v; want [%+v]", specs, err, want)
	}
	_, err = FromACP([]acp.McpServer{
		{Http: &acp.McpServerHttpInline{Name: "dispatch", Type: "http", Url: "https://dispatch.example/mcp"}},
		{Stdio: &acp.McpServerStdio{Name: "local-files", Command: "/usr/bin/files-mcp"}},
	})
	if err == nil || !strings.Contains(err.Error(), "local-files") {
		t.Fatalf("FromACP with a stdio server = %v; want an error naming local-files", err)
	}
}

// ParseServers reads an .mcp.json servers object, inferring each type and an oauth object's auth,
// and refuses the whole object naming every part it cannot run.
func TestParseServers(t *testing.T) {
	t.Parallel()
	src := hooks.Source{Kind: hooks.SourceBundle, Name: "full"}
	specs, err := ParseServers(src, json.RawMessage(`{
		"slack": {"type": "http", "url": "https://mcp.slack.com/mcp", "oauth": {"clientId": "c1", "callbackPort": 3118}},
		"files": {"command": "files-mcp", "args": ["--root", "/w"], "env": {"A": "1"}, "callTimeoutSec": 60},
		"near": {"command": "near-mcp", "legionPlacement": "driver"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if names := []string{specs[0].Name, specs[1].Name, specs[2].Name}; !slices.Equal(names, []string{"files", "near", "slack"}) {
		t.Fatalf("specs in the order %v, want files, near, slack", names)
	}
	files, near, slack := specs[0], specs[1], specs[2]
	if files.Type != TypeStdio || files.Placement != hooks.PlacementExecutor || files.CallTimeout != time.Minute || files.Source != src ||
		near.Placement != hooks.PlacementDriver ||
		slack.Type != TypeHTTP || slack.Auth != AuthOAuth || slack.OAuth.ClientID != "c1" || slack.OAuth.CallbackPort != 3118 || slack.Placement != hooks.PlacementDriver {
		t.Fatalf("ParseServers = %+v", specs)
	}
	_, err = ParseServers(src, json.RawMessage(`{
		"a": {"command": "x", "lazy": true},
		"b": {"url": "https://b.example/mcp", "legionPlacement": "executor"},
		"c": {"command": "x", "auth": "session"},
		"d": {"url": "https://d.example/mcp", "auth": "bearer_file"}
	}`))
	var refused *RefusedError
	if !errors.As(err, &refused) || len(refused.Parts) != 4 ||
		!strings.Contains(err.Error(), `a: json: unknown field "lazy"`) || !strings.Contains(err.Error(), "b: legionPlacement") ||
		!strings.Contains(err.Error(), "c: a stdio server takes no auth") || !strings.Contains(err.Error(), "d: auth bearer_file needs bearerTokenFile") {
		t.Fatalf("ParseServers of four bad servers = %v; want each named", err)
	}
}

// A connect that fails after its first caller gave up waiting is not kept: the next use of its key
// connects again.
func TestFailedConnectIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := testserver.New(nil).Handler()
	release := make(chan struct{})
	var releaseOnce sync.Once
	var serving atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serving.Load() {
			h.ServeHTTP(w, r)
			return
		}
		<-release
		http.Error(w, "not serving yet", http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	s := httpSpec("srv", ts.URL+"/mcp")
	m := newManager(t, Options{})
	k := ConnKey{Server: s.Name}
	short, cancel := context.WithTimeout(testwait.Context(t), 200*time.Millisecond)
	defer cancel()
	if got := m.List(short, k, s); got.Status != StatusUnavailable {
		t.Fatalf("List whose caller gives up = %+v; want unavailable", got.ServerStatus)
	}
	releaseOnce.Do(func() { close(release) })
	testwait.Eventually(t, "the abandoned connect fails", func() bool {
		m.mu.Lock()
		c := m.conns[connKey{k, specDigest(s)}]
		m.mu.Unlock()
		if c == nil {
			return true
		}
		select {
		case <-c.ready:
			return true
		default:
			return false
		}
	})
	serving.Store(true)
	if got := m.List(testwait.Context(t), k, s); got.Status != StatusOK {
		t.Fatalf("List after the abandoned connect failed = %+v; want ok from a new connect", got.ServerStatus)
	}
}

// toolsCall counts every POST under a call as the call unless it reads the body as another message:
// a call longer than maxFrame, and a body it cannot read, still count, so their sends are marked.
func TestToolsCall(t *testing.T) {
	t.Parallel()
	post := func(body string) *http.Request {
		r, err := http.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	unreadable := post(`{}`)
	unreadable.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("the body is gone") }
	long := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echo","arguments":{"text":%q}}}`, strings.Repeat("x", maxFrame))
	for _, c := range []struct {
		name string
		r    *http.Request
		id   string
		call bool
	}{
		{"a call", post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo"}}`), "3", true},
		{"a call longer than maxFrame", post(long), "7", true},
		{"a body it cannot read", unreadable, "", true},
		{"a notification", post(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`), "", false},
		{"another request", post(`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`), "", false},
	} {
		if id, call := toolsCall(c.r); id != c.id || call != c.call {
			t.Errorf("toolsCall of %s = %q, %v; want %q, %v", c.name, id, call, c.id, c.call)
		}
	}
}

// Over a JSON response body, Raw is the bytes the server sent however long the answer, as the SDK
// reads such a body whole.
func TestJSONAnswerKeepsItsBytes(t *testing.T) {
	t.Parallel()
	record := recordPath(t)
	srv, err := testserver.New(nil).AnswerJSON().Record(record)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	s := httpSpec("srv", ts.URL+"/mcp")
	out, err := newManager(t, Options{}).Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "big",
		json.RawMessage(fmt.Sprintf(`{"n":%d}`, maxFrame+1000)), Meta{Session: rootID, Root: rootID})
	if err != nil || out.Status != StatusOK {
		t.Fatalf("Call of big over a JSON body = {Status:%s}, %v; want ok", out.Status, err)
	}
	call := linesOf(readRecord(t, record), testserver.KindCall, "big")
	if len(call) != 1 {
		t.Fatalf("the server recorded %d big calls, want 1", len(call))
	}
	sent := lineFor(t, record, testserver.KindResponse, call[0].ID)
	if !bytes.Equal(out.Raw, sent.Result) {
		t.Fatalf("Raw holds %d bytes, the server sent %d: they differ", len(out.Raw), len(sent.Result))
	}
}

// An http server's credentials from the spec reach it on each request: auth bearer_file reads its
// file again for each one, headers go on every request, and auth client_credentials gets one token
// from the client credentials grant and keeps it.
func TestHTTPAuth(t *testing.T) {
	t.Parallel()
	meta := Meta{Session: rootID, Root: rootID}
	echo := json.RawMessage(`{"text":"hi"}`)
	t.Run("bearer_file", func(t *testing.T) {
		t.Parallel()
		record := recordPath(t)
		srv, err := testserver.New(nil).Record(record)
		if err != nil {
			t.Fatal(err)
		}
		h := srv.Handler()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || (tok != "first" && tok != "second") {
				http.Error(w, "no valid bearer token", http.StatusUnauthorized)
				return
			}
			// The call line keeps the token the request carried.
			r.Header.Set(testserver.SessionHeader, tok)
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)
		file := filepath.Join(t.TempDir(), "token")
		s := httpSpec("srv", ts.URL+"/mcp")
		s.Auth, s.BearerTokenFile = AuthBearerFile, file
		m := newManager(t, Options{})
		for _, tok := range []string{"first", "second"} {
			if err := os.WriteFile(file, []byte(tok+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := m.Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "echo", echo, meta); err != nil || out.Status != StatusOK {
				t.Fatalf("Call with the file holding %s = %+v, %v; want ok", tok, out, err)
			}
		}
		calls := linesOf(readRecord(t, record), testserver.KindCall, "echo")
		if len(calls) != 2 || calls[0].Session != "first" || calls[1].Session != "second" {
			t.Fatalf("the calls carried %+v; want the token first, then second", calls)
		}
	})
	t.Run("headers", func(t *testing.T) {
		t.Parallel()
		_, endpoint, record := httpServer(t, nil)
		s := httpSpec("srv", endpoint)
		s.Headers = map[string]string{testserver.SessionHeader: "from-headers"}
		if out, err := newManager(t, Options{}).Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "echo", echo, meta); err != nil || out.Status != StatusOK {
			t.Fatalf("Call = %+v, %v; want ok", out, err)
		}
		if calls := linesOf(readRecord(t, record), testserver.KindCall, "echo"); len(calls) != 1 || calls[0].Session != "from-headers" {
			t.Fatalf("the calls carried %+v; want the spec's header", calls)
		}
	})
	t.Run("client_credentials", func(t *testing.T) {
		t.Parallel()
		as := testserver.NewOAuthServer(map[string]string{"svc": "s3cret"})
		asServer := httptest.NewServer(as)
		t.Cleanup(asServer.Close)
		as.SetIssuer(asServer.URL)
		srv := testserver.New(nil)
		mcpServer := httptest.NewServer(srv.Protected(as))
		t.Cleanup(mcpServer.Close)
		secret := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := httpSpec("svc", mcpServer.URL+"/mcp")
		s.Auth, s.OAuth = AuthClientCredentials, &OAuthSpec{ClientID: "svc", ClientSecretFile: secret}
		m := newManager(t, Options{})
		for range 2 {
			if out, err := m.Call(testwait.Context(t), ConnKey{Server: s.Name}, s, "echo", echo, meta); err != nil || out.Status != StatusOK {
				t.Fatalf("Call = %+v, %v; the authorization server saw %v; want ok", out, err, as.Events())
			}
		}
		if n := as.Count(testserver.EventClientCredential); n != 1 {
			t.Fatalf("the authorization server saw %v; want one client credentials grant for two calls", as.Events())
		}
	})
}

// A server that refuses the refreshed token too makes the call an error that names the login
// command, after one refresh, and the call never reaches the tool.
func TestOAuthRefusedAfterRefreshNamesLogin(t *testing.T) {
	t.Parallel()
	r := newOAuthRig(t)
	tokens := r.tokens(t, "driver")
	m := newManager(t, Options{Tokens: tokens})
	k, meta := ConnKey{Server: r.server.Name}, Meta{Session: rootID, Root: rootID}
	r.login(t, tokens)
	if out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"warm"}`), meta); err != nil || out.Status != StatusOK {
		t.Fatalf("first Call = %+v, %v; want ok", out, err)
	}
	r.as.RefuseTokens.Store(true)
	out, err := m.Call(testwait.Context(t), k, r.server, "echo", json.RawMessage(`{"text":"refused"}`), meta)
	if out.Status != StatusError || err == nil || !strings.Contains(err.Error(), "login needed: legion harness mcp login oauthsrv") {
		t.Fatalf("Call whose every token the server refuses = %+v, %v; want an error naming the login command", out, err)
	}
	if n := r.as.Count(testserver.EventRefresh); n != 1 {
		t.Fatalf("the authorization server saw %d refreshes, want 1", n)
	}
	if calls := linesOf(readRecord(t, r.record), testserver.KindCall, "echo"); len(calls) != 1 {
		t.Fatalf("the tool ran %d times, want 1: the refused attempts never reach it", len(calls))
	}
}

func TestManagerShutdownCancelsOpeningConnection(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	m := newManager(t, Options{})
	spec := httpSpec("blocked", server.URL+"/mcp")
	spec.StartupTimeout = time.Minute
	listed := make(chan ServerTools, 1)
	go func() { listed <- m.List(t.Context(), ConnKey{Server: spec.Name}, spec) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the MCP initialize request did not reach the server")
	}
	done := make(chan struct{})
	go func() { m.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("manager shutdown waited for the opening connection's startup deadline")
	}
	if got := testwait.Receive(t, "the cancelled MCP connection", listed); got.Status != StatusUnavailable {
		t.Fatalf("List on the cancelled connection returned %s", got.Status)
	}
}
