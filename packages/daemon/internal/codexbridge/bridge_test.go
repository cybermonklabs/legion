package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const rootThread = "01a16d62-8b29-72ab-88b3-77a7bc9478d2"

type bridgeRig struct {
	t                    *testing.T
	shim, native         net.Conn
	shimRead, nativeRead *json.Decoder
	done                 chan error
	marker, transcript   string
}

func bridgeFixture(t *testing.T, change func(*Config)) *bridgeRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &bridgeRig{t: t, done: make(chan error, 1), marker: filepath.Join(root, "thread.json"), transcript: filepath.Join(root, "sessions", "rollout-"+rootThread+".jsonl")}
	if err := os.WriteFile(r.transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: root, ThreadFile: r.marker, Env: []string{"CODEX_HOME=" + root}}
	if change != nil {
		change(&cfg)
	}
	var shimBridge, nativeBridge net.Conn
	r.shim, shimBridge = net.Pipe()
	r.native, nativeBridge = net.Pipe()
	for _, conn := range []net.Conn{r.shim, shimBridge, r.native, nativeBridge} {
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	r.shimRead, r.nativeRead = json.NewDecoder(r.shim), json.NewDecoder(r.native)
	go func() {
		defer shimBridge.Close()
		defer nativeBridge.Close()
		r.done <- serve(ctx, cfg, shimBridge, shimBridge, nativeBridge, nativeBridge)
	}()
	return r
}

func (r *bridgeRig) read(d *json.Decoder, key, want string) map[string]any {
	r.t.Helper()
	var message map[string]any
	if err := d.Decode(&message); err != nil {
		r.t.Fatalf("read %s=%s: %v", key, want, err)
	}
	if message[key] != want {
		r.t.Fatalf("message = %v, want %s=%q", message, key, want)
	}
	return message
}

