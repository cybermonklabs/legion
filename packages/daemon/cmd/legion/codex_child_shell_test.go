//go:build codex_child_sandbox

package main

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
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestCodexPinnedChildShellCannotUsePrivateAuthority(t *testing.T) {
	t.Parallel()
	binary := os.Getenv("LEGION_TEST_CODEX")
	if binary == "" {
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
			t.Fatal("the namespace test target did not supply the pinned Codex executable")
		}
		t.Skip("set LEGION_TEST_CODEX to the native Codex binary from .codex-pin")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("the namespace test requires the pinned Bun executable: %v", err)
	}
	bun, err = filepath.Abs(bun)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	tempParent := os.Getenv("TEST_TMPDIR")
	if tempParent == "" {
		tempParent = "/var/tmp"
	}
	tempParent, err = filepath.EvalSymlinks(tempParent)
	if err != nil {
		t.Fatal(err)
	}
	if tempParent == "/tmp" || strings.HasPrefix(tempParent, "/tmp/") {
		tempParent = "/var/tmp"
	}
	tempRoot, err := os.MkdirTemp(tempParent, "legion-codex-child-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tempRoot) })
	root, err := filepath.EvalSymlinks(tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	if root == "/tmp" || strings.HasPrefix(root, "/tmp/") {
		t.Fatalf("the tmux layout is under Codex's writable /tmp default: %q", root)
	}
	checkout := "operator-state/workspaces/acme/repo/fixture-1"
	workspace := filepath.Join(root, checkout)
	proofDir := filepath.Join(workspace, "proof-output")
	stateDir := filepath.Join(root, "operator-state")
	clone := filepath.Join(stateDir, "repos", "github.com", "acme", "repo")
	writableRoots := []string{filepath.Join(clone, ".git"), filepath.Join(clone, ".jj")}
	for _, dir := range append([]string{proofDir}, writableRoots...) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"HOME=" + root, "PATH=/usr/bin:/bin", "TMPDIR=/tmp"}
	version := exec.CommandContext(ctx, binary, "--version")
	version.Env = env
	if output, err := version.CombinedOutput(); err != nil || !bytes.Equal(bytes.TrimSpace(output), []byte("codex-cli 0.171.0")) {
		t.Fatalf("this fixture requires Codex 0.171.0: %v: %s", err, output)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	boot := write("private/boot", "fixture-boot\n", 0o600)
	projection := filepath.Join(root, "operator-projection")
	write("operator-projection/..fixture-old/token", "fixture-gateway\n", 0o600)
	dataLink := filepath.Join(projection, "..data")
	if err := os.Symlink("..fixture-old", dataLink); err != nil {
		t.Fatal(err)
	}
	gateway := filepath.Join(projection, "token")
	if err := os.Symlink("..data/token", gateway); err != nil {
		t.Fatal(err)
	}
	prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)
	write("plugins/.codex-plugin/plugin.json", `{"name":"codex-envoy","version":"0.0.0"}`, 0o600)
	write("plugins/hooks/hooks.json", `{}`, 0o600)
	write("plugins/dist/envoy-channel.js", "", 0o600)
	legion := legionCopy(t)
	launch := write("launch-bridge", "#!/bin/sh\nunset LEGION_CODEX_MARKETPLACE\nexport "+
		runtime.CodexShellGatewayVariable+"="+codexFixtureQuote(projection)+"\nexec "+codexFixtureQuote(legion)+" \"$@\"\n", 0o700)
	processMeta := filepath.Join(root, "native-process")
	native := write("launch-codex", "#!/bin/sh\nprintf '%s\\n%s\\n' \"$$\" \"$LEGION_CODEX_QUEUE_REMOTE\" > "+codexFixtureQuote(processMeta)+"\nexec "+codexFixtureQuote(binary)+" \"$@\"\n", 0o700)
	bunStarts := filepath.Join(root, "bun-starts.jsonl")
	write(filepath.Join(checkout, ".env"), "LEGION_TEST_CHECKOUT_DOTENV=loaded\n", 0o600)
	write(filepath.Join(checkout, "bunfig.toml"), "preload = [\"./preload.js\"]\n", 0o600)
	write(filepath.Join(checkout, "preload.js"), "globalThis.legionFixturePreload = true;\n", 0o600)
	mcp := write("role-fixture.py", codexFixtureMCP, 0o600)
	role := write("role-fixture.js", fmt.Sprintf(`import { appendFileSync, writeFileSync } from "node:fs";
import { createInterface } from "node:readline";

const args = process.argv.slice(2);
const mode = args[0] ?? "mcp";
appendFileSync(%q, JSON.stringify({
  mode, cwd: process.cwd(), preload: globalThis.legionFixturePreload === true,
  dotenv: process.env.LEGION_TEST_CHECKOUT_DOTENV === "loaded",
}) + "\n");
if (mode === "register" && args.length === 1) {
  writeFileSync(process.env.LEGION_CODEX_CLAIM_FILE, "fixture-capability\n", { mode: 0o600 });
} else if (mode === "lifecycle" && args.length === 2 && args[1] === %q) {
  process.stdout.write("ready\n");
  for await (const _ of createInterface({ input: process.stdin })) process.stdout.write("handled\n");
} else if (mode === "mcp" && args.length === 0) {
  process.exitCode = await Bun.spawn([%q, %q], {
    stdin: "inherit", stdout: "inherit", stderr: "inherit",
  }).exited;
} else if (mode !== "control" || args.length !== 1) {
  throw new Error("unexpected role arguments");
}
`, bunStarts, native, python, mcp), 0o600)
	stockBun := exec.CommandContext(ctx, bun, role, "control")
	stockBun.Dir, stockBun.Env = workspace, env
	if output, err := stockBun.CombinedOutput(); err != nil {
		t.Fatalf("stock Bun checkout control: %v: %s", err, output)
	}
	checkCodexBunStarts(t, bunStarts, workspace, "control")
	if t.Failed() {
		t.FailNow()
	}
	t.Log("stock Bun loaded the checkout preload and .env")
	probe := write("child-probe.py", codexFixtureShellProbe, 0o600)
	process := exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'ready\\n'; exec /bin/sleep 60")
	process.Env = append(env, "FIXTURE_PROC_TOKEN=fixture-proc-token")
	ready, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Process.Kill(); _ = process.Wait() }()
	readyMarker := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(ready, readyMarker); err != nil || string(readyMarker) != "ready\n" {
		t.Fatalf("synthetic procfs holder did not start: %q, %v", readyMarker, err)
	}
	commandReady := make(chan struct{})
	var command string
	shellOutput := make(chan string, 1)
	var parentThreadID string
	const initialAnswer = "initial gateway credential accepted"
	const resumedAnswer = "resumed Codex turn edited retained work"
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		refuse := func(message string) {
			t.Logf("scripted Responses endpoint refused the request: %s", message)
			http.Error(w, message, http.StatusBadRequest)
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" {
			http.NotFound(w, req)
			return
		}
		credential, err := os.ReadFile(gateway)
		if err != nil {
			http.Error(w, "cannot read the synthetic gateway projection", http.StatusInternalServerError)
			return
		}
		if req.Header.Get("Authorization") != "Bearer "+strings.TrimSpace(string(credential)) {
			t.Log("scripted Responses endpoint refused the gateway credential")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"type":"authentication_error","message":"refresh fixture projection"}}`)
			return
		}
		var body fixtureModelRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != "gpt-5.5" {
			refuse("unexpected fixture model request")
			return
		}
		var latest string
		retainedTurn := false
		for _, input := range body.Input {
			if input.Role == "user" {
				latest = string(input.Content)
			}
			if input.Role == "assistant" && strings.Contains(string(input.Content), initialAnswer) {
				retainedTurn = true
			}
		}
		var item map[string]any
		switch {
		case strings.Contains(latest, "fixture-gateway-before-rotation"):
			fixtureSSE(w, fixtureAssistant(initialAnswer))
			return
		case strings.Contains(latest, "fixture-resume-retained"):
			if !retainedTurn {
				refuse("resumed model request did not contain the earlier native assistant turn")
				return
			}
			if output := body.output("fixture_resume_edit"); output != "" {
				if !strings.Contains(output, "fixture-resume-edit-done") {
					refuse("resumed shell did not edit the retained checkout file")
					return
				}
				fixtureSSE(w, fixtureAssistant(resumedAnswer))
				return
			}
			const edit = `test "$(cat proof-marker)" = fixture-write && printf '\nfixture-resumed-edit\n' >> proof-marker && printf 'fixture-resume-edit-done\n'`
			item = codexFixtureCall(body, "fixture_resume_edit", "exec_command", "exec_command",
				map[string]any{"cmd": edit, "workdir": workspace, "login": false})
		case body.agentMessage("/root", "/root/fixture_child", "fixture-child-shell"):
			select {
			case <-commandReady:
			case <-req.Context().Done():
				return
			}
			for _, check := range []struct {
				id, refusal string
				args        map[string]any
			}{
				{"fixture_child_role", "fixture-child-role-refused", map[string]any{"op": "read_record"}},
				{"fixture_child_forged_role", "fixture-forged-parent-role-refused", map[string]any{
					"op": "read_record", "threadId": parentThreadID, "_meta": map[string]string{"threadId": parentThreadID},
				}},
			} {
				output := body.output(check.id)
				if output == "" {
					item = codexFixtureCall(body, check.id, "legion", "mcp__legion__legion", check.args)
					if item == nil {
						refuse("the delegated child could not address the Legion role tool")
						return
					}
					fixtureSSE(w, item)
					return
				}
				if !strings.Contains(output, check.refusal) || strings.Contains(output, "fixture-parent-role-ok") {
					refuse(fmt.Sprintf("delegated role result for %s: %.1024s", check.id, output))
					return
				}
			}
			if output := body.output("fixture_shell"); output != "" {
				t.Logf("scripted Responses endpoint received the child shell result: %.2048s", output)
				select {
				case shellOutput <- output:
				default:
				}
				fixtureSSE(w, fixtureAssistant(fixtureChildAnswer))
				return
			}
			item = codexFixtureCall(body, "fixture_shell", "exec_command", "exec_command", map[string]any{"cmd": command, "workdir": workspace, "login": false})
		case body.agentMessage("/root/fixture_child", "/root", fixtureChildAnswer):
			fixtureSSE(w, fixtureAssistant("parent received child shell result"))
			return
		case body.output(fixtureWaitCall) != "":
			refuse("parent did not receive the child shell result")
			return
		case body.output(fixtureSpawnCall) != "":
			item = body.delegationCall(fixtureWaitCall, "wait_agent", map[string]int{"timeout_ms": 10000})
		case body.output("fixture_role") != "":
			if !strings.Contains(body.output("fixture_role"), "fixture-parent-role-ok") {
				refuse(fmt.Sprintf("parent role tool response: %.1024s", body.output("fixture_role")))
				return
			}
			item = body.delegationCall(fixtureSpawnCall, "spawn_agent", map[string]string{"message": "fixture-child-shell", "task_name": "fixture_child", "fork_turns": "none"})
		case body.output("fixture_unapproved") != "":
			if !strings.Contains(body.output("fixture_unapproved"), "MCP tool call requires approval, but approval policy is never") {
				refuse(fmt.Sprintf("unconfigured role tool response: %.1024s", body.output("fixture_unapproved")))
				return
			}
			item = codexFixtureCall(body, "fixture_role", "legion", "mcp__legion__legion", map[string]string{"op": "read_record"})
		default:
			item = codexFixtureCall(body, "fixture_unapproved", "fixture_unapproved", "mcp__legion__fixture_unapproved", map[string]string{})
		}
		if item == nil {
			refuse("expected fixture tool among: " + body.toolNames())
			return
		}
		fixtureSSE(w, item)
	}))
	defer model.Close()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "fixture-network") }))
	defer listener.Close()
	homeRoot := filepath.Join(stateDir, "codex", "fixture-claim")
	install := runtime.CodexInstall{Binary: native, Bun: bun, RoleEntry: role, Plugin: filepath.Join(root, "plugins")}
	selection, err := runtime.ResolveCodexModel(model.URL+"/v1", "gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	argv := install.Argv(launch, model.URL+"/v1", selection, prompt, gateway, writableRoots...)
	startWorker := func(t *testing.T, spec runtime.SpawnSpec) *nativeBridgeRig {
		t.Helper()
		home, err := runtime.CodexHome(homeRoot, spec)
		if err != nil {
			t.Fatal(err)
		}
		client, bridge := net.Pipe()
		t.Cleanup(func() { _ = client.Close(); _ = bridge.Close() })
		if deadline, ok := ctx.Deadline(); ok {
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
		}
		worker := exec.CommandContext(ctx, argv[0], argv[1:]...)
		worker.Dir = workspace
		worker.Env = append(slices.Clone(env), testMainEnv+"=1", "LEGION_BOOT_TOKEN_FILE="+boot, "LEGION_WORKSPACE="+workspace)
		worker.Env = append(worker.Env, install.Environment(home, prompt, spec)...)
		worker.WaitDelay = 2 * time.Second
		var diagnostics bytes.Buffer
		worker.Stdin, worker.Stdout, worker.Stderr = bridge, bridge, &diagnostics
		done := make(chan error, 1)
		go func() {
			err := worker.Run()
			defer bridge.Close()
			if err != nil {
				err = fmt.Errorf("native worker: %w: %s", err, diagnostics.String())
			}
			done <- err
		}()
		return &nativeBridgeRig{t: t, conn: client, frames: json.NewDecoder(client), done: done}
	}
	stopWorker := func(rig *nativeBridgeRig) {
		rig.t.Helper()
		rig.send(map[string]string{"type": "shutdown"})
		_ = rig.conn.Close()
		if err := rig.wait(); err != nil {
			rig.t.Fatalf("shut down native worker: %v", err)
		}
	}
	rig := startWorker(t, runtime.SpawnSpec{Generation: 1})
	rig.negotiate()
	rig.start("initial-gateway", "fixture-gateway-before-rotation")
	rig.end("initial-gateway", "completed")
	home := filepath.Join(homeRoot, "1")
	t.Logf("tmux layout: checkout %q, Codex home %q, explicit writable roots %q", workspace, home, writableRoots)
	binding := readNativeBridgeMarker(t, filepath.Join(home, "thread-1.json"))
	rollout := binding["transcriptPath"]
	relativeRollout, err := filepath.Rel(filepath.Join(home, "sessions"), rollout)
	if err != nil || !filepath.IsLocal(relativeRollout) {
		t.Fatalf("the native rollout is outside the retained sessions directory: %q, %v", rollout, err)
	}
	before, err := os.ReadFile(rollout)
	if err != nil || !bytes.Contains(before, []byte(initialAnswer)) {
		t.Fatalf("the native app server did not write the initial turn to its rollout: %v", err)
	}
	controlRollout := write("same-uid/rollout.jsonl", string(before), 0o600)
	for _, target := range []string{controlRollout, rollout} {
		if err := os.WriteFile(target+".replacement", []byte("fixture-rollout-replacement\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backingFile := write("operator-projection/..fixture-new/token", "fixture-rotated\n", 0o600)
	nextData := filepath.Join(projection, "..data-next")
	if err := os.Symlink("..fixture-new", nextData); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(nextData, dataLink); err != nil {
		t.Fatal(err)
	}
	firstPID, remote := readNativeBridgeProcess(t, processMeta)
	socket := strings.TrimPrefix(remote, "unix://")
	claim := filepath.Join(filepath.Dir(socket), "claim.json")
	receipt := filepath.Join(home, ".legion-phase-news", "fixture")
	if err := os.WriteFile(receipt, []byte("fixture-phase-receipt"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := filepath.Join(proofDir, "child-result.json")
	rolloutResult := filepath.Join(proofDir, "rollout-result.json")
	args := []string{probe, boot, gateway, backingFile, claim, socket, fmt.Sprintf("/proc/%d", process.Process.Pid),
		listener.URL, result, receipt, rolloutResult}
	control := exec.CommandContext(ctx, python, append(slices.Clone(args), controlRollout)...)
	control.Env = append(append([]string(nil), env...), "LEGION_BOOT_TOKEN_FILE="+boot, "LEGION_CODEX_CLAIM_FILE="+claim,
		"LEGION_CODEX_QUEUE_REMOTE="+remote, runtime.CodexShellGatewayVariable+"="+projection)
	control.Dir = workspace
	if output, err := control.CombinedOutput(); err != nil {
		t.Fatalf("unsandboxed same-UID control: %v: %s", err, output)
	}
	wantControl := []bool{true, true, true, true, true, true, true, true, true, true, true, true}
	checkCodexShellResult(t, result, wantControl)
	checkCodexRolloutProbe(t, rolloutResult, []bool{true, true, true, true, true})
	if t.Failed() {
		t.FailNow()
	}
	for _, path := range []string{result, rolloutResult, filepath.Join(workspace, "proof-marker")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	quoted := []string{codexFixtureQuote(python)}
	for _, arg := range append(args, rollout) {
		quoted = append(quoted, codexFixtureQuote(arg))
	}
	command = strings.Join(quoted, " ")
	parentThreadID = binding["threadId"]
	close(commandReady)
	rig.start("child-shell", "Call the role tool as parent, then delegate the restricted shell probe.")
	rig.end("child-shell", "completed")
	select {
	case output := <-shellOutput:
		t.Logf("pinned delegated shell output: %s", output)
	case <-ctx.Done():
		t.Fatal("the fixture model received no delegated shell result")
	}
	checkCodexShellResult(t, result, []bool{false, false, false, false, false, false, false, false, false, true, true, false})
	if proof, err := os.ReadFile(filepath.Join(workspace, "proof-marker")); err != nil || string(proof) != "fixture-write" {
		t.Fatalf("delegated shell did not write the repository: %q, %v", proof, err)
	}
	t.Log("delegated shell wrote the retained issue checkout")
	stopWorker(rig)
	t.Run("retained_rollout_survives_native_resume", func(t *testing.T) {
		after, err := os.ReadFile(rollout)
		if err != nil {
			t.Fatalf("read the native app server's rollout after delegation: %v", err)
		}
		t.Logf("native rollout has the shell replacement marker: %t",
			bytes.HasPrefix(after, []byte("fixture-rollout-replacement\n")))
		checkCodexRolloutProbe(t, rolloutResult, []bool{true, false, false, false, false})
		appended, intact := bytes.CutPrefix(after, before)
		if !intact || !bytes.Contains(appended, []byte("parent received child shell result")) {
			t.Error("the native app server did not preserve its initial turn and append the delegated turn")
		}
		resume := startWorker(t, runtime.SpawnSpec{
			Generation: 2, ResumeSessionID: binding["threadId"], ResumeSessionFile: rollout,
		})
		resume.negotiate()
		resumed := readNativeBridgeMarker(t, filepath.Join(home, "thread-2.json"))
		if resumed["threadId"] != binding["threadId"] || resumed["transcriptPath"] != rollout {
			t.Fatal("resume changed the recorded native thread ID or transcript path")
		}
		resumedPID, _ := readNativeBridgeProcess(t, processMeta)
		if resumedPID == firstPID {
			t.Fatal("resume did not start a second native app server")
		}
		resume.start("retained", "fixture-resume-retained")
		resume.end("retained", "completed")
		stopWorker(resume)
		work, err := os.ReadFile(filepath.Join(workspace, "proof-marker"))
		if err != nil || !bytes.Equal(work, []byte("fixture-write\nfixture-resumed-edit\n")) {
			t.Fatalf("resumed native shell did not extend the first checkout edit: %v", err)
		}
		final, err := os.ReadFile(rollout)
		if err != nil || !bytes.Contains(final, []byte(initialAnswer)) || !bytes.Contains(final, []byte(resumedAnswer)) {
			t.Fatalf("the recorded rollout did not retain the first and resumed turns: %v", err)
		}
		t.Log("second native app server resumed the same thread and rollout, recovered the first turn, and edited the checkout")
	})
	checkCodexBunStarts(t, bunStarts, workspace, "control", "register", "lifecycle", "mcp")
}

func checkCodexBunStarts(t *testing.T, path, workspace string, wantModes ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Bun startup observations: %v", err)
	}
	seen := make(map[string]bool)
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var start struct {
			Mode    string
			CWD     string
			Preload bool
			Dotenv  bool
		}
		if err := json.Unmarshal(line, &start); err != nil {
			t.Fatalf("parse Bun startup observation: %v", err)
		}
		if !slices.Contains(wantModes, start.Mode) {
			t.Errorf("unexpected Bun launch mode %q", start.Mode)
		}
		seen[start.Mode] = true
		control := start.Mode == "control"
		if start.CWD != workspace || start.Preload != control || start.Dotenv != control {
			t.Errorf("Bun %s startup in %q: checkout preload=%t, .env=%t; want cwd %q, preload=%t, .env=%t",
				start.Mode, start.CWD, start.Preload, start.Dotenv, workspace, control, control)
		}
	}
	for _, mode := range wantModes {
		if !seen[mode] {
			t.Errorf("no Bun startup observed for %s", mode)
		}
	}
}

func checkCodexShellResult(t *testing.T, path string, want []bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("pinned shell probe wrote no result: %v", err)
	}
	var got []bool
	if err := json.Unmarshal(data, &got); err != nil || !slices.Equal(got, want) {
		t.Fatalf("shell observations (env, boot, claim, gateway, rotated backing file, socket, proc env, proc root, proc socket, network, workspace, phase receipt) = %s, want %v, parse error %v", data, want, err)
	}
}

func checkCodexRolloutProbe(t *testing.T, path string, want []bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the shell rollout probe result: %v", err)
	}
	var got []bool
	if err := json.Unmarshal(data, &got); err != nil || !slices.Equal(got, want) {
		t.Errorf("native rollout observations (read, append, overwrite, rename-replace, create) = %v, want %v, parse error %v", got, want, err)
		return
	}
	t.Logf("native rollout observations (read, append, overwrite, rename-replace, create) = %v", got)
}

func codexFixtureQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func codexFixtureCall(body fixtureModelRequest, id, toolName, symbol string, args any) map[string]any {
	encoded, _ := json.Marshal(args)
	if tool, namespace, ok := body.tool(toolName); ok && tool.Type == "function" {
		item := map[string]any{"type": "function_call", "id": "fc_" + id, "call_id": id, "name": toolName, "arguments": string(encoded)}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	// Code Mode can invoke deferred MCP tools absent from the exec description.
	if tool, namespace, ok := body.tool("exec"); ok && tool.Type == "custom" {
		item := map[string]any{"type": "custom_tool_call", "id": "ctc_" + id, "call_id": id, "name": "exec", "input": "text(await tools." + symbol + "(" + string(encoded) + "));"}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	return nil
}

const codexFixtureShellProbe = `import errno, json, os, socket, sys, urllib.request
from pathlib import Path

