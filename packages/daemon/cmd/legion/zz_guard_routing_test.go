//go:build codex_guard_routing

package main

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const guardRoleFixture = `
import { writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
const mode = process.argv[2] ?? "";
if (mode === "register") {
  const claimFile = process.env.LEGION_CODEX_CLAIM_FILE;
  if (claimFile) writeFileSync(claimFile, "guard-fixture-claim\n", { mode: 0o600 });
} else if (mode === "lifecycle") {
  process.stdout.write("ready\n");
  for await (const _ of createInterface({ input: process.stdin })) process.stdout.write("handled\n");
} else if (mode === "control") {
  // no-op
} else {
  process.exit(0);
}
`

const guardPluginJSON = `{"name":"codex-envoy","version":"1.0.0","description":"Guard routing test"}`

const guardHooksJSON = `{
  "description": "Envoy hooks from the shipped plugin",
  "hooks": {
    "SessionStart": [{"hooks":[{"type":"command","command":"bun --no-env-file --config=/dev/null \"${PLUGIN_ROOT}/dist/codex-hook.js\" session-start","timeout":5}]}],
    "SessionEnd": [{"hooks":[{"type":"command","command":"bun --no-env-file --config=/dev/null \"${PLUGIN_ROOT}/dist/codex-hook.js\" session-end","timeout":3}]}],
    "PostToolUse": [{"hooks":[{"type":"command","command":"bun --no-env-file --config=/dev/null \"${PLUGIN_ROOT}/dist/codex-tool-hook.js\"","timeout":10}]}],
    "Stop": [{"hooks":[{"type":"command","command":"bun --no-env-file --config=/dev/null \"${PLUGIN_ROOT}/dist/session-hook.js\" stop","timeout":5}]}]
  }
}`

var agentIDGuardRE = regexp.MustCompile(
	`(?m)^\s*if\s*\(\s*"agent_id"\s+in\s+input\s*&&\s*typeof\s+input\.agent_id\s*===?\s*"string"\s*&&\s*input\.agent_id\s*!==?\s*""\s*\)\s*\n?\s*return;?\s*$`,
)

type observation struct {
	mu               sync.Mutex
	rootSawPayload   bool
	helperSawPayload bool
	helperRequests   int
	rootPostToolReqs int
	payloadSeenCount int
	injected         bool
	timedOut         bool
	t1PreToolChild   time.Time
	t2InjectionDone  time.Time
	t3PostToolChild  time.Time
	t4RootPostChild  time.Time
}