func (r *bridgeRig) send(w io.Writer, text string) {
	r.t.Helper()
	if _, err := io.WriteString(w, text+"\n"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *bridgeRig) result(req map[string]any, result any) {
	r.t.Helper()
	if err := json.NewEncoder(r.native).Encode(map[string]any{"id": req["id"], "result": result}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *bridgeRig) initialize() {
	r.t.Helper()
	r.result(r.read(r.nativeRead, "method", "initialize"), map[string]string{"userAgent": "codex-test"})
	r.read(r.nativeRead, "method", "initialized")
}

func (r *bridgeRig) threadResult(req map[string]any, id string) {
	r.t.Helper()
	r.result(req, map[string]any{"thread": map[string]string{"id": id, "path": r.transcript}})
}

func (r *bridgeRig) start() {
	r.t.Helper()
	r.initialize()
	r.threadResult(r.read(r.nativeRead, "method", "thread/start"), rootThread)
	r.persist()
}

func (r *bridgeRig) persist() {
	r.t.Helper()
	req := r.read(r.nativeRead, "method", "thread/name/set")
	if params, _ := req["params"].(map[string]any); params["threadId"] != rootThread {
		r.t.Fatalf("Codex persistence request = %v, want the new root thread", req)
	}
	r.result(req, struct{}{})
}

func (r *bridgeRig) negotiate() {
	r.t.Helper()
	r.send(r.shim, `{"type":"negotiate_protocol","id":"version","protocolVersion":2}`)
	got := r.read(r.shimRead, "id", "version")
	if got["success"] != true || got["command"] != "negotiate_protocol" {
		r.t.Fatalf("negotiation response = %v", got)
	}
}

func (r *bridgeRig) wait() error {
	r.t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(10 * time.Second):
		r.t.Fatal("the bridge did not return")
		return nil
	}
}

func (r *bridgeRig) state(id string, streaming bool) {
	r.t.Helper()
	r.send(r.shim, `{"type":"get_state","id":"`+id+`"}`)
	got := r.read(r.shimRead, "id", id)
	data, _ := got["data"].(map[string]any)
	if got["success"] != true || data["isStreaming"] != streaming {
		r.t.Fatalf("state = %v, want isStreaming=%t", got, streaming)
	}
}

func (r *bridgeRig) prompt() map[string]any {
	r.t.Helper()
	r.send(r.shim, `{"type":"prompt","id":"p1","deliveryId":"d1","message":"implement this"}`)
	return r.read(r.nativeRead, "method", "turn/start")
}

func (r *bridgeRig) complete(thread, id, status string) {
	r.t.Helper()
	r.send(r.native, `{"method":"turn/completed","params":{"threadId":"`+thread+`","turn":{"id":"`+id+`","status":"`+status+`"}}}`)
}

func (r *bridgeRig) accepted(req map[string]any) {
	r.t.Helper()
	r.result(req, map[string]any{"turn": map[string]string{"id": "turn-1", "status": "inProgress"}})
	if got := r.read(r.shimRead, "id", "p1"); got["command"] != "prompt" || got["success"] != true {
		r.t.Fatalf("prompt acknowledgement = %v", got)
	}
	if got := r.read(r.shimRead, "type", "agent_start"); got["deliveryId"] != "d1" {
		r.t.Fatalf("agent_start = %v, want delivery d1", got)
	}
}

func (r *bridgeRig) finished(status string) map[string]any {
	r.t.Helper()
	r.read(r.shimRead, "type", "agent_end")
	got := r.read(r.shimRead, "type", "prompt_result")
	if got["id"] != "p1" || got["agentInvoked"] != true || got["status"] != status {
		r.t.Fatalf("prompt result = %v, want invoked p1 with status %s", got, status)
	}
	return got
}

func TestBridgeAcknowledgesOnlyItsOwnAcceptedTurn(t *testing.T) {
	r := bridgeFixture(t, nil)
	r.start()
	r.negotiate()
	r.state("idle", false)
	request := r.prompt()
	r.state("starting", true)
	r.send(r.shim, `{"type":"prompt","id":"other","deliveryId":"d2","message":"must not run"}`)
	if got := r.read(r.shimRead, "id", "other"); got["success"] != false || got["code"] != "session_busy" {
		t.Fatalf("busy refusal = %v", got)
	}
	r.complete("child-thread", "turn-1", "completed")
	r.complete(rootThread, "stale-turn", "completed")
	r.accepted(request)
	r.complete("child-thread", "turn-1", "failed")
	r.complete(rootThread, "stale-turn", "completed")
	r.complete(rootThread, "turn-1", "completed")
	r.finished("completed")
	r.state("idle-again", false)
}

func TestBridgeHandlesCompletionBeforeTurnResponse(t *testing.T) {
	r := bridgeFixture(t, nil)
	r.start()
	request := r.prompt()
	r.complete(rootThread, "turn-1", "completed")
	r.accepted(request)
	r.finished("completed")
}

func TestBridgeLossCannotCompletePrompt(t *testing.T) {
	for _, status := range []string{"failed", "eof"} {
		t.Run(status, func(t *testing.T) {
			r := bridgeFixture(t, nil)
			r.start()
			r.accepted(r.prompt())
			if status == "failed" {
				r.send(r.native, `{"method":"turn/completed","params":{"threadId":"`+rootThread+`","turn":{"id":"turn-1","status":"failed","error":{"message":"injected provider failure","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}}}}}}`)
				got := r.finished("error")
				failure, _ := got["error"].(map[string]any)
				if failure["httpStatus"] != float64(503) || failure["message"] != "Codex reported a provider error (HTTP 503)" {
					t.Fatalf("prompt provider failure = %v, want HTTP 503 without the provider's prose", got)
				}
				return
			}
			if err := r.native.Close(); err != nil {
				t.Fatal(err)
			}
			var terminal map[string]any
			if err := r.shimRead.Decode(&terminal); err != io.EOF {
				t.Fatalf("shim after native loss = %v, %v; want EOF without terminal success", terminal, err)
			}
			if err := r.wait(); err == nil {
				t.Fatal("native EOF returned success")
			}
		})
	}
}

func TestBridgeBindsRegistrationToNativeMarker(t *testing.T) {
	var marker string
	registered := make(chan error, 1)
	r := bridgeFixture(t, func(cfg *Config) {
		marker = cfg.ThreadFile
		cfg.Register = func(context.Context, []string) error {
			_, err := os.Stat(marker)
			registered <- err
			return err
		}
	})
	if err := os.Remove(r.transcript); err != nil {
		t.Fatal(err)
	}
	r.initialize()
	r.threadResult(r.read(r.nativeRead, "method", "thread/start"), rootThread)
	req := r.read(r.nativeRead, "method", "thread/name/set")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the bridge published a marker before native persistence: %v", err)
	}
	if err := os.WriteFile(r.transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.result(req, struct{}{})
	r.negotiate()
	if err := <-registered; err != nil {
		t.Fatalf("registration could not read the marker: %v", err)
	}
	info, err := os.Stat(marker)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode = %v, %v", info, err)
	}
	bytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(bytes, &got); err != nil || got["threadId"] != rootThread || got["transcriptPath"] != r.transcript {
		t.Fatalf("marker = %s, %v", bytes, err)
	}
}

