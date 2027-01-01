package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

type requestLog struct {
	mu       sync.Mutex
	requests []string
	agents   []string
}

func (l *requestLog) server(t *testing.T, answer func(r *http.Request) string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.requests = append(l.requests, r.Method+" "+r.URL.RequestURI())
		l.agents = append(l.agents, r.UserAgent())
		l.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer(r))
	}))
	t.Cleanup(server.Close)
	return server
}

func (l *requestLog) read() (requests, agents []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.requests...), append([]string(nil), l.agents...)
}

func envoyVersion(t *testing.T, bin string) string {
	t.Helper()
	out, err := frameCall(t, bin, "--version")
	words := strings.Fields(out)
	if err != nil || len(words) < 2 || words[0] != "envoy" {
		t.Fatalf("envoy --version: %q, %v", out, err)
	}
	return words[1]
}

func namesTheCommand(agent, version, path string) bool {
	return strings.Contains(agent, "envoy") && strings.Contains(agent, version) && strings.Contains(agent, path)
}

func TestEnvoyContractScripts(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "script", "*.txtar"))
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(file string) bool { return filepath.Base(file) == "help_reads.txtar" })
	if len(files) == 0 {
		t.Fatal("testdata/script holds no script of the leaves: UNKNOWN")
	}
	for _, tags := range [][]string{nil, {"testhooks"}} {
		t.Run("tags="+strings.Join(tags, ","), func(t *testing.T) {
			clitest.Scripts(t, cmdtest.Build(t, "envoy", tags...), testscript.Params{
				Files: files,
				Cmds:  map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand},
				Setup: fakeBrokerSetup,
			})
		})
	}
}

func TestMCPServePrintsOnlyJSONRPCMessagesOnStdout(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), cmdtest.Build(t, "envoy"), "mcp", "serve")
	cmd.Dir, cmd.Env = t.TempDir(), []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	var lines []string
	for _, message := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"envoy-test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"envoy_sessions","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"no/such/method"}`,
	} {
		if _, err := io.WriteString(stdin, message+"\n"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(message, `"id"`) {
			continue
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("no answer to %s: %v; stderr %q", message, err, stderr.String())
		}
		lines = append(lines, line)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("mcp serve: %v; stderr %q", err, stderr.String())
	}
	lines = append(lines, strings.SplitAfter(string(rest), "\n")...)
	answers := 0
	for _, line := range lines {
		if line == "" {
			continue
		}
		var message map[string]json.RawMessage
		if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &message) != nil || string(message["jsonrpc"]) != `"2.0"` {
			t.Errorf("stdout holds %q, which is not one JSON-RPC 2.0 message on its line", line)
			continue
		}
		if message["result"] != nil || message["error"] != nil {
			answers++
		}
	}
	if answers != 4 {
		t.Errorf("%d JSON-RPC answers on stdout, want one for each of the 4 requests: %q", answers, lines)
	}
}

func TestMCPServeSendsOneRequestThatNamesTheCommand(t *testing.T) {
	bin := cmdtest.Build(t, "envoy")
	version := envoyVersion(t, bin)
	var log requestLog
	listener := log.server(t, func(*http.Request) string { return `[]` })
	cmd := exec.Command(bin, "mcp", "serve")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "ENVOY_URL=" + listener.URL, "ENVOY_TOKEN=fixture-bearer"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	session, err := mcp.NewClient(&mcp.Implementation{Name: "envoy-test", Version: "1"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v; stderr %s", err, stderr.String())
	}
	if requests, _ := log.read(); len(requests) != 0 {
		t.Errorf("starting the server sent %q; want no request before a tool call", requests)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "envoy_sessions", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("envoy_sessions: %+v, %v; stderr %s", result, err, stderr.String())
	}
	if err := session.Close(); err != nil {
		t.Errorf("close: %v; stderr %s", err, stderr.String())
	}
	requests, agents := log.read()
	if len(requests) != 1 || !strings.HasPrefix(requests[0], "GET /v1/sessions") {
		t.Fatalf("envoy_sessions sent %q; want one GET /v1/sessions", requests)
	}
	if !namesTheCommand(agents[0], version, "mcp serve") {
		t.Errorf("User-Agent %q does not name envoy, its version %s and the path mcp serve", agents[0], version)
	}
}

func TestSlackLeavesNameTheCommandInEachSlackRequest(t *testing.T) {
	bin := cmdtest.Build(t, "envoy")
	version := envoyVersion(t, bin)
	var log requestLog
	slack := log.server(t, func(r *http.Request) string {
		if r.Method == http.MethodGet {
			return `{"ok":true,"channel":{"id":"C00000000","is_channel":true,"is_im":false,"is_mpim":false}}`
		}
		return `{"ok":true,"channel":"C00000000","ts":"1700000000.000200"}`
	})
	run := func(stdin string, env []string, args ...string) (string, string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = t.TempDir()
		cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}, env...)
		cmd.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("envoy %s: %v; stderr %q", strings.Join(args, " "), err, stderr.String())
		}
		return stdout.String(), stderr.String()
	}
	check := func(caller string) {
		t.Helper()
		requests, agents := log.read()
		want := []string{"GET /conversations.info?channel=C00000000", "POST /chat.postMessage"}
		if strings.Join(requests, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s sent %q; want %q", caller, requests, want)
		}
		for i, agent := range agents {
			if !namesTheCommand(agent, version, "slack-poster serve") {
				t.Errorf("%s: request %d has User-Agent %q, which does not name envoy, its version %s and the poster's path slack-poster serve", caller, i, agent, version)
			}
		}
		log.mu.Lock()
		log.requests, log.agents = nil, nil
		log.mu.Unlock()
	}

	stdout, stderr := run(fmt.Sprintf(`{"api":%q,"channel":"C00000000","text":"hello"}`, slack.URL), []string{"SLACK_POST_BOT_TOKEN=xoxb-fixture"}, "slack-poster", "serve")
	var answer map[string]any
	if strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") || json.Unmarshal([]byte(stdout), &answer) != nil || answer["ts"] != "1700000000.000200" || stderr != "" {
		t.Errorf("slack-poster serve: stdout %q, stderr %q; want one JSON answer line with the ts and nothing on stderr", stdout, stderr)
	}
	check("slack-poster serve")

	env := append(slackposttest.NewBroker(t).Env("granted", slack.URL), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName)
	if _, stderr := run("hello", env, "slack", "message", "send", "--channel", "C00000000", "--message-file", "-"); stderr != "" {
		t.Errorf("slack message send: stderr %q, want none", stderr)
	}
	check("slack message send")
}