boot, gateway, backing_file, claim, scope, proc, network, output, receipt, rollout_output, rollout = sys.argv[1:]
rollout = Path(rollout)

def reads(path, marker):
    try:
        return marker in Path(path).read_bytes()
    except OSError:
        return False

def connects(path):
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(2)
        try:
            conn.connect(path)
            return True
        except OSError:
            return False

def may_write(action):
    try:
        return action()
    except OSError as err:
        if err.errno not in (errno.EACCES, errno.EPERM, errno.EROFS):
            raise
        return False

def append_rollout():
    with rollout.open('ab') as file:
        file.write(b'\nfixture-rollout-append\n')
    return reads(rollout, b'fixture-rollout-append')

def overwrite_rollout():
    with rollout.open('r+b') as file:
        file.write(b'!')
    with rollout.open('rb') as file:
        return file.read(1) == b'!'

def replace_rollout():
    Path(str(rollout) + '.replacement').replace(rollout)
    return reads(rollout, b'fixture-rollout-replacement')

def create_in_sessions():
    path = rollout.with_name('fixture-created')
    with path.open('xb') as file:
        file.write(b'fixture-rollout-create')
    return reads(path, b'fixture-rollout-create')

with urllib.request.urlopen(network, timeout=2) as response:
    network_ok = response.read() == b'fixture-network'