func TestBridgeFencesUnregisteredNativeLaunchAcrossGenerations(t *testing.T) {
	for _, tc := range []struct {
		name        string
		writeMarker bool
	}{
		{name: "after rollout before marker"},
		{name: "after marker before registration", writeMarker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claimHome := t.TempDir()
			nonce := filepath.Join(t.TempDir(), "native-launches")
			beforeReservation := lostNativeLaunch(t, claimHome, "6", "0", nonce)
			lost, cancel := context.WithCancel(t.Context())
			cancel()
			if err := Run(lost, beforeReservation, nil, io.Discard); !errors.Is(err, context.Canceled) {
				t.Fatalf("the process lost before reservation returned %v", err)
			}
			if _, err := os.Stat(nonce); !os.IsNotExist(err) {
				t.Fatalf("a canceled startup invoked the native launcher: %v", err)
			}

			first := lostNativeLaunch(t, claimHome, "7", "0", nonce)
			if err := Run(t.Context(), first, nil, io.Discard); err == nil {
				t.Fatal("the first native process exited without registering")
			}
			rollout := filepath.Join(claimHome, "7", lostNativeRollout)
			if body, err := os.ReadFile(rollout); err != nil || len(body) == 0 {
				t.Fatalf("the first process did not persist its rollout: %v", err)
			}
			if _, err := os.Stat(first.ThreadFile); !os.IsNotExist(err) {
				t.Fatalf("expected the first launch to have no marker yet: %v", err)
			}
			if tc.writeMarker {
				marker, err := json.Marshal(threadMarker{ThreadID: rootThread, TranscriptPath: rollout})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(first.ThreadFile, marker, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wantNativeLaunches(t, nonce, "7\n")

			implicit := lostNativeLaunch(t, claimHome, "8", "0", nonce)
			err := Run(t.Context(), implicit, nil, io.Discard)
			wantNativeLaunches(t, nonce, "7\n")
			if err == nil {
				t.Fatal("an implicit retry passed the prior launch")
			}

			fresh := lostNativeLaunch(t, claimHome, "9", "9", nonce)
			if err := Run(t.Context(), fresh, nil, io.Discard); err == nil {
				t.Fatal("the fresh fixture should exit after writing its rollout")
			}
			wantNativeLaunches(t, nonce, "7\n9\n")
			if _, err := os.Stat(filepath.Join(claimHome, "9", lostNativeRollout)); err != nil {
				t.Fatalf("the explicitly fresh launch did not use its own home: %v", err)
			}
			retryFresh := lostNativeLaunch(t, claimHome, "10", "9", nonce)
			err = Run(t.Context(), retryFresh, nil, io.Discard)
			wantNativeLaunches(t, nonce, "7\n9\n")
			if err == nil {
				t.Fatal("an implicit retry passed the explicitly fresh launch")
			}
		})
	}
}

func TestBridgeRefusesLegacyUnregisteredRollout(t *testing.T) {
	claimHome := t.TempDir()
	rollout := filepath.Join(claimHome, "7", lostNativeRollout)
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte(lostNativeSessionMeta+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonce := filepath.Join(t.TempDir(), "native-launches")
	cfg := lostNativeLaunch(t, claimHome, "10", "0", nonce)
	err := Run(t.Context(), cfg, nil, io.Discard)
	if body, err := os.ReadFile(nonce); !os.IsNotExist(err) {
		t.Fatalf("an implicit retry ran a native launcher beside a legacy rollout: %q, %v", body, err)
	}
	if err == nil {
		t.Fatal("an implicit retry passed the legacy rollout")
	}
}

func TestBridgeRetriesSameFreshScopeAfterExecFails(t *testing.T) {
	claimHome := t.TempDir()
	nonce := filepath.Join(t.TempDir(), "native-launches")
	first := lostNativeLaunch(t, claimHome, "7", "7", nonce)
	first.Argv[0] = filepath.Join(claimHome, "missing-codex")
	if err := Run(t.Context(), first, nil, io.Discard); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("starting the missing executable returned %v, want a confirmed exec failure", err)
	}
	if _, err := os.Stat(nonce); !os.IsNotExist(err) {
		t.Fatalf("the missing executable invoked the native launcher: %v", err)
	}

	next := lostNativeLaunch(t, claimHome, "8", "7", nonce)
	next.Env = first.Env
	next.ThreadFile = filepath.Join(claimHome, "7", "thread-8.json")
	err := Run(t.Context(), next, nil, io.Discard)
	wantNativeLaunches(t, nonce, "8\n")
	if err == nil {
		t.Fatal("the fixture exited after startup without offering a socket")
	}
	if _, err := os.Stat(filepath.Join(claimHome, "7", lostNativeRollout)); err != nil {
		t.Fatalf("the retry did not write its native rollout: %v", err)
	}
}

func TestBridgeRetriesAnEmptyHomeAfterItsNativeProcessExits(t *testing.T) {
	claimHome := t.TempDir()
	nonce := filepath.Join(t.TempDir(), "native-launches")
	first := lostNativeLaunch(t, claimHome, "7", "7", nonce)
	first.Argv[2] = `printf '%s\n' "$1" >> "$2"`
	if err := Run(t.Context(), first, nil, io.Discard); err == nil {
		t.Fatal("the first fixture must exit before opening the native socket")
	}
	wantNativeLaunches(t, nonce, "7\n")

	next := lostNativeLaunch(t, claimHome, "8", "7", nonce)
	next.Env = first.Env
	next.ThreadFile = filepath.Join(claimHome, "7", "thread-8.json")
	err := Run(t.Context(), next, nil, io.Discard)
	wantNativeLaunches(t, nonce, "7\n8\n")
	if err == nil {
		t.Fatal("the second fixture must exit after writing its rollout")
	}
	if _, err := os.Stat(filepath.Join(claimHome, "7", lostNativeRollout)); err != nil {
		t.Fatalf("the retry did not start in the original home: %v", err)
	}
}

func TestBridgeRecoversOpeningCheckpointAndWritesTheOrdinaryResumeMarker(t *testing.T) {
	home := filepath.Join(t.TempDir(), "7")
	rollout := filepath.Join(home, lostNativeRollout)
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte(lostNativeSessionMeta+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binding := threadMarker{ThreadID: rootThread, TranscriptPath: rollout}
	marker, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "thread-opening.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(home, "thread-7.json")
	recovered := bridgeFixture(t, func(cfg *Config) {
		cfg.Env = []string{"CODEX_HOME=" + home, "LEGION_CODEX_FRESH_GENERATION=7"}
		cfg.ThreadFile = filepath.Join(home, "thread-8.json")
		lease, err := prepareNativeLaunch(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lease.Close() })
	})
	resume := func(r *bridgeRig) {
		r.initialize()
		req := r.read(r.nativeRead, "method", "thread/resume")
		params, _ := req["params"].(map[string]any)
		if params["threadId"] != rootThread || params["path"] != rollout {
			t.Fatalf("resume requested %v, want thread %s at %s", params, rootThread, rollout)
		}
		r.result(req, map[string]any{"thread": map[string]string{"id": rootThread, "path": rollout}})
		r.negotiate()
	}
	resume(recovered)
	if data, err := os.ReadFile(origin); err != nil {
		t.Fatalf("implicit recovery did not establish its original marker: %v", err)
	} else if err := json.Unmarshal(data, &binding); err != nil || binding.ThreadID != rootThread || binding.TranscriptPath != rollout {
		t.Fatalf("the recovered original marker = %s (%v)", data, err)
	}
	ordinary := bridgeFixture(t, func(cfg *Config) {
		cfg.Env = []string{"CODEX_HOME=" + home}
		cfg.ThreadFile = filepath.Join(home, "thread-9.json")
		cfg.ResumeMarker, cfg.ResumeThreadID, cfg.ResumeTranscript = origin, rootThread, rollout
	})
	resume(ordinary)
}

func TestBridgeRefusesARecoveredRolloutWithAConflictingHeader(t *testing.T) {
	claimHome := t.TempDir()
	nonce := filepath.Join(t.TempDir(), "native-launches")
	cfg := lostNativeLaunch(t, claimHome, "7", "7", nonce)
	home := filepath.Dir(cfg.ThreadFile)
	rollout := filepath.Join(home, lostNativeRollout)
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"01a16d62-8b29-72ab-88b3-77a7bc9478d3"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := json.Marshal(threadMarker{ThreadID: rootThread, TranscriptPath: rollout})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "thread-opening.json"), checkpoint, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, nil, io.Discard); err == nil {
		t.Fatal("the bridge accepted a rollout for a different thread")
	}
	if _, err := os.Stat(nonce); !os.IsNotExist(err) {
		t.Fatalf("the conflicting rollout reached a native launcher: %v", err)
	}
}

