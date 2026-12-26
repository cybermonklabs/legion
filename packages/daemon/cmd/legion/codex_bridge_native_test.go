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
	t.Logf("native Codex: %s", bytes.TrimSpace(version))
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
	transcript, err := os.ReadFile(binding["transcriptPath"])
	if err != nil || !bytes.Contains(transcript, []byte("native-first")) || !bytes.Contains(transcript, []byte("native-model-answer")) {
		t.Fatalf("native transcript did not record the turn: bytes=%d err=%v", len(transcript), err)
	}

	fresh.start("rotation", "native-token-rotation")
	fresh.end("rotation", "completed")
	awaitNativeModel(t, ctx, rotations, "old token rejected")
	awaitNativeModel(t, ctx, rotations, "new token accepted")
	awaitNativeModel(t, ctx, requests, "native-token-rotation")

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
	if err := missing.wait(); err == nil {
		t.Fatal("the bridge started a fresh thread in place of a missing recorded thread")
	}
	if _, err := os.Stat(missingMarker); !os.IsNotExist(err) {
		t.Fatalf("the failed resume wrote a marker: %v", err)
	}
}

type nativeBridgeRig struct {
	t      *testing.T
	conn   net.Conn
	frames *json.Decoder
	done   chan error
	shim   bool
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
	if hello := r.read("type", "hello2"); hello["bootToken"] != boot {
		t.Fatalf("worker-shim hello did not carry the fixture boot token: %v", hello)
	}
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
		var diagnostic bytes.Buffer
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
		r.t.Fatal(err)
	}
}

func (r *nativeBridgeRig) next() map[string]any {
	r.t.Helper()
	var got map[string]any
	if err := r.frames.Decode(&got); err != nil {
		select {
		case ended := <-r.done:
			r.t.Fatalf("read native bridge output: %v (bridge returned %v)", err, ended)
		default:
			r.t.Fatalf("read native bridge output: %v", err)
		}
	}
	return got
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
	if got := r.read("id", "negotiate"); got["success"] != true {
		r.t.Fatalf("native bridge refused negotiation: %v", got)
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
