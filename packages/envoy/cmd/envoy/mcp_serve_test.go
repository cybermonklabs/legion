package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/mod/modfile"
)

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

func TestMCPServeGivesTheVersionThatEnvoyVersionOfTheSameBinaryPrints(t *testing.T) {
	cmd := mcpServe(t, "ENVOY_URL="+clitest.NewRecorder(t).URL())
	version := exec.Command(cmd.Path, "--version")
	version.Env = cmd.Env
	out, err := version.Output()
	if err != nil {
		t.Fatalf("%s --version: %v", cmd.Path, err)
	}
	printed, named := strings.CutPrefix(strings.TrimSuffix(string(out), "\n"), "envoy ")
	if !named || printed == "" || strings.ContainsAny(printed, " \n") {
		t.Fatalf("envoy --version printed %q; want one line, the name envoy and the build's version", out)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	session, err := mcp.NewClient(&mcp.Implementation{Name: "envoy-test", Version: "1"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v; stderr %s", err, stderr.String())
	}
	t.Cleanup(func() { _ = session.Close() })
	var info *mcp.Implementation
	if init := session.InitializeResult(); init != nil {
		info = init.ServerInfo
	}
	if info == nil || info.Name != "envoy" || info.Version != printed {
		t.Errorf("serverInfo %+v; want the name envoy and the version %q that %s --version prints (NC-6, r5/rulings-nc.md item 2)", info, printed, cmd.Path)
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

func TestMCPServeAnswersEveryRequestItReadBeforeItsInputEnded(t *testing.T) {
	recorder := clitest.NewRecorder(t)
	cmd := mcpServe(t, "ENVOY_URL="+recorder.URL())
	initialize, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": mcp.SupportedProtocolVersions()[0], "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "envoy-test", "version": "1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = strings.NewReader(string(initialize) + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}` + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("envoy mcp serve with piped input: %v; stderr %s", err, stderr.String())
	}
	answers := map[float64]map[string]json.RawMessage{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		var answer map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &answer); err != nil {
			t.Fatalf("stdout line %q is not JSON: %v", line, err)
		}
		var id float64
		if err := json.Unmarshal(answer["id"], &id); err == nil {
			answers[id] = answer
		}
	}
	for _, id := range []float64{1, 2} {
		answer, ok := answers[id]
		if !ok {
			t.Errorf("no answer to request %v of the piped input; stdout %q, stderr %q", id, out, stderr.String())
			continue
		}
		if _, ok := answer["result"]; !ok {
			t.Errorf("request %v got %s; want a result", id, answer["error"])
		}
	}
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if raw, ok := answers[2]["result"]; ok {
		if err := json.Unmarshal(raw, &listed); err != nil || len(listed.Tools) == 0 {
			t.Errorf("tools/list result %s: %v; want the tools", raw, err)
		}
	}
}

func TestVersionJSONNamesTheMCPSDKAndItsProtocolVersions(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("this test binary has no build information, so the SDK version is not checked: UNKNOWN")
	}
	sdk := ""
	for _, dep := range info.Deps {
		if dep.Path == "github.com/modelcontextprotocol/go-sdk" {
			sdk = dep.Version
		}
	}
	cmd := exec.Command(cmdtest.Build(t, "envoy"), "--version", "--json")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("envoy --version --json: %v", err)
	}
	var got struct {
		Name    string          `json:"name"`
		Version string          `json:"version"`
		Build   json.RawMessage `json:"build"`
		MCP     struct {
			SDK              string   `json:"go_sdk"`
			ProtocolVersions []string `json:"protocol_versions"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("envoy --version --json printed %q: %v", out, err)
	}
	if got.Name != "envoy" || got.Version == "" || len(got.Build) == 0 {
		t.Errorf("%s; want the name envoy, its version and its build", out)
	}
	if got.MCP.SDK != sdk || !slices.Equal(got.MCP.ProtocolVersions, mcp.SupportedProtocolVersions()) {
		t.Errorf("%s; want go_sdk %q (debug.ReadBuildInfo) and protocol_versions %v (mcp.SupportedProtocolVersions)", out, sdk, mcp.SupportedProtocolVersions())
	}
}

func goModRequirements(file *modfile.File, module string) (versions, replacements []string) {
	for _, r := range file.Require {
		if r.Mod.Path == module {
			versions = append(versions, r.Mod.Version)
		}
	}
	for _, r := range file.Replace {
		if r.Old.Path == module {
			replacements = append(replacements, r.New.Path+" "+r.New.Version)
		}
	}
	return versions, replacements
}

func TestTheMCPSDKVersionIsTheOneRequirementOfGoMod(t *testing.T) {
	const module = "github.com/modelcontextprotocol/go-sdk"
	control, err := modfile.Parse("control", []byte("module m\n\nrequire "+module+" v1.0.0\n\nrequire (\n\t"+module+" v1.0.0 // indirect\n)\n\nreplace "+module+" => ../sdk\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if versions, replacements := goModRequirements(control, module); len(versions) != 2 || len(replacements) != 1 {
		t.Fatalf("control: a go.mod with two requirements of the SDK and one replacement reads as %v and %v", versions, replacements)
	}
	path := testcheckout.In(t, "../../go.mod")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := modfile.Parse(path, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if file.Module == nil || len(file.Require) == 0 {
		t.Fatalf("%s names no module or no requirement, so the SDK pin was not read: UNKNOWN", path)
	}
	versions, replacements := goModRequirements(file, module)
	if len(replacements) != 0 {
		t.Errorf("%s replaces %s with %v; want the required version built", path, module, replacements)
	}
	if len(versions) != 1 {
		t.Fatalf("%s requires %s %d times (%v); want one requirement", path, module, len(versions), versions)
	}
	cmd := exec.Command(cmdtest.Build(t, "envoy"), "--version", "--json")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("envoy --version --json: %v", err)
	}
	var printed struct {
		MCP struct {
			SDK *string `json:"go_sdk"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(out, &printed); err != nil || printed.MCP.SDK == nil {
		t.Fatalf("envoy --version --json printed %q (%v); want mcp.go_sdk", out, err)
	}
	if *printed.MCP.SDK != versions[0] {
		t.Errorf("envoy --version --json prints go_sdk %q; want %q, the one requirement of %s in %s", *printed.MCP.SDK, versions[0], module, path)
	}
}