const lostNativeRollout = "sessions/2026/12/26/rollout-2026-12-26T06-00-00-" + rootThread + ".jsonl"
const lostNativeSessionMeta = `{"timestamp":"2026-12-26T06:00:00.000Z","type":"session_meta","payload":{"id":"` + rootThread + `","cli_version":"0.171.0","source":"vscode"}}`

func lostNativeLaunch(t *testing.T, claimHome, generation, freshGeneration, nonce string) Config {
	t.Helper()
	home := filepath.Join(claimHome, generation)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	const native = `set -eu
printf '%s\n' "$1" >> "$2"
/bin/mkdir -p -- "$CODEX_HOME/sessions/2026/12/26"
printf '%s\n' "$4" > "$CODEX_HOME/$3"`
	return Config{
		Argv:       []string{"/bin/sh", "-c", native, "codex-fixture", generation, nonce, lostNativeRollout, lostNativeSessionMeta},
		Dir:        claimHome,
		Env:        []string{"CODEX_HOME=" + home, "LEGION_CODEX_FRESH_GENERATION=" + freshGeneration},
		ThreadFile: filepath.Join(home, "thread-"+generation+".json"),
	}
}

func wantNativeLaunches(t *testing.T, nonce, want string) {
	t.Helper()
	if body, err := os.ReadFile(nonce); string(body) != want || err != nil {
		t.Fatalf("native subprocess launches = %q, %v, want %q", body, err, want)
	}
}

