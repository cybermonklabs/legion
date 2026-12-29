//go:build codex_guard_routing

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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// TestMultiLeadDelivery verifies that two simultaneous Codex sessions with
// active helpers deliver ordinary Envoy inbox messages to the correct root
// only. Each lead runs the full current plugin (including SessionStart
// channel server) with its own synthetic model server, isolated session
// identity and inbox. A barrier forces both leads' children to reach their
// first model request at the same time, proving actual overlap. Each lead's
// canary must arrive in that lead's root model input exactly once, must not
// appear in the other lead's model input (root or helper) and must not be
// silently lost.
func TestMultiLeadDelivery(t *testing.T) {
	tarPath := locateBuiltTar(t)
	codex, bun := codexFixturePrograms(t)
	listener := startGuardListener(t)

	payloadAlpha := "multi-lead-alpha-" + randomHex(6)
	payloadBeta := "multi-lead-beta-" + randomHex(6)

	// Overlap gate: the second child to arrive closes the gate, proving
	// that both leads' children are actively processing simultaneously.
	var overlapArrived atomic.Int32
	overlapGate := make(chan struct{})
	var overlapProved atomic.Bool

	type leadResult struct {
		rootDeliveries   int
		helperDeliveries int
		crossRoot        int
		crossHelper      int
		canaryTaken      bool
		canaryQueued     bool
	}
	var results [2]leadResult
	var resultMu sync.Mutex

	runLead := func(t *testing.T, idx int, name, myPayload, otherPayload string) {
		t.Helper()
		root, write := codexFixtureRoot(t)
		workspace := filepath.Join(root, "repo")
		write("repo/README.md", "fixture\n", 0o600)

		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()

		pluginDir := unpackBuiltPlugin(t, tarPath, filepath.Join(root, "plugin-tar"))
		// Full plugin: NO stripChannelServer. The channel server is active.

		dataProbe := filepath.Join(root, "plugin-data-probe")
		instrumentHooksForProbe(t, pluginDir, dataProbe)

		roleEntry := write("role.js", guardRoleFixture, 0o644)
		gateway := write("gateway/token", "fixture-gateway\n", 0o600)
		prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)

		var mu sync.Mutex
		childToolStarted := make(chan struct{}, 1)
		messageInjected := make(chan struct{})
		postChildPhase := false
		var helperSeq, rootSeq []int
		helperReqs := 0
		rootPostReqs := 0
		childFollowupOK := false
		postchildProbeOK := false
		crossHelper := 0
		crossRoot := 0

		countOf := func(body fixtureModelRequest, payload string) int {
			n := 0
			for _, input := range body.Input {
				n += strings.Count(string(input.Content), payload)
			}
			return n
		}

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
				mu.Lock()
				helperReqs++
				reqNum := helperReqs
				helperSeq = append(helperSeq, countOf(body, myPayload))
				crossHelper += countOf(body, otherPayload)
				mu.Unlock()

				if reqNum == 1 {
					select {
					case childToolStarted <- struct{}{}:
					default:
					}
					// Overlap barrier: wait for both leads' children.
					if overlapArrived.Add(1) == 2 {
						overlapProved.Store(true)
						close(overlapGate)
					}
					select {
					case <-overlapGate:
					case <-ctx.Done():
						t.Errorf("overlap gate timed out")
						http.Error(w, "timeout", 500)
						return
					}
					select {
					case <-messageInjected:
					case <-ctx.Done():
						t.Errorf("injection timed out")
						http.Error(w, "timeout", 500)
						return
					}
					item = codexFixtureCall(body, "child_send", "exec_command", "exec_command",
						map[string]any{"cmd": "echo " + childProbeToken, "workdir": workspace})
					if item == nil {
						t.Errorf("%s: child: no callable tool", name)
						item = fixtureAssistant(fixtureChildAnswer)
					}
				} else {
					out := body.output("child_send")
					mu.Lock()
					childFollowupOK = strings.Contains(out, childProbeToken)
					mu.Unlock()
					item = fixtureAssistant(fixtureChildAnswer)
				}

			case func() bool { mu.Lock(); defer mu.Unlock(); return postChildPhase }() || strings.Contains(latest, "tv-postchild"):
				mu.Lock()
				postChildPhase = true
				rootPostReqs++
				rootSeq = append(rootSeq, countOf(body, myPayload))
				crossRoot += countOf(body, otherPayload)
				mu.Unlock()

				out := body.output("postchild_probe")
				if out != "" {
					mu.Lock()
					postchildProbeOK = strings.Contains(out, postchildProbeToken)
					mu.Unlock()
					item = fixtureAssistant("done")
				} else {
					item = codexFixtureCall(body, "postchild_probe", "exec_command", "exec_command",
						map[string]any{"cmd": "echo " + postchildProbeToken, "workdir": workspace})
					if item == nil {
						t.Errorf("%s: postchild: no callable tool", name)
						item = fixtureAssistant("done")
					}
				}

			case strings.Contains(latest, "tv-spawn"):
				mu.Lock()
				rootSeq = append(rootSeq, countOf(body, myPayload))
				crossRoot += countOf(body, otherPayload)
				mu.Unlock()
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

			case strings.Contains(latest, "tv-warmup"):
				item = fixtureAssistant("ready")

			case strings.Contains(latest, "tv-tools"):
				out := body.output("root_probe")
				if out != "" {
					item = fixtureAssistant("tools ready")
				} else {
					item = codexFixtureCall(body, "root_probe", "exec_command", "exec_command",
						map[string]any{"cmd": "echo " + rootProbeToken, "workdir": workspace})
					if item == nil {
						t.Errorf("%s: tools: no callable tool", name)
					}
				}

			default:
				item = fixtureAssistant("ok")
			}
			if item == nil {
				t.Errorf("%s: no tool among: %s", name, body.toolNames())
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
		launch := write("launch-bridge", fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\"\n", strings.ReplaceAll(legion, "'", `'"'"'`)), 0o700)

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
			"LEGION_ROLE=implementer", "LEGION_ISSUE=" + strings.ToUpper(name) + "-1",
			"LEGION_GENERATION=1", "LEGION_WORKSPACE=" + workspace,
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
		defer func() { stopCodexFixtureWorker(t, rig) }()

		marker := readNativeBridgeMarker(t, filepath.Join(home, "thread-1.json"))
		sessionID := marker["threadId"]

		roleBinding, _ := json.Marshal(map[string]string{
			"threadId":   sessionID,
			"claimToken": "guard-fixture-" + randomHex(8),
		})
		if err := os.WriteFile(filepath.Join(home, "thread-1.json.role"), roleBinding, 0o600); err != nil {
			t.Fatalf("write role binding: %v", err)
		}

		writeDiagScript(t, dataProbe, sessionID, myPayload)

		rig.start("warmup", "tv-warmup")
		rig.end("warmup", "completed")

		rig.start("tools", "tv-tools generation 1")
		rig.end("tools", "completed")

		var pluginData string
		for tries := 0; tries < 30; tries++ {
			data, err := os.ReadFile(dataProbe)
			if err == nil {
				pluginData = strings.TrimSpace(string(data))
				if pluginData != "" {
					break
				}
				t.Fatal("PostToolUse ran but PLUGIN_DATA was empty")
			}
			if !os.IsNotExist(err) {
				t.Fatalf("probe: %v", err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		if pluginData == "" {
			t.Fatal("PostToolUse did not write probe file")
		}

		inboxDir := filepath.Join(pluginData, "codex-inbox", sessionID)
		waitingDir := filepath.Join(inboxDir, "waiting")
		takenDir := filepath.Join(inboxDir, "taken")
		queuedDir := filepath.Join(inboxDir, "queued")

		var canaryName string
		go func() {
			select {
			case <-childToolStarted:
			case <-ctx.Done():
				close(messageInjected)
				return
			}
			if err := os.MkdirAll(waitingDir, 0o700); err != nil {
				t.Errorf("%s: mkdir waiting: %v", name, err)
				close(messageInjected)
				return
			}
			item := map[string]string{"content": myPayload, "eventId": name + "-canary-" + randomHex(4)}
			data, _ := json.Marshal(item)
			mu.Lock()
			canaryName = inboxItemName()
			mu.Unlock()
			tmpFile := filepath.Join(inboxDir, "."+canaryName+".tmp")
			if err := os.WriteFile(tmpFile, data, 0o600); err != nil {
				t.Errorf("%s: write canary: %v", name, err)
				close(messageInjected)
				return
			}
			if err := os.Rename(tmpFile, filepath.Join(waitingDir, canaryName)); err != nil {
				t.Errorf("%s: rename canary: %v", name, err)
				close(messageInjected)
				return
			}
			if err := os.WriteFile(dataProbe+".canary", []byte(canaryName), 0o600); err != nil {
				t.Errorf("%s: write canary name: %v", name, err)
			}
			t.Logf("%s: canary injected: bytes=%d", name, len(data))
			close(messageInjected)
		}()

		rig.start("spawn", "tv-spawn")
		rig.end("spawn", "completed")

		rig.start("postchild", "tv-postchild check inbox")
		rig.end("postchild", "completed")

		mu.Lock()
		gotCanaryName := canaryName
		gotHelperSeq := append([]int(nil), helperSeq...)
		gotRootSeq := append([]int(nil), rootSeq...)
		gotHelperReqs := helperReqs
		gotRootPostReqs := rootPostReqs
		gotChildFollowup := childFollowupOK
		gotPostchildProbe := postchildProbeOK
		gotCrossHelper := crossHelper
		gotCrossRoot := crossRoot
		mu.Unlock()

		rootDeliveries, rootReason := validateDelivery(gotRootSeq)
		helperDeliveries, helperReason := validateDelivery(gotHelperSeq)

		canaryTaken, canaryQueued := false, false
		if entries, err := os.ReadDir(takenDir); err == nil {
			for _, e := range entries {
				if e.Name() == gotCanaryName {
					canaryTaken = true
				}
			}
		}
		if entries, err := os.ReadDir(queuedDir); err == nil {
			for _, e := range entries {
				if e.Name() == gotCanaryName {
					canaryQueued = true
				}
			}
		}

		t.Logf("%s: rootSeq=%v helperSeq=%v rootDel=%d helperDel=%d taken=%t queued=%t helperReqs=%d rootPostReqs=%d childFollowup=%t postchildProbe=%t crossRoot=%d crossHelper=%d",
			name, gotRootSeq, gotHelperSeq, rootDeliveries, helperDeliveries,
			canaryTaken, canaryQueued, gotHelperReqs, gotRootPostReqs,
			gotChildFollowup, gotPostchildProbe, gotCrossRoot, gotCrossHelper)

		// One effective delivery to root.
		if rootDeliveries != 1 {
			t.Errorf("%s: rootDeliveries=%d, want 1 (seq=%v reason=%s)", name, rootDeliveries, gotRootSeq, rootReason)
		}
		if rootReason != "" {
			t.Errorf("%s: root delivery invalid (seq=%v reason=%s)", name, gotRootSeq, rootReason)
		}
		// No delivery to helper.
		if helperDeliveries != 0 {
			t.Errorf("%s: helperDeliveries=%d, want 0 (seq=%v reason=%s)", name, helperDeliveries, gotHelperSeq, helperReason)
		}
		// No silent loss: canary taken by hook or queued by server.
		if !canaryTaken && !canaryQueued {
			t.Errorf("%s: canary not in taken/ or queued/ (silent loss)", name)
		}
		// No cross-parent receipt.
		if gotCrossRoot > 0 {
			t.Errorf("%s: other lead's payload appeared in root input %d times", name, gotCrossRoot)
		}
		// No cross-helper receipt.
		if gotCrossHelper > 0 {
			t.Errorf("%s: other lead's payload appeared in helper input %d times", name, gotCrossHelper)
		}
		if gotHelperReqs < 2 {
			t.Errorf("%s: helperRequests=%d, want >= 2", name, gotHelperReqs)
		}
		if gotRootPostReqs < 2 {
			t.Errorf("%s: rootPostToolReqs=%d, want >= 2", name, gotRootPostReqs)
		}
		if !gotChildFollowup {
			t.Errorf("%s: child tool output did not contain probe token", name)
		}
		if !gotPostchildProbe {
			t.Errorf("%s: postchild tool output did not contain probe token", name)
		}

		resultMu.Lock()
		results[idx] = leadResult{
			rootDeliveries:   rootDeliveries,
			helperDeliveries: helperDeliveries,
			crossRoot:        gotCrossRoot,
			crossHelper:      gotCrossHelper,
			canaryTaken:      canaryTaken,
			canaryQueued:     canaryQueued,
		}
		resultMu.Unlock()
	}

	t.Run("overlap", func(t *testing.T) {
		t.Run("alpha", func(t *testing.T) {
			t.Parallel()
			runLead(t, 0, "alpha", payloadAlpha, payloadBeta)
		})
		t.Run("beta", func(t *testing.T) {
			t.Parallel()
			runLead(t, 1, "beta", payloadBeta, payloadAlpha)
		})
	})

	if !overlapProved.Load() {
		t.Error("no actual overlap between leads")
	}
	t.Logf("alpha: rootDel=%d helperDel=%d crossRoot=%d crossHelper=%d taken=%t queued=%t",
		results[0].rootDeliveries, results[0].helperDeliveries,
		results[0].crossRoot, results[0].crossHelper,
		results[0].canaryTaken, results[0].canaryQueued)
	t.Logf("beta: rootDel=%d helperDel=%d crossRoot=%d crossHelper=%d taken=%t queued=%t",
		results[1].rootDeliveries, results[1].helperDeliveries,
		results[1].crossRoot, results[1].crossHelper,
		results[1].canaryTaken, results[1].canaryQueued)
}
