//go:build codex_child_sandbox

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestCodexWorkerRunsOnlyApprovedEnvoyTools(t *testing.T) {
	t.Parallel()
	const refusal = "MCP tool call requires approval, but approval policy is never"
	calls := []struct{ tool, answer string }{
		{"dispatch", "ran dispatch"},
		{"envoy_send", "ran envoy_send"},
		{"envoy_publish", "ran envoy_publish"},
		{"envoy_subscribe", "ran envoy_subscribe"},
		{"envoy_role_set", refusal},
		{"slack_post", refusal},
	}
	binary, bun := codexFixturePrograms(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	root, write := codexFixtureRoot(t)
	requireCodexSandbox(t, ctx, binary, []string{"HOME=" + root, "PATH=/usr/bin:/bin", "TMPDIR=/tmp"})
	manifest, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/claude-envoy/codex/.codex-plugin/plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	write("plugin/.codex-plugin/plugin.json", string(manifest), 0o600)
	write("plugin/hooks/hooks.json", codexFixtureHooks, 0o600)
	write("plugin/dist/envoy-channel.js", codexFixtureEnvoyServer, 0o600)
	role := write("role.js", "", 0o600)
	boot := write("private/boot", "fixture-boot\n", 0o600)
	gateway := write("gateway/token", "fixture-gateway\n", 0o600)
	prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)
	launch := write("launch-bridge", "#!/bin/sh\nunset "+runtime.CodexRoleEntryVariable+"\nexec "+codexFixtureQuote(legionCopy(t))+" \"$@\"\n", 0o700)

	answered := make(chan fixtureModelRequest, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body fixtureModelRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || req.URL.Path != "/v1/responses" {
			http.Error(w, "unexpected fixture model request", http.StatusBadRequest)
			return
		}
		for _, call := range calls {
			if body.output("call_"+call.tool) != "" {
				continue
			}
			item := codexFixtureCall(body, "call_"+call.tool, call.tool, "mcp__envoy__"+call.tool, struct{}{})
			if item == nil {
				t.Logf("Codex offered no way to call %s among: %s", call.tool, body.toolNames())
				http.Error(w, "the fixture tool is not offered", http.StatusBadRequest)
				return
			}
			fixtureSSE(w, item)
			return
		}
		select {
		case answered <- body:
		default:
		}
		fixtureSSE(w, fixtureAssistant("called the plugin's tools"))
	}))
	defer model.Close()

	selection, err := runtime.ResolveCodexModel(model.URL+"/v1", "gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	install := runtime.CodexInstall{Binary: binary, Bun: bun, RoleEntry: role, Plugin: filepath.Join(root, "plugin")}
	argv := install.Argv(launch, model.URL+"/v1", selection, prompt, gateway)
	worker := exec.CommandContext(ctx, argv[0], argv[1:]...)
	worker.Dir = root
	worker.Env = append([]string{"HOME=" + root, "PATH=/usr/bin:/bin", "TMPDIR=/tmp", testMainEnv + "=1", "LEGION_BOOT_TOKEN_FILE=" + boot},
		install.Environment(filepath.Join(root, "codex", "1"), prompt, runtime.SpawnSpec{Generation: 1})...)
	rig := startCodexFixtureWorker(t, ctx, worker)
	rig.start("tools", "Call the plugin's tools.")
	rig.end("tools", "completed")
	stopCodexFixtureWorker(t, rig)

	body := <-answered
	if names := body.toolNames(); strings.Contains(names, "request_user_input") {
		t.Errorf("Codex offers the worker its own question tool among: %s", names)
	}
	for _, call := range calls {
		if output := body.output("call_" + call.tool); !strings.Contains(output, call.answer) {
			t.Errorf("%s answered %.1024s, want %q", call.tool, output, call.answer)
		}
	}
}

const codexFixtureHooks = `{"hooks":{
  "SessionStart":[{"hooks":[{"type":"command","command":"true"}]}],
  "SessionEnd":[{"hooks":[{"type":"command","command":"true"}]}],
  "PostToolUse":[{"hooks":[{"type":"command","command":"true"}]}],
  "Stop":[{"hooks":[{"type":"command","command":"true"}]}]
}}`

const codexFixtureEnvoyServer = `import { createInterface } from "node:readline";

const inputSchema = { type: "object", properties: {} };
const tools = ["dispatch", "envoy_send", "envoy_publish", "envoy_subscribe", "envoy_role_set", "slack_post"].map((name) => ({ name, inputSchema }));
for await (const line of createInterface({ input: process.stdin })) {
  const { id, method, params } = JSON.parse(line);
  if (id === undefined) continue;
  let result = {};
  if (method === "initialize") {
    result = { protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "envoy", version: "1" } };
  } else if (method === "tools/list") {
    result = { tools };
  } else if (method === "tools/call") {
    result = { content: [{ type: "text", text: "ran " + params.name }] };
  }
  console.log(JSON.stringify({ jsonrpc: "2.0", id, result }));
}
`