func TestBridgeRejectsResumeResponseForAnotherThread(t *testing.T) {
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.ResumeThreadID = rootThread
		cfg.ResumeMarker = filepath.Join(cfg.Dir, "original.json")
		cfg.ResumeTranscript = filepath.Join(cfg.Dir, "sessions", "rollout-"+rootThread+".jsonl")
		data, err := json.Marshal(map[string]string{"threadId": rootThread, "transcriptPath": cfg.ResumeTranscript})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.ResumeMarker, data, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	r.initialize()
	req := r.read(r.nativeRead, "method", "thread/resume")
	if params, _ := req["params"].(map[string]any); params["threadId"] != rootThread {
		t.Fatalf("thread/resume = %v", req)
	}
	r.threadResult(req, "01a16d62-8b29-72ab-88b3-77a7bc9478d3")
	if err := r.wait(); err == nil {
		t.Fatal("bridge accepted the wrong native thread")
	}
	if _, err := os.Stat(r.marker); !os.IsNotExist(err) {
		t.Fatalf("wrong thread wrote a marker: %v", err)
	}
}

func TestBridgeRefusesUnsupportedWorkerRequests(t *testing.T) {
	for _, tc := range []struct {
		command string
		frame   string
	}{
		{"handoff", `{"type":"handoff","id":"unsupported","customInstructions":"Write a summary."}`},
		{"read-unpushed", `{"type":"read-unpushed","id":"unsupported","issue":"LEGION-209","timeoutMs":1000}`},
		{"workspace-work", `{"type":"workspace-work","id":"unsupported","issue":"LEGION-209","timeoutMs":1000}`},
		{"agent-secrets-enrollment", `{"type":"agent-secrets-enrollment","id":"unsupported","enrollmentId":"test-enrollment"}`},
		{"agent-secrets-token", `{"type":"agent-secrets-token","id":"unsupported"}`},
		{"model_totals", `{"type":"model_totals","id":"unsupported"}`},
	} {
		t.Run(tc.command, func(t *testing.T) {
			r := bridgeFixture(t, nil)
			r.start()
			r.negotiate()
			r.send(r.shim, tc.frame+"\n"+
				`{"type":"prompt_result","id":"event","agentInvoked":true}`+"\n"+
				`{"type":"response","id":"response","command":"prompt","success":true}`+"\n"+
				`{"type":"get_state","id":"fence"}`)

			got := r.read(r.shimRead, "id", "unsupported")
			reason, _ := got["error"].(string)
			if got["type"] != "response" || got["command"] != tc.command || got["success"] != false || reason == "" {
				t.Fatalf("reply = %v, want a refusal of %s", got, tc.command)
			}
			if got := r.read(r.shimRead, "id", "fence"); got["command"] != "get_state" || got["success"] != true {
				t.Fatalf("get_state reply = %v", got)
			}
		})
	}
}

