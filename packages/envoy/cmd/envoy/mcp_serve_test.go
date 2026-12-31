package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func TestEveryOperationOfTheCommandIsATool(t *testing.T) {
	call := callWith(migration, "help", "--json")
	if call.exit != 0 {
		t.Fatalf("help --json exit %d: %s", call.exit, call.stderr)
	}
	var doc struct {
		Commands []struct {
			Path []string `json:"path"`
			Kind string   `json:"kind"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(call.stdout), &doc); err != nil || len(doc.Commands) == 0 {
		t.Fatalf("no catalogue commands: %v", err)
	}
	commands := map[string]bool{}
	for _, tool := range envoytools.Tools() {
		commands[strings.Join(tool.Command, " ")] = true
	}
	paths := map[string]bool{}
	operations := 0
	for _, row := range doc.Commands {
		name := strings.Join(row.Path, " ")
		paths[name] = true
		if len(row.Path) == 0 || slices.Contains([]string{"group", "protocol", "entry point"}, row.Kind) || slices.Contains([]string{"help", "completion"}, row.Path[0]) {
			continue
		}
		operations++
		if !commands[name] {
			t.Errorf("envoy %s (%s) has no tool", name, row.Kind)
		}
	}
	if operations == 0 {
		t.Fatal("the catalogue lists no operation: UNKNOWN")
	}
	for command := range commands {
		if !paths[command] {
			t.Errorf("a tool gives envoy %s, which the catalogue does not list", command)
		}
	}
}

func mcpServe(t *testing.T, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(cmdtest.Build(t, "envoy"), "mcp", "serve")
	cmd.Dir = t.TempDir()
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}, env...)
	return cmd
}

func TestMCPServeListsTheToolsAndStopsAtTheEndOfItsInput(t *testing.T) {
	recorder := clitest.NewRecorder(t)
	cmd := mcpServe(t, "ENVOY_URL="+recorder.URL())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	session, err := mcp.NewClient(&mcp.Implementation{Name: "envoy-test", Version: "1"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v; stderr %s", err, stderr.String())
	}
	if init := session.InitializeResult(); init == nil || init.ServerInfo == nil || init.ServerInfo.Name != "envoy" {
		t.Errorf("server info %+v, want envoy", init)
	}
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	want := append(envoytoolstest.Names(envoytoolstest.Today(t)), envoytoolstest.Added...)
	slices.Sort(names)
	slices.Sort(want)
	if len(want) == 0 || !slices.Equal(names, want) {
		t.Errorf("envoy mcp serve lists %v, want %v", names, want)
	}
	if err := session.Close(); err != nil {
		t.Errorf("the server did not exit cleanly when its input ended: %v; stderr %s", err, stderr.String())
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Errorf("exit state %v, want 0", cmd.ProcessState)
	}
	if contacts := recorder.Requests(); len(contacts) != 0 {
		t.Errorf("listing the tools made listener requests: %q", contacts)
	}
}

func TestMCPServePostsToSlackThroughTheBrokerAndItsOwnPoster(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.JSON(map[string]any{"ok": true, "channel": "C00000000", "ts": "1700000000.000300"})), nil)
	broker := slackposttest.NewBroker(t)
	recorder := clitest.NewRecorder(t)
	cmd := mcpServe(t, append(broker.Env("granted", slack.URL), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName, "ENVOY_URL="+recorder.URL())...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	session, err := mcp.NewClient(&mcp.Implementation{Name: "envoy-test", Version: "1"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v; stderr %s", err, stderr.String())
	}
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "slack_post", Arguments: map[string]any{"channel": "C00000000", "thread_ts": "1700000000.000100", "text": "Filed as ACME-12."}})
	if err != nil {
		t.Fatalf("slack_post: %v; stderr %s", err, stderr.String())
	}
	if len(result.Content) != 1 {
		t.Fatalf("slack_post gave %d content items, want one", len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || result.IsError {
		t.Fatalf("slack_post gave %#v (error %t), want a text result; stderr %s", result.Content[0], result.IsError, stderr.String())
	}
	var posted map[string]any
	if err := json.Unmarshal([]byte(text.Text), &posted); err != nil {
		t.Fatalf("slack_post result %q: %v", text.Text, err)
	}
	if want := map[string]any{"channel": "C00000000", "thread_ts": "1700000000.000100", "ts": "1700000000.000300"}; !reflect.DeepEqual(posted, want) {
		t.Errorf("slack_post result %s, want %v", text.Text, want)
	}

	calls := slack.Calls()
	if len(calls) != 1 {
		t.Fatalf("Slack got %d chat.postMessage calls, want one: %+v", len(calls), calls)
	}
	var body map[string]any
	if err := json.Unmarshal(calls[0].Body, &body); err != nil {
		t.Fatalf("chat.postMessage body %q: %v", calls[0].Body, err)
	}
	if want := map[string]any{"channel": "C00000000", "thread_ts": "1700000000.000100", "text": "Filed as ACME-12."}; calls[0].Path != slackposttest.PostPath ||
		calls[0].Authorization != "Bearer "+slackposttest.Token || !reflect.DeepEqual(body, want) {
		t.Errorf("Slack got %s %s with %q, want %s with the released token and %v", calls[0].Path, calls[0].Body, calls[0].Authorization, slackposttest.PostPath, want)
	}

	asked, command := broker.Asked(t)
	if want := []string{slackposttest.SecretName + "=SLACK_POST_BOT_TOKEN", "--reason", "slack_post: reply in Slack channel C00000000, thread 1700000000.000100", "--wait", "0s"}; !slices.Equal(asked, want) {
		t.Errorf("agent-secrets was asked %q, want %q", asked, want)
	}
	if len(command) != 3 || command[1] != "slack-poster" || command[2] != "serve" {
		t.Fatalf("agent-secrets ran %q, want envoy slack-poster serve", command)
	}
	ran, err := os.Stat(command[0])
	if err != nil {
		t.Fatal(err)
	}
	served, err := os.Stat(cmd.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(ran, served) {
		t.Errorf("agent-secrets ran %s, want the envoy program that serves MCP, %s", command[0], cmd.Path)
	}
	if contacts := recorder.Requests(); len(contacts) != 0 {
		t.Errorf("a Slack post made listener requests: %q", contacts)
	}
}

func TestMCPServeDoesNotStartForAGoHarnessWithoutASocket(t *testing.T) {
	cmd := mcpServe(t, "ENVOY_URL=http://127.0.0.1:9", "ENVOY_AGENT_SOCKET_KIND=go-harness")
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.HasPrefix(stderr.String(), "GO_HARNESS_WITHOUT_SOCKET: ") || stdout.Len() != 0 {
		t.Errorf("exit %v, stdout %q, stderr %q; want exit 1 with GO_HARNESS_WITHOUT_SOCKET and nothing on stdout", err, stdout.String(), stderr.String())
	}
}