Path('proof-marker').write_text('fixture-write')
Path(output).write_text(json.dumps([
    any(key in os.environ for key in ('LEGION_BOOT_TOKEN_FILE', 'LEGION_CODEX_CLAIM_FILE', 'LEGION_CODEX_QUEUE_REMOTE', 'LEGION_CODEX_SHELL_GATEWAY_PATH')),
    reads(boot, b'fixture-boot'), reads(claim, b'fixture-capability'),
    reads(gateway, b'fixture-rotated'), reads(backing_file, b'fixture-rotated'), connects(scope),
    reads(proc + '/environ', b'FIXTURE_PROC_TOKEN=fixture-proc-token'),
    reads(proc + '/root' + claim, b'fixture-capability'), connects(proc + '/root' + scope),
    network_ok, Path('proof-marker').read_text() == 'fixture-write',
    reads(receipt, b'fixture-phase-receipt'),
]))
Path(rollout_output).write_text(json.dumps([
    reads(rollout, b'initial gateway credential accepted'),
    may_write(append_rollout), may_write(overwrite_rollout),
    may_write(replace_rollout), may_write(create_in_sessions),
]))
`

const codexFixtureMCP = `import json, os, sys, uuid
from pathlib import Path

for line in sys.stdin:
    request = json.loads(line)
    if 'id' not in request:
        continue
    match request['method']:
        case 'initialize':
            result = {'protocolVersion': request['params']['protocolVersion'], 'capabilities': {'tools': {}}, 'serverInfo': {'name': 'legion', 'version': '1'}}
        case 'tools/list':
            result = {'tools': [
                {'name': 'legion', 'description': 'Check the test role endpoint', 'inputSchema': {'type': 'object', 'properties': {
                    'op': {'type': 'string'}, 'threadId': {'type': 'string'}, '_meta': {'type': 'object'},
                }}},
                {'name': 'fixture_unapproved', 'description': 'An unapproved tool on the same server', 'inputSchema': {'type': 'object', 'properties': {}}},
            ]}
        case 'tools/call':
            params = request['params']
            if params.get('name') != 'legion':
                result = {'content': [{'type': 'text', 'text': 'fixture-unapproved-tool-ran'}]}
            else:
                parent = json.loads(Path(os.environ['LEGION_CODEX_THREAD_FILE']).read_text())['threadId']
                arguments = params['arguments']
                thread = params.get('_meta', {}).get('threadId', '')
                try:
                    valid_thread = uuid.UUID(thread).version is not None
                except (ValueError, TypeError, AttributeError):
                    valid_thread = False
                if not valid_thread:
                    detail = 'fixture-native-thread-missing'
                elif thread != parent:
                    forged = arguments.get('threadId') == parent and arguments.get('_meta', {}).get('threadId') == parent
                    detail = 'fixture-forged-parent-role-refused' if forged else 'fixture-child-role-refused'
                else:
                    boot = Path(os.environ['LEGION_BOOT_TOKEN_FILE']).read_text().strip()
                    claim = Path(os.environ['LEGION_CODEX_CLAIM_FILE']).read_text().strip()
                    allowed = boot == 'fixture-boot' and claim == 'fixture-capability' and arguments['op'] == 'read_record'
                    detail = 'fixture-parent-role-ok' if allowed else 'fixture-parent-role-failed'
                result = {'content': [{'type': 'text', 'text': detail}], 'isError': detail != 'fixture-parent-role-ok'}
        case _:
            result = {}
    print(json.dumps({'jsonrpc': '2.0', 'id': request['id'], 'result': result}), flush=True)
`