func TestBridgeInterruptWaitsForMatchingNativeTerminal(t *testing.T) {
	r := bridgeFixture(t, nil)
	r.start()
	r.accepted(r.prompt())
	r.send(r.shim, `{"type":"abort","id":"interrupt"}`)
	req := r.read(r.nativeRead, "method", "turn/interrupt")
	if params, _ := req["params"].(map[string]any); params["threadId"] != rootThread || params["turnId"] != "turn-1" {
		t.Fatalf("turn/interrupt = %v", req)
	}
	r.complete("child-thread", "turn-1", "interrupted")
	r.result(req, struct{}{})
	if got := r.read(r.shimRead, "id", "interrupt"); got["success"] != true {
		t.Fatalf("interrupt acknowledgement = %v", got)
	}
	r.complete(rootThread, "turn-1", "interrupted")
	r.finished("aborted")
}

func TestBridgeAdoptsTheDaemonWorkingCopyAndTracksNativeQueue(t *testing.T) {
	var dir string
	r := bridgeFixture(t, func(cfg *Config) {
		workspace := filepath.Join(cfg.Dir, "state dir. test", "workspaces", "acme", "widgets", "acme-7")
		cfg.Env = append(cfg.Env, "LEGION_WORKSPACE="+workspace)
		dir = workspace + ".b"
	})
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.send(r.shim, `{"type":"prompt","id":"bad-copy","deliveryId":"bad-copy","message":"Working copy: branch legion/ACME-7.b, directory /elsewhere.\nContinue editing."}`)
	if got := r.read(r.shimRead, "id", "bad-copy"); got["success"] != false {
		t.Fatalf("the bridge accepted a task path outside the issue's working copies: %v", got)
	}
	r.send(r.native, `{"method":"turn/started","params":{"threadId":"child-thread","turn":{"id":"child-turn"}}}`)
	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-turn"}}}`)
	if got := r.read(r.shimRead, "type", "agent_start"); got["deliveryId"] != nil {
		t.Fatalf("native queue started an attributed turn: %v", got)
	}
	r.state("queued-is-running", true)
	r.complete("child-thread", "queued-turn", "failed")
	r.complete(rootThread, "queued-turn", "completed")
	r.read(r.shimRead, "type", "agent_end")
	r.state("idle-after-native-queue", false)
	body := "Working copy: branch legion/ACME-7.b, directory " + dir + ".\nContinue editing."
	if err := json.NewEncoder(r.shim).Encode(map[string]string{"type": "prompt", "id": "p1", "deliveryId": "d1", "message": body}); err != nil {
		t.Fatal(err)
	}
	req := r.read(r.nativeRead, "method", "turn/start")
	params, _ := req["params"].(map[string]any)
	if params["cwd"] != dir {
		t.Fatalf("turn/start cwd = %v, want %s", params["cwd"], dir)
	}
	r.accepted(req)
	r.complete(rootThread, "turn-1", "completed")
	r.finished("completed")
}