type tvCall struct {
	Tool   string `json:"tool"`
	Server string `json:"server"`
	Args   any    `json:"args"`
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func inboxItemName() string {
	return fmt.Sprintf("%015d", time.Now().UnixMilli()) + "-" + randomHex(4) + ".json"
}

func unpackBuiltPlugin(t *testing.T, tarPath, destRoot string) string {
	t.Helper()
	pluginDir := filepath.Join(destRoot, "plugins")
	f, err := os.Open(tarPath)
	if err != nil {
		t.Fatalf("open built tar: %v", err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		target := filepath.Join(pluginDir, hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)|0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				t.Fatal(err)
			}
			_ = out.Close()
		}
	}
	hookBundle := filepath.Join(pluginDir, "dist", "codex-tool-hook.js")
	if info, err := os.Stat(hookBundle); err != nil || info.Size() == 0 {
		t.Fatalf("built tar did not contain dist/codex-tool-hook.js (stat=%v, err=%v)", info, err)
	}
	writeFile := func(name, body string) {
		path := filepath.Join(pluginDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(".codex-plugin/plugin.json", guardPluginJSON)
	writeFile("hooks/hooks.json", guardHooksJSON)
	if _, err := os.Stat(filepath.Join(pluginDir, "dist", "envoy-channel.js")); os.IsNotExist(err) {
		writeFile("dist/envoy-channel.js", "")
	}
	return pluginDir
}

func createMutantPlugin(t *testing.T, srcPlugin, destRoot string) (string, int) {
	t.Helper()
	mutantDir := filepath.Join(destRoot, "mutant-plugins")
	if err := filepath.WalkDir(srcPlugin, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(srcPlugin, path)
		target := filepath.Join(mutantDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	}); err != nil {
		t.Fatalf("copy plugin for mutant: %v", err)
	}
	hookPath := filepath.Join(mutantDir, "dist", "codex-tool-hook.js")
	hookData, err := os.ReadFile(hookPath)
	if err != nil {
		t.Fatal(err)
	}
	matches := agentIDGuardRE.FindAllIndex(hookData, -1)
	if len(matches) != 1 {
		t.Fatalf("expected exactly 1 agent_id guard in codex-tool-hook.js, found %d", len(matches))
	}
	mutantData := agentIDGuardRE.ReplaceAll(hookData, []byte("/* GUARD REMOVED BY MUTANT */"))
	if err := os.WriteFile(hookPath, mutantData, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("mutant: removed agent_id guard at byte offset %d-%d (%d bytes total)",
		matches[0][0], matches[0][1], len(hookData))
	return mutantDir, len(matches)
}

func startGuardListener(t *testing.T) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "guard-access", "token_type": "DPoP", "expires_in": 600,
			})
		case "/legion/v1/claims/register":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"claimToken": "guard-claim", "tree": "GUARD-1", "issue": "GUARD-1",
				"role": "implementer", "generation": 1, "secret": "guard-secret", "promptAgents": []any{},
			})
		case "/legion/v1/claims/ready":
			w.WriteHeader(204)
		case "/legion/v1/claims/owed":
			_ = json.NewEncoder(w).Encode(map[string]any{"owes": false, "work": ""})
		case "/legion/v1/claims/task":
			_ = json.NewEncoder(w).Encode(map[string]any{"task": ""})
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}

func locateBuiltTar(t *testing.T) string {
	t.Helper()
	envPath := os.Getenv("LEGION_TEST_CLAUDE_ENVOY_BUILT")
	if envPath == "" {
		t.Fatal("LEGION_TEST_CLAUDE_ENVOY_BUILT is required")
	}
	if !filepath.IsAbs(envPath) {
		if srcDir := os.Getenv("TEST_SRCDIR"); srcDir != "" {
			envPath = filepath.Join(srcDir, envPath)
		}
	}
	tarPath := filepath.Join(envPath, "claude-envoy-built.tar")
	if _, err := os.Stat(tarPath); err == nil {
		return tarPath
	}
	if _, err := os.Stat(envPath); err == nil {
		return envPath
	}
	t.Fatalf("LEGION_TEST_CLAUDE_ENVOY_BUILT=%s: tar not found", envPath)
	return ""
}

