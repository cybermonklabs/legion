package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func TestCodexBridgePinnedNative(t *testing.T) {
	binary := os.Getenv("LEGION_TEST_CODEX")
	if binary == "" {
		t.Skip("set LEGION_TEST_CODEX to the native Codex binary from .codex-pin")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	version, err := exec.CommandContext(ctx, binary, "--version").Output()
	if err != nil {
		t.Fatalf("read native Codex version: %v", err)
	}
	if got := string(bytes.TrimSpace(version)); got != "codex-cli 0.171.0" {
		t.Fatalf("the fixture requires the pinned Codex 0.171.0 executable, got %q", got)
	}
	root := t.TempDir()
	t.Chdir(root)
	home := filepath.Join(root, "codex-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	token, nextToken := filepath.Join(root, "gateway-token"), filepath.Join(root, "next-gateway-token")
	for path, value := range map[string]string{token: fixtureInitialKey, nextToken: fixtureRotatedKey} {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rotations := make(chan string, 4)
	delegation := make(chan string, 4)
	releaseParent := make(chan struct{})
	modelName := os.Getenv("LEGION_TEST_CODEX_MODEL")
	if modelName == "" {
		modelName = "gpt-5.5"
	}
	requests := make(chan string, 32)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" {
			http.NotFound(w, req)
			return
		}
		var body fixtureModelRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, "invalid model request", 400)
			return
		}
		if body.Model != modelName {
			noteFixture(req.Context(), delegation, "Codex used a different model from the configured gateway route")
			http.Error(w, "unexpected model", http.StatusBadRequest)
			return
		}
		var latest string
		for _, item := range body.Input {
			if item.Role == "user" {
				latest = string(item.Content)
			}
		}
		if !fixtureModelAuth(w, req, latest, token, nextToken, rotations) || fixtureDelegation(ctx, w, latest, body, delegation, releaseParent) {
			return
		}
		select {
		case requests <- latest:
		case <-ctx.Done():
			return
		}
		switch {
		case strings.Contains(latest, "native-hold"):
			select {
			case <-req.Context().Done():
			case <-ctx.Done():
			}
		case strings.Contains(latest, "native-provider-failure"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"scripted provider error","type":"invalid_request_error"}}`)
		default:
			fixtureSSE(w, fixtureAssistant("native-model-answer"))
		}
	}))
	defer model.Close()
	defer cancel()
	config := fmt.Sprintf(`model = %q
model_provider = "fixture"
approval_policy = "never"
sandbox_mode = "read-only"
[features]
code_mode = true
shell_snapshot = false
[features.multi_agent_v2]
enabled = true
wait_agent_enabled = true
non_code_mode_only = false
[model_providers.fixture]
name = "fixture"
base_url = %q
wire_api = "responses"
requires_openai_auth = false
request_max_retries = 0
stream_max_retries = 0
[model_providers.fixture.auth]
command = "/bin/cat"
args = [%q]
refresh_interval_ms = 300000
`, modelName, model.URL+"/v1", token)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "thread.json")
	meta := filepath.Join(root, "native-process")
	wrapper := filepath.Join(root, "codex")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n%s\\n' \"$$\" \"$LEGION_CODEX_QUEUE_REMOTE\" > \"$LEGION_TEST_CODEX_PROCESS\"\nexec \"$LEGION_TEST_CODEX_BINARY\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	t.Setenv("HOME", root)
	t.Setenv("LEGION_CODEX_THREAD_FILE", marker)
	t.Setenv("LEGION_CODEX_RESUME_MARKER", "")
	t.Setenv("LEGION_CODEX_RESUME_THREAD_ID", "")
	t.Setenv("LEGION_CODEX_RESUME_TRANSCRIPT", "")
	t.Setenv("LEGION_CODEX_MARKETPLACE", "")
	t.Setenv("LEGION_CODEX_ROLE_ENTRY", "")
	t.Setenv("LEGION_ROLE", "")
	t.Setenv("LEGION_WORKSPACE", "")
	t.Setenv("LEGION_TEST_CODEX_BINARY", binary)
	t.Setenv("LEGION_TEST_CODEX_PROCESS", meta)
	t.Run("recover after bridge process loss", func(t *testing.T) {
		testPinnedNativeBridgeRecovery(t, ctx, wrapper, config)
	})
	t.Run("retry after SIGKILL before the first rollout write", func(t *testing.T) {
		testPinnedNativeFirstRolloutCrash(t, ctx, wrapper, config, requests)
	})
	fresh := startNativeWorkerShim(t, ctx, wrapper)
	fresh.negotiate()
	binding := readNativeBridgeMarker(t, marker)
	if info, err := os.Stat(binding["transcriptPath"]); err != nil || info.Size() == 0 {
		t.Fatalf("native transcript was not persisted before worker readiness: %v, %v", info, err)
	}
	pid, remote := readNativeBridgeProcess(t, meta)
	fresh.start("first", "native-first")
	fresh.end("first", "completed")
	awaitNativeModel(t, ctx, requests, "native-first")
	fresh.send(map[string]string{"type": "model_totals", "id": "first-totals"})
	if got := fresh.read("id", "first-totals"); got["type"] != "model_totals_result" || got["ok"] != false ||
		got["totals"] != nil || !strings.Contains(fmt.Sprint(got["error"]), "Codex") {
		t.Fatalf("one completed native Responses request yielded accounting %v, want a Codex refusal without counts", got)
	}
	if fresh.modelTotals {
		t.Fatal("the pinned Codex worker advertised model totals")
	}
	if totals, _ := fresh.finalAccounting["totals"].(map[string]any); totals["unavailable"] != true || totals["read"] != float64(0) || totals["counts"] != nil {
		t.Fatalf("the pinned Codex worker started with accounting %v, want unavailable before any prompts", fresh.finalAccounting)
	}
	t.Log("the pinned worker completed one Responses request to the fixture gateway and reported model totals unavailable")
	transcript, err := os.ReadFile(binding["transcriptPath"])
	if err != nil || !bytes.Contains(transcript, []byte("native-first")) || !bytes.Contains(transcript, []byte("native-model-answer")) {
		t.Fatalf("native transcript did not record the turn: bytes=%d err=%v", len(transcript), err)
	}

	fresh.start("rotation", "native-token-rotation")
	fresh.end("rotation", "completed")
	awaitNativeModel(t, ctx, rotations, "old token rejected")
	awaitNativeModel(t, ctx, rotations, "new token accepted")
	awaitNativeModel(t, ctx, requests, "native-token-rotation")

	beforeTools := fresh.completedTools
	fresh.start("delegation", "native-delegate-parent: spawn a child and wait for its answer")
	awaitNativeModel(t, ctx, delegation, "child reached the gateway")
	awaitNativeModel(t, ctx, delegation, "parent received the child answer")
	fresh.send(map[string]string{"type": "get_state", "id": "parent-still-running"})
	frame := fresh.read("id", "parent-still-running")
	if state, _ := frame["data"].(map[string]any); state["isStreaming"] != true {
		t.Fatalf("the child result made the parent look idle: %v", frame)
	}
	close(releaseParent)
	fresh.end("delegation", "completed")
	if fresh.completedTools == beforeTools {
		t.Fatal("the real parent delegation produced no paired tool activity on the worker stream")
	}
	fresh.send(map[string]string{"type": "get_state", "id": "only-parent-finished"})
	fresh.read("id", "only-parent-finished")

	badQueue := exec.CommandContext(ctx, binary, "queue", "--remote", remote, "--thread", "01a16d62-8b29-72ab-88b3-77a7bc9478d3", "--message=native-foreign")
	if output, err := badQueue.CombinedOutput(); err == nil {
		t.Fatalf("the native queue accepted a foreign thread: %s", output)
	}
	queued := exec.CommandContext(ctx, binary, "queue", "--remote", remote, "--thread", binding["threadId"], "--message=native-queued")
	if output, err := queued.CombinedOutput(); err != nil {
		t.Fatalf("queue into the live native thread: %v: %s", err, output)
	}
	if got := fresh.read("type", "agent_start"); got["deliveryId"] != nil {
		t.Fatalf("direct native queue borrowed a daemon delivery ID: %v", got)
	}
	fresh.read("type", "agent_end")
	fresh.send(map[string]string{"type": "get_state", "id": "idle-after-queue"})
	fresh.read("id", "idle-after-queue")
	awaitNativeModel(t, ctx, requests, "native-queued")

	fresh.start("interrupted", "native-hold-interrupt")
	awaitNativeModel(t, ctx, requests, "native-hold-interrupt")
	fresh.send(map[string]string{"type": "prompt", "id": "busy", "deliveryId": "busy", "message": "native-busy-not-run"})
	if got := fresh.read("id", "busy"); got["success"] != false || got["code"] != "session_busy" {
		t.Fatalf("overlapping prompt was accepted: %v", got)
	}
	fresh.send(map[string]string{"type": "abort", "id": "abort"})
	seen := false
	for range 3 {
		frame := fresh.next()
		switch frame["type"] {
		case "response":
			if frame["id"] != "abort" || frame["success"] != true {
				t.Fatalf("native interrupt was refused: %v", frame)
			}
		case "agent_end":
			seen = true
		case "prompt_result":
			if !seen || frame["id"] != "interrupted" || frame["status"] != "aborted" {
				t.Fatalf("interrupt terminal frame: %v", frame)
			}
		default:
			t.Fatalf("unexpected interrupt frame: %v", frame)
		}
	}
	fresh.start("provider", "native-provider-failure")
	awaitNativeModel(t, ctx, requests, "native-provider-failure")
	if result := fresh.end("provider", "error"); result["error"] == nil {
		t.Fatalf("the provider refusal did not reach the worker stream: %v", result)
	}
	fresh.stop()

	resumeMarker := filepath.Join(home, "resumed-thread.json")
	t.Setenv("LEGION_CODEX_THREAD_FILE", resumeMarker)
	t.Setenv("LEGION_CODEX_RESUME_MARKER", marker)
	t.Setenv("LEGION_CODEX_RESUME_THREAD_ID", binding["threadId"])
	t.Setenv("LEGION_CODEX_RESUME_TRANSCRIPT", binding["transcriptPath"])
	resume := startNativeBridge(t, ctx, wrapper)
	resume.negotiate()
	resumed := readNativeBridgeMarker(t, resumeMarker)
	if resumed["threadId"] != binding["threadId"] || resumed["transcriptPath"] != binding["transcriptPath"] {
		t.Fatalf("resume changed the marker: before=%v after=%v", binding, resumed)
	}
	resume.start("resumed", "native-resumed")
	resume.end("resumed", "completed")
	awaitNativeModel(t, ctx, requests, "native-resumed")

	resume.start("lost", "native-hold-loss")
	awaitNativeModel(t, ctx, requests, "native-hold-loss")
	resumedPID, _ := readNativeBridgeProcess(t, meta)
	if resumedPID == pid {
		t.Fatal("the resumed fixture did not start a new native process")
	}
	child, err := os.FindProcess(resumedPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Kill(); err != nil {
		t.Fatalf("kill the test fixture's native app server: %v", err)
	}
	if err := resume.wait(); err == nil {
		t.Fatal("the bridge returned success after losing the native app server")
	}
	var terminal map[string]any
	if err := resume.frames.Decode(&terminal); !errors.Is(err, io.EOF) {
		t.Fatalf("the bridge emitted a terminal frame after native loss: %v, %v", terminal, err)
	}

	missingMarker := filepath.Join(home, "must-not-be-replaced.json")
	t.Setenv("LEGION_CODEX_THREAD_FILE", missingMarker)
	t.Setenv("LEGION_CODEX_RESUME_THREAD_ID", "01a16d62-8b29-72ab-88b3-77a7bc9478d3")
	t.Setenv("LEGION_CODEX_RESUME_MARKER", filepath.Join(home, "absent-origin.json"))
	missing := startNativeBridge(t, ctx, wrapper)
	select {
	case err := <-missing.done:
		if err == nil || ctx.Err() != nil {
			t.Fatalf("the bridge did not refuse a missing recorded thread: %v, %v", err, ctx.Err())
		}
	case <-ctx.Done():
		t.Fatalf("the bridge did not refuse a missing recorded thread: %v", ctx.Err())
	}
	if _, err := os.Stat(missingMarker); !os.IsNotExist(err) {
		t.Fatalf("the failed resume wrote a marker: %v", err)
	}
}

func testPinnedNativeBridgeRecovery(t *testing.T, ctx context.Context, wrapper, config string) {
	t.Helper()
	claimHome := t.TempDir()
	home := filepath.Join(claimHome, "7")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(home, "thread-7.json")
	nativeProcess := filepath.Join(claimHome, "native-process")
	t.Setenv("CODEX_HOME", home)
	t.Setenv("LEGION_CODEX_FRESH_GENERATION", "7")
	t.Setenv("LEGION_CODEX_THREAD_FILE", origin)
	t.Setenv("LEGION_TEST_CODEX_PROCESS", nativeProcess)

	legion := legionCopy(t)
	bridge := exec.CommandContext(ctx, legion, "codex-bridge", "--", wrapper, "app-server", "--disable", "plugins", "--disable", "hooks")
	bridge.Env = append(append(os.Environ(), legionCopyEnviron()...), testMainEnv+"=1")
	stdin, err := bridge.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := bridge.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var diagnostic bytes.Buffer
	bridge.Stderr = &diagnostic
	if err := bridge.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = bridge.Process.Kill()
			_ = bridge.Wait()
		}
	})
	if err := json.NewEncoder(stdin).Encode(map[string]any{"type": "negotiate_protocol", "id": "ready", "protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.NewDecoder(stdout).Decode(&reply); err != nil || reply["id"] != "ready" || reply["success"] != true {
		_ = bridge.Process.Kill()
		_ = bridge.Wait()
		waited = true
		t.Fatalf("the native bridge did not reach negotiation: %v (%v), %s", reply, err, &diagnostic)
	}
	id, _ := readNativeBridgeProcess(t, nativeProcess)
	native, err := os.FindProcess(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = native.Kill() })
	binding := readNativeBridgeMarker(t, origin)
	if err := os.Remove(origin); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Wait(); err == nil {
		t.Fatal("the killed bridge unexpectedly exited successfully")
	}
	waited = true

	contender, err := os.OpenFile(filepath.Join(claimHome, ".native-launch.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer contender.Close()
	if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("Codex 0.171.0 lost the claim lock when only its bridge exited: flock returned %v", err)
	}
	t.Run("explicit fresh waits for the native listener", func(t *testing.T) {
		freshHome := filepath.Join(claimHome, "9")
		if err := os.Mkdir(freshHome, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", freshHome)
		t.Setenv("LEGION_CODEX_THREAD_FILE", filepath.Join(freshHome, "thread-9.json"))
		t.Setenv("LEGION_CODEX_FRESH_GENERATION", "9")
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		competing := exec.CommandContext(bounded, legion, "codex-bridge", "--", wrapper, "app-server", "--disable", "plugins", "--disable", "hooks")
		competing.Env = append(append(os.Environ(), legionCopyEnviron()...), testMainEnv+"=1")
		out, err := competing.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "another native Codex process still holds this claim") {
			t.Fatalf("explicit fresh while the prior listener lives = %v, %s", err, out)
		}
		if got, _ := readNativeBridgeProcess(t, nativeProcess); got != id {
			t.Fatalf("the refused fresh session launched a second native process (%d)", got)
		}
	})
	if err := native.Signal(os.Interrupt); err != nil {
		t.Fatalf("shut down the old native listener: %v", err)
	}
	awaitNativeClaimUnlock(t, ctx, contender)

	recoveredMarker := filepath.Join(home, "thread-8.json")
	t.Setenv("LEGION_CODEX_THREAD_FILE", recoveredMarker)
	recovered := startNativeBridge(t, ctx, wrapper)
	recovered.negotiate()
	for _, path := range []string{origin, recoveredMarker} {
		got := readNativeBridgeMarker(t, path)
		if got["threadId"] != binding["threadId"] || got["transcriptPath"] != binding["transcriptPath"] {
			t.Fatalf("the recovered marker changed the native binding: before=%v after=%v", binding, got)
		}
	}
	recovered.stop()
	stopped, _ := readNativeBridgeProcess(t, nativeProcess)
	if err := syscall.Kill(stopped, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the stopped bridge left its native Codex process %d behind: %v", stopped, err)
	}
	awaitNativeClaimUnlock(t, ctx, contender)
	t.Setenv("LEGION_CODEX_THREAD_FILE", filepath.Join(home, "thread-9.json"))
	t.Setenv("LEGION_CODEX_RESUME_MARKER", origin)
	t.Setenv("LEGION_CODEX_RESUME_THREAD_ID", binding["threadId"])
	t.Setenv("LEGION_CODEX_RESUME_TRANSCRIPT", binding["transcriptPath"])
	ordinary := startNativeBridge(t, ctx, wrapper)
	ordinary.negotiate()
	ordinary.stop()
}

func testPinnedNativeFirstRolloutCrash(t *testing.T, ctx context.Context, wrapper, config string, requests <-chan string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	claimHome := t.TempDir()
	home := filepath.Join(claimHome, "7")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if output, err := exec.CommandContext(ctx, git, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize the native rollout's working repository: %v: %s", err, output)
	}
	const pauseWriter = `#!/bin/sh
if [ -n "$LEGION_TEST_CODEX_EMPTY_ROLLOUT" ] && [ -f "$CODEX_HOME/thread-opening.json" ]; then
    for rollout in "$CODEX_HOME"/sessions/*/*/*/rollout-*.jsonl; do
        if [ -f "$rollout" ] && [ ! -s "$rollout" ]; then
            IFS= read -r pid < "$LEGION_TEST_CODEX_PROCESS"
            kill -STOP "$pid" || exit 1
            printf '%s\n' "$rollout" > "$LEGION_TEST_CODEX_EMPTY_ROLLOUT"
            ticks=0
            while [ "$ticks" -lt 6000 ] && kill -0 "$pid" 2>/dev/null; do sleep 0.01; ticks=$((ticks+1)); done
            exit 1
        fi
    done
fi
exec "$LEGION_TEST_CODEX_REAL_GIT" "$@"
`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(pauseWriter), 0o700); err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(home, "thread-7.json")
	nativeProcess := filepath.Join(claimHome, "native-process")
	stoppedAt := filepath.Join(claimHome, "native-stopped-at")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LEGION_TEST_CODEX_REAL_GIT", git)
	t.Setenv("LEGION_TEST_CODEX_EMPTY_ROLLOUT", stoppedAt)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("LEGION_CODEX_FRESH_GENERATION", "7")
	t.Setenv("LEGION_CODEX_THREAD_FILE", origin)
	t.Setenv("LEGION_TEST_CODEX_PROCESS", nativeProcess)

	first := startNativeBridge(t, ctx, wrapper)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var rollout string
	for rollout == "" {
		select {
		case err := <-first.done:
			t.Fatalf("native bridge exited before the first rollout write could be interrupted: %v", err)
		case <-ctx.Done():
			t.Fatal("the native writer never reached the empty rollout")
		case <-tick.C:
			binding, err := os.ReadFile(stoppedAt)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			rollout = strings.TrimSpace(string(binding))
		}
	}
	pid, _ := readNativeBridgeProcess(t, nativeProcess)
	native, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	started := readNativeBridgeMarker(t, filepath.Join(home, "thread-opening.json"))
	old, err := os.Stat(rollout)
	if err != nil || old.Size() != 0 || started["transcriptPath"] != rollout {
		t.Fatalf("the stopped writer did not leave the empty rollout named in its opening marker: %v, %v", old, err)
	}
	if _, err := os.Lstat(origin); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worker persisted a registration marker before its first rollout record: %v", err)
	}
	contender, err := os.OpenFile(filepath.Join(claimHome, ".native-launch.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer contender.Close()
	if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("the stopped writer did not hold the claim lock: %v", err)
	}
	if err := native.Kill(); err != nil {
		t.Fatalf("SIGKILL the stopped native writer: %v", err)
	}
	if err := first.wait(); err == nil {
		t.Fatal("the bridge succeeded after its native writer was killed")
	}
	t.Log("SIGKILL left an empty first rollout and an opening marker, with no registration marker")
	awaitNativeClaimUnlock(t, ctx, contender)

	t.Setenv("LEGION_TEST_CODEX_EMPTY_ROLLOUT", "")
	retryMarker := filepath.Join(home, "thread-8.json")
	t.Setenv("LEGION_CODEX_THREAD_FILE", retryMarker)
	retry := startNativeBridge(t, ctx, wrapper)
	retry.negotiate()
	replacement := readNativeBridgeMarker(t, retryMarker)
	if replacement["threadId"] == started["threadId"] || replacement["transcriptPath"] == rollout {
		t.Fatalf("the retry reused the unfinished opening: %v", replacement)
	}
	if original := readNativeBridgeMarker(t, origin); original["threadId"] != replacement["threadId"] {
		t.Fatalf("ordinary recovery retained the wrong original binding: %v", original)
	}
	saved, err := filepath.Glob(filepath.Join(home, ".interrupted-rollout-*", filepath.Base(rollout)))
	if err != nil || len(saved) != 1 {
		t.Fatalf("recovery did not save the interrupted rollout once: %v, %v", saved, err)
	}
	if info, err := os.Stat(saved[0]); err != nil || !os.SameFile(old, info) || info.Size() != 0 {
		t.Fatalf("archived rollout did not retain the original empty file: %v, %v", info, err)
	}
	retry.start("after-first-crash", "native-after-first-crash")
	retry.end("after-first-crash", "completed")
	awaitNativeModel(t, ctx, requests, "native-after-first-crash")
	retry.stop()
}

func awaitNativeClaimUnlock(t *testing.T, ctx context.Context, contender *os.File) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the stopped native listener kept its launch lock: %v; processes with the lock file open: %s", ctx.Err(), signalProcessesWithFileOpen(t, contender, 0))
		case <-ticker.C:
		}
	}
	if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
}

func signalProcessesWithFileOpen(t *testing.T, file *os.File, signal syscall.Signal) string {
	t.Helper()
	want, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	opened, err := filepath.Glob("/proc/[0-9]*/fd/*")
	if err != nil {
		t.Fatal(err)
	}
	var holders []string
	for _, path := range opened {
		process, _, _ := strings.Cut(strings.TrimPrefix(path, "/proc/"), "/")
		pid, err := strconv.Atoi(process)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || !os.SameFile(want, info) || pid == os.Getpid() {
			continue
		}
		command, _ := os.ReadFile("/proc/" + process + "/cmdline")
		status, _ := os.ReadFile("/proc/" + process + "/status")
		holders = append(holders, fmt.Sprintf("%s: %q, %.200q", path, bytes.ReplaceAll(command, []byte{0}, []byte{' '}), status))
		if err := syscall.Kill(pid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("signal %v to process %d: %v", signal, pid, err)
		}
	}
	if len(holders) == 0 {
		return fmt.Sprintf("none of %d readable descriptors", len(opened))
	}
	return strings.Join(holders, "; ")
}

type nativeBridgeRig struct {
	t               *testing.T
	conn            net.Conn
	frames          *json.Decoder
	done            chan error
	shim            bool
	modelTotals     bool
	finalAccounting map[string]any
	tools           map[string]string
	completedTools  int
}

func startNativeWorkerShim(t *testing.T, ctx context.Context, codex string) *nativeBridgeRig {
	t.Helper()
	socket := testtmp.Socket(t, "codex-shim")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		if err := listener.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	const boot = "fixture-boot-token"
	token := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(token, []byte(boot+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legion := legionCopy(t)
	process := exec.CommandContext(ctx, legion, "worker-shim", "--connect", "unix://"+socket, "--boot-token-file", token,
		"--", legion, "codex-bridge", "--", codex, "app-server", "--disable", "plugins", "--disable", "hooks")
	process.Env = append(append(os.Environ(), legionCopyEnviron()...), testMainEnv+"=1")
	var diagnostic bytes.Buffer
	process.Stdout, process.Stderr = &diagnostic, &diagnostic
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := process.Wait()
		if err != nil {
			err = fmt.Errorf("native worker shim: %w: %s", err, &diagnostic)
		}
		done <- err
	}()
	client, err := listener.AcceptUnix()
	if err != nil {
		select {
		case failed := <-done:
			t.Fatalf("worker-shim did not connect: %v (process %v)", err, failed)
		default:
			t.Fatalf("worker-shim did not connect: %v", err)
		}
	}
	t.Cleanup(func() { _ = client.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	r := &nativeBridgeRig{t: t, conn: client, frames: json.NewDecoder(client), done: done, shim: true}
	hello := r.read("type", "hello2")
	if hello["bootToken"] != boot {
		t.Fatalf("worker-shim hello did not carry the fixture boot token: %v", hello)
	}
	r.modelTotals, _ = hello["modelTotals"].(bool)
	r.send(map[string]string{"type": "hello_ack"})
	return r
}

func startNativeBridge(t *testing.T, ctx context.Context, wrapper string) *nativeBridgeRig {
	t.Helper()
	client, bridge := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = bridge.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	r := &nativeBridgeRig{t: t, conn: client, frames: json.NewDecoder(client), done: make(chan error, 1)}
	go func() {
		defer bridge.Close()
		var diagnostic syncBuffer
		cmd := newCodexBridgeCommand(bridge, &diagnostic)
		cmd.SetIn(bridge)
		cmd.SetArgs([]string{"--", wrapper, "app-server", "--disable", "plugins", "--disable", "hooks"})
		if err := cmd.ExecuteContext(ctx); err != nil {
			r.done <- fmt.Errorf("start native bridge: %w: %s", err, &diagnostic)
			return
		}
		r.done <- nil
	}()
	return r
}

func (r *nativeBridgeRig) send(frame any) {
	r.t.Helper()
	if err := json.NewEncoder(r.conn).Encode(frame); err != nil {
		if errors.Is(err, io.ErrClosedPipe) {
			r.t.Fatalf("write native bridge frame: %v (bridge returned %v)", err, r.wait())
		}
		r.t.Fatal(err)
	}
}

func (r *nativeBridgeRig) next() map[string]any {
	r.t.Helper()
	for {
		var got map[string]any
		if err := r.frames.Decode(&got); err != nil {
			select {
			case ended := <-r.done:
				r.t.Fatalf("read native bridge output: %v (bridge returned %v)", err, ended)
			default:
				r.t.Fatalf("read native bridge output: %v", err)
			}
		}
		switch got["type"] {
		case "tool_execution_start":
			id, _ := got["toolCallId"].(string)
			name, _ := got["toolName"].(string)
			if name == "" {
				r.t.Fatalf("native tool activity did not name the tool: %v", got)
			}
			if id != "" {
				if r.tools == nil {
					r.tools = make(map[string]string)
				}
				r.tools[id] = name
			}
			continue
		case "tool_execution_end":
			id, _ := got["toolCallId"].(string)
			if name, exists := r.tools[id]; !exists || got["toolName"] != name {
				r.t.Fatalf("native tool completion did not match a prior start: %v", got)
			}
			delete(r.tools, id)
			r.completedTools++
			continue
		default:
			return got
		}
	}
}

func (r *nativeBridgeRig) read(key, value string) map[string]any {
	r.t.Helper()
	got := r.next()
	if got[key] != value {
		r.t.Fatalf("native bridge frame = %v, want %s=%q", got, key, value)
	}
	return got
}

func (r *nativeBridgeRig) negotiate() {
	r.t.Helper()
	r.send(map[string]any{"type": "negotiate_protocol", "id": "negotiate", "protocolVersion": 2})
	reply := r.next()
	if reply["type"] == "model_totals_final" {
		r.finalAccounting = reply
		reply = r.next()
	}
	if reply["id"] != "negotiate" || reply["success"] != true {
		r.t.Fatalf("native bridge refused negotiation: %v", reply)
	}
}

func (r *nativeBridgeRig) start(id, text string) {
	r.t.Helper()
	r.send(map[string]string{"type": "prompt", "id": id, "deliveryId": "delivery-" + id, "message": text})
	if got := r.read("id", id); got["success"] != true {
		r.t.Fatalf("native bridge refused turn start: %v", got)
	}
	if got := r.read("type", "agent_start"); got["deliveryId"] != "delivery-"+id {
		r.t.Fatalf("native agent_start did not name the delivery: %v", got)
	}
}

func (r *nativeBridgeRig) end(id, status string) map[string]any {
	r.t.Helper()
	r.read("type", "agent_end")
	result := r.read("type", "prompt_result")
	if result["id"] != id || result["status"] != status || result["agentInvoked"] != true {
		r.t.Fatalf("native terminal result = %v, want invoked %s=%q", result, id, status)
	}
	return result
}

func (r *nativeBridgeRig) wait() error {
	r.t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(5 * time.Second):
		r.t.Fatal("native bridge did not exit")
		return nil
	}
}

func (r *nativeBridgeRig) stop() {
	r.t.Helper()
	r.send(map[string]string{"type": "shutdown"})
	if err := r.wait(); err != nil {
		var exited *exec.ExitError
		if r.shim && errors.As(err, &exited) && exited.ExitCode() == 143 {
			return
		}
		r.t.Fatalf("shut down native bridge: %v", err)
	}
}

func readNativeBridgeMarker(t *testing.T, path string) map[string]string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("native marker mode = %v, %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var marker map[string]string
	if err := json.Unmarshal(data, &marker); err != nil || marker["threadId"] == "" || !filepath.IsAbs(marker["transcriptPath"]) {
		t.Fatalf("native marker = %s, %v", data, err)
	}
	return marker
}

func readNativeBridgeProcess(t *testing.T, path string) (int, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, remote, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	n, err := strconv.Atoi(pid)
	if err != nil || n < 2 || !strings.HasPrefix(remote, "unix:///") {
		t.Fatalf("the wrapper captured no native PID or Unix socket: %q", data)
	}
	return n, remote
}

func awaitNativeModel(t *testing.T, ctx context.Context, requests <-chan string, want string) {
	t.Helper()
	select {
	case got := <-requests:
		if !strings.Contains(got, want) {
			t.Fatalf("model request = %s, want %q", got, want)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for native model request %q: %v", want, ctx.Err())
	}
}
