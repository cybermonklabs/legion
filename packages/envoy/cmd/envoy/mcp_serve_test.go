package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/internal/cmdtest"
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
	var want []string
	for _, tool := range envoytools.Tools() {
		want = append(want, tool.Name)
	}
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