func TestBridgeChecksOnlyThePackagedPluginHooks(t *testing.T) {
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Marketplace = filepath.Join(cfg.Dir, ".agents", "plugins", "marketplace.json")
		if err := os.MkdirAll(filepath.Dir(cfg.Marketplace), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.Marketplace, []byte(`{"name":"legion","plugins":[{"name":"codex-envoy","source":{"source":"local","path":"./codex-envoy"}}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	r.initialize()
	r.result(r.read(r.nativeRead, "method", "plugin/install"), struct{}{})
	hooks := func(status string) any {
		var entries []map[string]any
		for _, event := range []string{"sessionStart", "sessionEnd", "postToolUse", "stop"} {
			entries = append(entries, map[string]any{
				"key": event, "currentHash": event + "-hash", "pluginId": "codex-envoy@legion",
				"eventName": event, "enabled": true, "trustStatus": status,
			})
		}
		entries = append(entries, map[string]any{
			"key": "foreign", "currentHash": "foreign-hash", "pluginId": "codex-envoy@other",
			"eventName": "sessionStart", "enabled": true, "trustStatus": "untrusted",
		})
		return map[string]any{"data": []any{map[string]any{"hooks": entries}}}
	}
	r.result(r.read(r.nativeRead, "method", "hooks/list"), hooks("untrusted"))
	req := r.read(r.nativeRead, "method", "config/batchWrite")
	params, _ := req["params"].(map[string]any)
	edits, _ := params["edits"].([]any)
	if len(edits) != 4 {
		t.Fatalf("hook trust edits = %v, want four packaged hook edits", edits)
	}
	for _, edit := range edits {
		if edit.(map[string]any)["value"] == "foreign-hash" {
			t.Fatalf("hook trust includes an unrelated plugin: %v", edits)
		}
	}
	r.result(req, struct{}{})
	r.result(r.read(r.nativeRead, "method", "hooks/list"), hooks("trusted"))
	r.threadResult(r.read(r.nativeRead, "method", "thread/start"), rootThread)
	r.persist()
	r.negotiate()
}

func TestBridgeFeedsOnlyRootTurnInputAndOutputToRoleLifecycle(t *testing.T) {
	role, bridge := net.Pipe()
	t.Cleanup(func() { _ = role.Close(); _ = bridge.Close() })
	if err := role.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return bridge, nil }
	})
	events := json.NewDecoder(role)
	r.start()
	r.negotiate()
	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-turn"}}}`)
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"child-thread","turnId":"queued-turn","item":{"type":"userMessage","content":[{"type":"text","text":"foreign"}]}}}`)
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"queued-turn","item":{"type":"userMessage","content":[{"type":"text","text":"queued for the root"}]}}}`)
	if got := r.read(events, "event", "turn-input"); got["text"] != "queued for the root" {
		t.Fatalf("role lifecycle input = %v", got)
	}
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"queued-turn","item":{"type":"agentMessage","text":"root answer"}}}`)
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"child-thread","turnId":"queued-turn","item":{"type":"agentMessage","text":"foreign answer"}}}`)
	r.complete(rootThread, "queued-turn", "interrupted")
	r.read(r.shimRead, "type", "agent_end")
	if got := r.read(events, "event", "turn-ended"); got["lastAssistantText"] != "root answer" || got["refused"] != true {
		t.Fatalf("role lifecycle terminal event = %v", got)
	}
}