func testGuardRouting(t *testing.T, pluginDir string, expectHelperSees bool) {
	codex, bun := codexFixturePrograms(t)
	root, write := codexFixtureRoot(t)
	workspace := filepath.Join(root, "repo")
	write("repo/README.md", "fixture\n", 0o600)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()

	if gitOut, err := exec.CommandContext(ctx, "git", "init", "-q", workspace).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, gitOut)
	}
	roleEntry := write("role-fixture.js", guardRoleFixture, 0o600)
	gateway := write("gateway/token", "fixture-gateway\n", 0o600)
	prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)
	listener := startGuardListener(t)

	var mu sync.Mutex
	attempts := map[string]int{}
	childToolStarted := make(chan struct{}, 1)
	messageInjected := make(chan struct{})
	var postChildPhase bool
	var obs observation
	const payload = "guard-proof-canary"

	step := func(body fixtureModelRequest, who string, calls []tvCall, limit int) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		for index, call := range calls {
			key := fmt.Sprintf("g1_%s_%d_%s", who, index, call.Tool)
			for {
				id := fmt.Sprintf("%s_%d", key, attempts[key])
				output := body.output(id)
				if output == "" {
					symbol := "mcp__" + cmp.Or(call.Server, "envoy") + "__" + call.Tool
					if call.Server == "-" {
						symbol = call.Tool
					}
					return codexFixtureCall(body, id, call.Tool, symbol, call.Args)
				}
				starting := strings.Contains(output, "not ready") || strings.Contains(output, "starting")
				if starting && attempts[key]+1 < limit {
					attempts[key]++
					time.Sleep(400 * time.Millisecond)
					continue
				}
				break
			}
		}
		return fixtureAssistant("done")
	}

	countPayload := func(body fixtureModelRequest) int {
		count := 0
		for _, input := range body.Input {
			count += strings.Count(string(input.Content), payload)
		}
		return count
	}

	subscribeCalls := []tvCall{{Tool: "envoy_subscribe", Server: "envoy", Args: map[string]any{"topics": []string{"notifications.guard.test"}}}}
	childCalls := []tvCall{{Tool: "envoy_send", Server: "envoy", Args: map[string]any{"target_session": "ses_peer", "message": "child-work-done"}}}

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body fixtureModelRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || req.URL.Path != "/v1/responses" {
			http.Error(w, "bad", 400)
			return
		}
		var latest string
		for _, input := range body.Input {
			if input.Role == "user" {
				latest = string(input.Content)
			}
		}
		var item map[string]any
		switch {
		case body.agentMessage("/root", "/root/fixture_child", "tv-child"):
			now := time.Now()
			obs.mu.Lock()
			obs.helperRequests++
			reqNum := obs.helperRequests
			n := countPayload(body)
			if n > 0 {
				obs.helperSawPayload = true
				obs.payloadSeenCount += n
			}
			if reqNum == 1 {
				obs.t1PreToolChild = now
			} else if !obs.t2InjectionDone.IsZero() && obs.t3PostToolChild.IsZero() {
				obs.t3PostToolChild = now
			}
			obs.mu.Unlock()
			select {
			case childToolStarted <- struct{}{}:
			default:
			}
			select {
			case <-messageInjected:
			case <-time.After(30 * time.Second):
				obs.mu.Lock()
				obs.timedOut = true
				obs.mu.Unlock()
				t.Error("TIMEOUT waiting for injection in child handler")
			}
			item = step(body, "child", childCalls, 10)
			if item["type"] == "message" {
				item = fixtureAssistant(fixtureChildAnswer)
			}

		case postChildPhase || strings.Contains(latest, "tv-postchild"):
			mu.Lock()
			postChildPhase = true
			mu.Unlock()
			obs.mu.Lock()
			obs.rootPostToolReqs++
			n := countPayload(body)
			if n > 0 {
				obs.rootSawPayload = true
				obs.payloadSeenCount += n
			}
			if obs.t4RootPostChild.IsZero() {
				obs.t4RootPostChild = time.Now()
			}
			obs.mu.Unlock()
			item = fixtureAssistant("done")

		case strings.Contains(latest, "tv-tools"):
			item = step(body, "root", subscribeCalls, 40)

		case strings.Contains(latest, "tv-spawn"):
			switch {
			case body.agentMessage("/root/fixture_child", "/root", fixtureChildAnswer):
				item = fixtureAssistant("child finished, do tv-postchild")
			case body.output(fixtureWaitCall) != "":
				item = fixtureAssistant("child did not finish")
			case body.output(fixtureSpawnCall) != "":
				item = body.delegationCall(fixtureWaitCall, "wait_agent", map[string]int{"timeout_ms": 90000})
			default:
				item = body.delegationCall(fixtureSpawnCall, "spawn_agent", map[string]string{"message": "tv-child", "task_name": "fixture_child", "fork_turns": "none"})
			}

		default:
			item = fixtureAssistant("ok")
		}
		if item == nil {
			t.Errorf("no tool among: %s", body.toolNames())
			http.Error(w, "no tool", 400)
			return
		}
		fixtureSSE(w, item)
	}))
	defer model.Close()

	install := runtime.CodexInstall{Binary: codex, Bun: bun, RoleEntry: roleEntry, Plugin: pluginDir}
	if err := install.Validate(); err != nil {
		t.Fatal(err)
	}
	selection, err := runtime.ResolveCodexModel(model.URL+"/v1", "fixture-model")
	if err != nil {
		t.Fatal(err)
	}
	spec := runtime.SpawnSpec{Generation: 1}
	home, err := runtime.CodexHome(filepath.Join(root, "codex"), spec)
	if err != nil {
		t.Fatal(err)
	}
	boot := write("private/boot-1", "fixture-boot-1\n", 0o600)

	keysDir := filepath.Join(root, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "projected"), []byte("guard-projected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legion := legionCopy(t)
	launch := write("launch-bridge", fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\"\n", strings.ReplaceAll(legion, "'", "'\"'\"'")), 0o700)

	argv := install.Argv(launch, model.URL+"/v1", selection, prompt, gateway)

	worker := exec.CommandContext(ctx, argv[0], argv[1:]...)
	worker.Dir = workspace
	workerPath := os.Getenv("PATH")
	if workerPath == "" {
		workerPath = "/usr/bin:/bin"
	}
	worker.Env = append([]string{
		"HOME=" + root, "PATH=" + workerPath, "TMPDIR=" + filepath.Join(root, "tmp"),
		testMainEnv + "=1", "LEGION_BOOT_TOKEN_FILE=" + boot,
		"LEGION_ROLE=implementer", "LEGION_ISSUE=GUARD-1", "LEGION_GENERATION=1", "LEGION_WORKSPACE=" + workspace,
		"LEGION_DAEMON_URL=" + listener, "AGENT_SECRETS_URL=" + listener,
		"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_KEY_DIR=" + keysDir,
		"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + filepath.Join(keysDir, "projected"),
		"DISPATCH_TOKEN_BROKER=1", "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"ENVOY_URL=" + listener, "ENVOY_NATS_URL=nats://127.0.0.1:1",
		"XDG_RUNTIME_DIR=" + root,
	}, install.Environment(home, prompt, spec)...)

	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}

	rig := startCodexFixtureWorker(t, ctx, worker)
	marker := readNativeBridgeMarker(t, filepath.Join(home, "thread-1.json"))
	sessionID := marker["threadId"]
	t.Logf("session_id=%s", sessionID)

	rig.start("tools", "tv-tools generation 1")
	rig.end("tools", "completed")

	var pluginData string
	for tries := 0; tries < 30; tries++ {
		candidate := filepath.Join(home, "plugins", "data")
		entries, err := os.ReadDir(candidate)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() && strings.Contains(e.Name(), "codex-envoy") {
					pluginData = filepath.Join(candidate, e.Name())
					break
				}
			}
		}
		if pluginData != "" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if pluginData == "" {
		t.Fatal("PLUGIN_DATA directory not found under CODEX_HOME")
	}

	inboxDir := filepath.Join(pluginData, "codex-inbox", sessionID)
	waitingDir := filepath.Join(inboxDir, "waiting")
	takenDir := filepath.Join(inboxDir, "taken")

	go func() {
		select {
		case <-childToolStarted:
		case <-ctx.Done():
			return
		}
		time.Sleep(200 * time.Millisecond)

		if err := os.MkdirAll(waitingDir, 0o700); err != nil {
			t.Errorf("mkdir waiting: %v", err)
			close(messageInjected)
			return
		}
		item := map[string]string{"content": payload, "eventId": "guard-canary-" + randomHex(4)}
		data, _ := json.Marshal(item)
		name := inboxItemName()
		tmpFile := filepath.Join(inboxDir, "."+name+".tmp")
		if err := os.WriteFile(tmpFile, data, 0o600); err != nil {
			t.Errorf("write canary tmp: %v", err)
			close(messageInjected)
			return
		}
		if err := os.Rename(tmpFile, filepath.Join(waitingDir, name)); err != nil {
			t.Errorf("rename canary: %v", err)
			close(messageInjected)
			return
		}
		obs.mu.Lock()
		obs.injected = true
		obs.t2InjectionDone = time.Now()
		obs.mu.Unlock()
		t.Logf("canary injected at %s/%s", waitingDir, name)

		time.Sleep(500 * time.Millisecond)
		close(messageInjected)
	}()

	rig.start("spawn", "tv-spawn")
	rig.end("spawn", "completed")

	rig.start("postchild", "tv-postchild check inbox")
	rig.end("postchild", "completed")

	obs.mu.Lock()
	defer obs.mu.Unlock()

	var takenFiles int
	if entries, err := os.ReadDir(takenDir); err == nil {
		takenFiles = len(entries)
	}

	t1t2 := !obs.t1PreToolChild.IsZero() && !obs.t2InjectionDone.IsZero() && obs.t1PreToolChild.Before(obs.t2InjectionDone)
	t2t3 := !obs.t2InjectionDone.IsZero() && !obs.t3PostToolChild.IsZero() && obs.t2InjectionDone.Before(obs.t3PostToolChild)
	t3t4 := !obs.t3PostToolChild.IsZero() && !obs.t4RootPostChild.IsZero() && obs.t3PostToolChild.Before(obs.t4RootPostChild)

	failed := false
	check := func(cond bool, msg string) {
		if !cond {
			t.Error(msg)
			failed = true
		}
	}

	check(obs.injected, "canary file was not written to waiting/")
	check(obs.helperRequests >= 2, fmt.Sprintf("helperRequests=%d, want >= 2", obs.helperRequests))
	check(obs.rootPostToolReqs >= 1, fmt.Sprintf("rootPostToolReqs=%d, want >= 1", obs.rootPostToolReqs))
	check(t1t2, "T1 (pre-tool child) not before T2 (injection)")
	check(t2t3, "T2 (injection) not before T3 (post-tool child)")
	check(!obs.timedOut, "synchronization channel timed out")

	if expectHelperSees {
		check(obs.helperSawPayload, "helper did NOT see canary with guard removed -- guard is dead code")
		check(!obs.rootSawPayload || obs.helperSawPayload, "routing unchanged with guard removed")
	} else {
		check(obs.rootSawPayload, "root did NOT see the canary")
		check(!obs.helperSawPayload, "helper SAW the canary (wrong recipient)")
		check(obs.payloadSeenCount == 1, fmt.Sprintf("payloadSeenCount=%d, want 1", obs.payloadSeenCount))
		check(t3t4, "T3 (post-tool child) not before T4 (root postchild)")
		check(takenFiles >= 1, fmt.Sprintf("takenFiles=%d, want >= 1", takenFiles))
	}

	t.Logf("rootSaw=%t helperSaw=%t helperReqs=%d rootPostReqs=%d payloadCount=%d injected=%t timedOut=%t T1<T2=%t T2<T3=%t T3<T4=%t taken=%d",
		obs.rootSawPayload, obs.helperSawPayload, obs.helperRequests, obs.rootPostToolReqs, obs.payloadSeenCount,
		obs.injected, obs.timedOut, t1t2, t2t3, t3t4, takenFiles)

	_ = filepath.WalkDir(inboxDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(inboxDir, path)
		if !d.IsDir() {
			info, _ := d.Info()
			t.Logf("inbox: %s (%d bytes)", rel, info.Size())
		}
		return nil
	})

	if !failed {
		stopCodexFixtureWorker(t, rig)
	}
}

func TestGuardRouting(t *testing.T) {
	tarPath := locateBuiltTar(t)

	out := t.TempDir()
	currentPlugin := unpackBuiltPlugin(t, tarPath, filepath.Join(out, "current"))
	mutantPlugin, guardCount := createMutantPlugin(t, currentPlugin, out)
	if guardCount != 1 {
		t.Fatalf("agent_id guard count in codex-tool-hook.js: %d, want exactly 1", guardCount)
	}

	t.Run("WrongRecipient", func(t *testing.T) {
		testGuardRouting(t, mutantPlugin, true)
	})
	t.Run("CurrentHook", func(t *testing.T) {
		testGuardRouting(t, currentPlugin, false)
	})
}
