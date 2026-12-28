//go:build codex_child_sandbox

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	manifest, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/claude-envoy/codex/.codex-plugin/plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	write("plugin/.codex-plugin/plugin.json", string(manifest), 0o600)
	write("plugin/hooks/hooks.json", codexFixtureHooks, 0o600)
	write("plugin/dist/envoy-channel.js", codexFixtureEnvoyServer, 0o600)
	role := write("role.js", `import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";
switch (process.argv[2]) {
  case "register": {
    const proof = JSON.parse(readFileSync(process.env.LEGION_CODEX_DISPATCH_PROOF, "utf8"));
    const marker = JSON.parse(readFileSync(process.env.LEGION_CODEX_THREAD_FILE, "utf8"));
    if (proof.threadId !== marker.threadId || proof.generation !== 1) {
      throw new Error("registration did not receive the bound thread's Dispatch proof");
    }
    break;
  }
  case "lifecycle":
    process.stdout.write("ready\n");
    for await (const _ of createInterface({ input: process.stdin })) process.stdout.write("handled\n");
    break;
}
`, 0o600)
	boot := write("private/boot", "fixture-boot\n", 0o600)
	gateway := write("gateway/token", "fixture-gateway\n", 0o600)
	prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)
	legion := legionCopy(t)
	home := filepath.Join(root, "codex", "1")
	proofPath := filepath.Join(home, ".legion-dispatch", "1.json")

	answered := make(chan fixtureModelRequest, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body fixtureModelRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || req.URL.Path != "/v1/responses" {
			http.Error(w, "unexpected fixture model request", http.StatusBadRequest)
			return
		}
		for _, name := range []string{"request_user_input", "request_user_input_async", "send_message_to_user_async"} {
			if _, _, offered := body.tool(name); offered {
				t.Errorf("the managed Codex worker offered a native ask tool: %s", name)
				http.Error(w, "native ask tool offered", http.StatusBadRequest)
				return
			}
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
		if body.output("proof_permissions") == "" {
			script := `mkdir ` + codexFixtureQuote(filepath.Join(home, "fixture-shell-write")) +
				` && test -s "$LEGION_CODEX_DISPATCH_PROOF" && test "$LEGION_CODEX_DISPATCH_PROOF" = ` +
				codexFixtureQuote(proofPath) + ` && if mkdir ` + codexFixtureQuote(filepath.Join(filepath.Dir(proofPath), "shell-wrote")) +
				` 2>/dev/null; then printf 'proof writable'; else printf 'proof readable and read-only'; fi`
			item := codexFixtureCall(body, "proof_permissions", "exec_command", "exec_command",
				map[string]any{"cmd": script, "workdir": root, "login": false})
			if item == nil {
				http.Error(w, "no executable tool to probe proof permissions", http.StatusBadRequest)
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
	argv := install.Argv(legion, model.URL+"/v1", selection, prompt, gateway)
	worker := exec.CommandContext(ctx, argv[0], argv[1:]...)
	worker.Dir = root
	worker.Env = append([]string{"HOME=" + root, "PATH=/usr/bin:/bin", "TMPDIR=/tmp", testMainEnv + "=1", "LEGION_BOOT_TOKEN_FILE=" + boot,
		"LEGION_ROLE=implementer", "LEGION_GENERATION=1"},
		install.Environment(home, prompt, runtime.SpawnSpec{Generation: 1})...)
	rig := startCodexFixtureWorker(t, ctx, worker)
	verifyPinnedWorkerDispatchProof(t, proofPath, home)
	rig.start("tools", "Call the plugin's tools.")
	rig.end("tools", "completed")
	stopCodexFixtureWorker(t, rig)

	body := <-answered
	if output := body.output("proof_permissions"); !strings.Contains(output, "proof readable and read-only") {
		t.Errorf("proof permissions in the worker shell = %.1024s", output)
	}
	for _, call := range calls {
		if output := body.output("call_" + call.tool); !strings.Contains(output, call.answer) {
			t.Errorf("%s answered %.1024s, want %q", call.tool, output, call.answer)
		}
	}
}

func verifyPinnedWorkerDispatchProof(t *testing.T, path, home string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var proof struct {
		ThreadID   string `json:"threadId"`
		Generation int    `json:"generation"`
		PID        int    `json:"pid"`
		Start      string `json:"start"`
		Device     string `json:"device"`
		Inode      string `json:"inode"`
		Catalog    string `json:"catalog"`
	}
	marker := readNativeBridgeMarker(t, filepath.Join(home, "thread-1.json"))
	if err := json.Unmarshal(data, &proof); err != nil || proof.ThreadID != marker["threadId"] || proof.Generation != 1 ||
		proof.PID <= 1 || proof.Start == "" || proof.Device == "" || proof.Inode == "" || filepath.Dir(proof.Catalog) != filepath.Dir(path) {
		t.Fatalf("native worker Dispatch proof = %s, %v", data, err)
	}
	for file, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700, proof.Catalog: 0o600} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("proof path %s = %v, %v, want mode %o", file, info, err, mode)
		}
	}
	process := fmt.Sprintf("/proc/%d", proof.PID)
	nativeEnv, err := os.ReadFile(filepath.Join(process, "environ"))
	if err != nil || !slices.Contains(strings.Split(string(nativeEnv), "\x00"), "LEGION_CODEX_DISPATCH_PROOF="+path) {
		t.Fatalf("native process does not carry the exact Dispatch proof path: %v", err)
	}
	stat, err := os.ReadFile(filepath.Join(process, "stat"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 || fields[19] != proof.Start {
		t.Fatalf("proof start tick %s did not match the native app server", proof.Start)
	}
	exe, err := os.Stat(filepath.Join(process, "exe"))
	if err != nil {
		t.Fatal(err)
	}
	exeStat := exe.Sys().(*syscall.Stat_t)
	if strconv.FormatUint(uint64(exeStat.Dev), 10) != proof.Device || strconv.FormatUint(exeStat.Ino, 10) != proof.Inode {
		t.Fatalf("proof executable identity %s:%s did not match the native app server", proof.Device, proof.Inode)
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