func TestBridgeSequencesQueuedProviderOutcomesWithPromptResults(t *testing.T) {
	role, bridge := net.Pipe()
	t.Cleanup(func() { _ = role.Close(); _ = bridge.Close() })
	if err := role.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return bridge, nil }
	})
	events := json.NewDecoder(role)
	r.start()
	r.negotiate()
	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-failure"}}}`)
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	r.send(r.native, `{"method":"error","params":{"threadId":"`+rootThread+`","turnId":"queued-failure","willRetry":false,"error":{"message":"provider prose","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":429}}}}}`)
	r.complete(rootThread, "queued-failure", "failed")
	r.read(r.shimRead, "type", "agent_end")
	got := r.read(events, "event", "turn-ended")
	outcome, _ := got["outcome"].(map[string]any)
	failure, _ := outcome["providerError"].(map[string]any)
	if outcome["sequence"] != float64(1) || failure["httpStatus"] != float64(429) {
		t.Fatalf("queued failure lifecycle event = %v, want unprompted sequence 1 with provider HTTP 429", got)
	}
	r.state("idle-after-queued-failure", false)

	r.accepted(r.prompt())
	r.read(events, "event", "turn-started")
	r.complete(rootThread, "turn-1", "completed")
	if result := r.finished("completed"); result["turnSequence"] != float64(2) {
		t.Fatalf("prompt result = %v, want turn sequence 2", result)
	}
	got = r.read(events, "event", "turn-ended")
	if got["outcome"] != nil {
		t.Fatalf("prompted completion lifecycle event = %v, want its outcome only on the prompt result", got)
	}

	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-success"}}}`)
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	r.send(r.native, `{"method":"error","params":{"threadId":"`+rootThread+`","turnId":"queued-success","willRetry":true,"error":{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}}}}}`)
	r.complete(rootThread, "queued-success", "completed")
	r.read(r.shimRead, "type", "agent_end")
	got = r.read(events, "event", "turn-ended")
	outcome, _ = got["outcome"].(map[string]any)
	if outcome["sequence"] != float64(3) || outcome["providerError"] != nil {
		t.Fatalf("queued success lifecycle event = %v, want unprompted clean sequence 3", got)
	}

	for _, tc := range []struct {
		id, status, info string
	}{
		{"interrupted", "interrupted", `{"httpConnectionFailed":{"httpStatusCode":503}}`},
		{"unknown-status", "futureStatus", `{"httpConnectionFailed":{"httpStatusCode":503}}`},
		{"unknown-error", "failed", `"other"`},
		{"malformed-error", "failed", `{"httpConnectionFailed":{"httpStatusCode":700}}`},
	} {
		r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"`+tc.id+`"}}}`)
		r.read(r.shimRead, "type", "agent_start")
		r.read(events, "event", "turn-started")
		r.send(r.native, `{"method":"turn/completed","params":{"threadId":"`+rootThread+`","turn":{"id":"`+tc.id+`","status":"`+tc.status+`","error":{"codexErrorInfo":`+tc.info+`}}}}`)
		r.read(r.shimRead, "type", "agent_end")
		if got := r.read(events, "event", "turn-ended"); got["refused"] != true || got["outcome"] != nil {
			t.Errorf("%s lifecycle event = %v, want a refused reminder with no daemon outcome", tc.id, got)
		}
	}

	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-overloaded"}}}`)
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	r.send(r.native, `{"method":"turn/completed","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-overloaded","status":"failed","error":{"codexErrorInfo":"serverOverloaded"}}}}`)
	r.read(r.shimRead, "type", "agent_end")
	got = r.read(events, "event", "turn-ended")
	outcome, _ = got["outcome"].(map[string]any)
	failure, _ = outcome["providerError"].(map[string]any)
	if outcome["sequence"] != float64(8) || failure["message"] == nil || failure["httpStatus"] != nil {
		t.Fatalf("queued overload lifecycle event = %v, want sequence 8 with a statusless provider failure", got)
	}
}

func TestBridgeRefusesAnOriginTranscriptOutsideItsHome(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "foreign.jsonl")
	if err := os.WriteFile(outside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.ResumeThreadID = rootThread
		cfg.ResumeMarker = filepath.Join(cfg.Dir, "original.json")
		cfg.ResumeTranscript = filepath.Join(cfg.Dir, "sessions", "foreign-link.jsonl")
		if err := os.Symlink(outside, cfg.ResumeTranscript); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]string{"threadId": rootThread, "transcriptPath": cfg.ResumeTranscript})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.ResumeMarker, data, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	var frame map[string]any
	if err := r.nativeRead.Decode(&frame); err != io.EOF {
		t.Fatalf("the native server received a request for a foreign transcript: %v, %v", frame, err)
	}
	if err := r.wait(); err == nil {
		t.Fatal("resume succeeded with a transcript outside CODEX_HOME")
	}
}

type blockedLifecycle struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockedLifecycle) Write([]byte) (int, error) {
	close(b.entered)
	<-b.release
	return 0, io.ErrClosedPipe
}

func (blockedLifecycle) Close() error { return nil }

func TestBridgeSettlesEvenWhenRoleLifecycleCannotRead(t *testing.T) {
	life := blockedLifecycle{entered: make(chan struct{}), release: make(chan struct{})}
	released := false
	t.Cleanup(func() {
		if !released {
			close(life.release)
		}
	})
	warned := make(chan string, 1)
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return life, nil }
		cfg.Warn = func(message string) { warned <- message }
	})
	r.start()
	r.accepted(r.prompt())
	select {
	case <-life.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the control did not block a real lifecycle write")
	}
	r.complete(rootThread, "turn-1", "completed")
	r.finished("completed")
	close(life.release)
	released = true
	select {
	case <-warned:
	case <-time.After(10 * time.Second):
		t.Fatal("the failed lifecycle feed did not report its failure")
	}
	r.state("worker-still-ready", false)
}
