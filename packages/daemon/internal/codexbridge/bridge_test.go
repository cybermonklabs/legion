package codexbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const rootThread = "01a16d62-8b29-72ab-88b3-77a7bc9478d2"

type bridgeRig struct {
	t                    *testing.T
	shim, native         net.Conn
	shimRead, nativeRead *frameReader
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
	r.shimRead, r.nativeRead = newFrameReader(r.shim), newFrameReader(r.native)
	go func() {
		defer shimBridge.Close()
		defer nativeBridge.Close()
		r.done <- serve(ctx, cfg, shimBridge, shimBridge, nativeBridge, nativeBridge)
	}()
	return r
}

// frameReader reads one newline-terminated JSON frame per Decode. A json.Decoder can return a
// frame when its read ends at the closing brace and leave the newline in the pipe. A net.Pipe
// write returns only when its last byte is read, so the bridge's write then waits on that newline
// until the pipe deadline; on the shim and native pipes the bridge answers nothing else meanwhile.
// Each real peer takes the whole frame: the shim and role lifecycle read lines, and the Codex
// socket carries whole websocket messages.
type frameReader struct{ lines *bufio.Reader }

func newFrameReader(r io.Reader) *frameReader { return &frameReader{lines: bufio.NewReader(r)} }

func (f *frameReader) Decode(v any) error {
	line, err := f.lines.ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && len(line) > 0 {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return json.Unmarshal(line, v)
}

func (r *bridgeRig) read(d *frameReader, key, want string) map[string]any {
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

// TestBridgeAcknowledgesOnlyItsOwnAcceptedTurn runs on synctest's clock, so the bridge's startup
// fsyncs do not count against the fixture's 10 s pipe deadline.
func TestBridgeAcknowledgesOnlyItsOwnAcceptedTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
	})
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

func TestBridgeRecoversAnInterruptedFirstRolloutWrite(t *testing.T) {
	const header = `{"timestamp":"2026-12-26T06:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"session_id":"` + rootThread + `","id":"` + rootThread + `"`
	for _, tc := range []struct {
		name, body, protect string
		retry, resume, link bool
	}{
		{name: "empty file", retry: true},
		{name: "interrupted timestamp", body: `{"timestamp":"2026-12-`, retry: true},
		{name: "interrupted matching header", body: header + `,"cwd":"/partial`, retry: true},
		{name: "complete header without newline", body: header + `}}`, resume: true},
		{name: "torn foreign header", body: `{"timestamp":"2026-12-26T06:00:00.000Z","type":"session_meta","payload":{"session_id":"f`},
		{name: "torn foreign thread id", body: `{"timestamp":"2026-12-26T06:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"session_id":"` + rootThread + `","id":"f`},
		{name: "invalid JSON", body: header + ` INVALID`},
		{name: "another record follows", body: header + "\n{}\n"},
		{name: "other transcript", body: header, protect: "sessions/other.jsonl"},
		{name: "origin marker", body: header, protect: "thread-7.json"},
		{name: "later generation marker", body: header, protect: "thread-8.json"},
		{name: "hardlinked rollout", body: header, link: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := lostNativeLaunch(t, t.TempDir(), "7", "7", filepath.Join(t.TempDir(), "launches"))
			home := filepath.Dir(cfg.ThreadFile)
			cfg.ThreadFile = filepath.Join(home, "thread-9.json")
			rollout := filepath.Join(home, lostNativeRollout)
			if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(rollout, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(rollout)
			if err != nil {
				t.Fatal(err)
			}
			binding := threadMarker{ThreadID: rootThread, TranscriptPath: rollout}
			checkpoint, err := json.Marshal(binding)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, openingMarker), checkpoint, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.protect != "" {
				if err := os.WriteFile(filepath.Join(home, tc.protect), checkpoint, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.link {
				if err := os.Link(rollout, filepath.Join(home, "rollout-link")); err != nil {
					t.Fatal(err)
				}
			}

			lease, err := prepareNativeLaunch(&cfg)
			if lease != nil {
				defer lease.Close()
			}
			switch {
			case tc.retry:
				if err != nil || lease == nil || cfg.recoveredThread.ThreadID != "" {
					t.Fatalf("ordinary retry after a torn first write = %v, %v", cfg.recoveredThread, err)
				}
				if _, err := os.Lstat(rollout); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the unfinished rollout still occupies the active path: %v", err)
				}
				kept := 0
				err := filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
					if err == nil && os.SameFile(before, info) {
						kept++
						if got, err := os.ReadFile(path); string(got) != tc.body || err != nil {
							t.Fatalf("saved first write = %q, %v, want %q", got, err, tc.body)
						}
					}
					return err
				})
				if err != nil || kept != 1 {
					t.Fatalf("preserved incomplete rollout copies = %d, walk error %v", kept, err)
				}
			case tc.resume:
				if err != nil || cfg.recoveredThread != binding {
					t.Fatalf("a complete first record without its newline did not resume: %v, %v", cfg.recoveredThread, err)
				}
			default:
				if err == nil || lease != nil {
					t.Fatalf("an ambiguous or established rollout passed recovery: %v", cfg.recoveredThread)
				}
			}
			if !tc.retry {
				if current, err := os.Stat(rollout); err != nil || !os.SameFile(before, current) {
					t.Fatalf("recovery changed the active rollout file: %v", err)
				}
				if got, err := os.ReadFile(rollout); string(got) != tc.body || err != nil {
					t.Fatalf("recovery changed the active rollout bytes: %q, %v", got, err)
				}
			}
		})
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

const fixtureEnvoyHookSource = "/fixture/codex-envoy/hooks/hooks.json"

func bridgeWithTrustedEnvoyHook(t *testing.T) (*bridgeRig, *frameReader) {
	t.Helper()
	role, bridge := net.Pipe()
	t.Cleanup(func() { _ = role.Close(); _ = bridge.Close() })
	if err := role.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return bridge, nil }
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
				"sourcePath": fixtureEnvoyHookSource,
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
	return r, newFrameReader(role)
}

func TestBridgeChecksOnlyThePackagedPluginHooks(t *testing.T) {
	r, events := bridgeWithTrustedEnvoyHook(t)
	const sourcePath = fixtureEnvoyHookSource
	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-turn"}}}`)
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	hook := func(thread, turn, status, source, path string) string {
		return fmt.Sprintf(`{"method":"hook/completed","params":{"threadId":%q,"turnId":%q,"run":{"eventName":"postToolUse","handlerType":"command","executionMode":"sync","scope":"turn","source":%q,"sourcePath":%q,"status":%q,"entries":[{"kind":"context","text":"Messages delivered to this session while it worked (Envoy, through the Envoy plugin):\n\nExample delivery"}]}}}`, thread, turn, source, path, status)
	}
	r.send(r.native, hook("child-thread", "queued-turn", "completed", "plugin", sourcePath))
	r.send(r.native, hook(rootThread, "old-turn", "completed", "plugin", sourcePath))
	r.send(r.native, hook(rootThread, "queued-turn", "failed", "plugin", sourcePath))
	r.send(r.native, hook(rootThread, "queued-turn", "completed", "project", sourcePath))
	r.send(r.native, hook(rootThread, "queued-turn", "completed", "plugin", "/other/hooks.json"))
	r.send(r.native, hook(rootThread, "queued-turn", "completed", "plugin", sourcePath))
	const digest = "1740ccf26d989d115103304c60ffd5c45979e281c1f7a9b2f4b17e338fc0376b"
	if got := r.read(events, "event", "hook-context"); got["turnId"] != "queued-turn" || got["digest"] != digest {
		t.Fatalf("role lifecycle hook confirmation = %v", got)
	}
	r.complete(rootThread, "queued-turn", "completed")
	r.read(r.shimRead, "type", "agent_end")
	r.read(events, "event", "turn-ended")
	r.send(r.native, hook(rootThread, "queued-turn", "completed", "plugin", sourcePath))
	r.accepted(r.prompt())
	r.read(events, "event", "turn-started")
	r.complete(rootThread, "turn-1", "completed")
	r.finished("completed")
	r.read(events, "event", "turn-ended")
}

func TestBridgeRoutesTypedHookContextWithAnAlternateHeading(t *testing.T) {
	type hookCase struct {
		Context string         `json:"context"`
		Event   map[string]any `json:"event"`
	}
	var fixture struct {
		Matching    hookCase `json:"matching"`
		Conflicting hookCase `json:"conflicting"`
	}
	data, err := os.ReadFile("../../../contracts/fixtures/codex-phase/hook-context.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	turnID, ok := fixture.Matching.Event["turnId"].(string)
	if !ok || turnID == "" {
		t.Fatal("the shared fixture has no native turn ID")
	}

	r, events := bridgeWithTrustedEnvoyHook(t)
	r.send(r.native, fmt.Sprintf(`{"method":"turn/started","params":{"threadId":%q,"turn":{"id":%q}}}`, rootThread, turnID))
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	hook := func(thread, turn, status, source, path, text string) string {
		return fmt.Sprintf(`{"method":"hook/completed","params":{"threadId":%q,"turnId":%q,"run":{"eventName":"postToolUse","handlerType":"command","executionMode":"sync","scope":"turn","source":%q,"sourcePath":%q,"status":%q,"entries":[{"kind":"context","text":%q}]}}}`, thread, turn, source, path, status, text)
	}
	text := fixture.Matching.Context
	r.send(r.native, strings.Join([]string{
		hook("child-thread", turnID, "completed", "plugin", fixtureEnvoyHookSource, text),
		hook(rootThread, "old-turn", "completed", "plugin", fixtureEnvoyHookSource, text),
		hook(rootThread, turnID, "failed", "plugin", fixtureEnvoyHookSource, text),
		hook(rootThread, turnID, "completed", "project", fixtureEnvoyHookSource, text),
		hook(rootThread, turnID, "completed", "plugin", "/other/hooks.json", text),
		fmt.Sprintf(`{"method":"item/completed","params":{"threadId":%q,"turnId":%q,"item":{"type":"userMessage","content":[{"type":"text","text":"fixture fence"}]}}}`, rootThread, turnID),
	}, "\n"))
	if got := r.read(events, "event", "turn-input"); got["text"] != "fixture fence" {
		t.Fatalf("the bridge did not reach the input after the rejected hooks: %v", got)
	}

	for _, tc := range []hookCase{fixture.Matching, fixture.Conflicting} {
		r.send(r.native, hook(rootThread, turnID, "completed", "plugin", fixtureEnvoyHookSource, tc.Context))
	}
	r.complete(rootThread, turnID, "completed")
	r.read(r.shimRead, "type", "agent_end")
	for _, tc := range []hookCase{fixture.Matching, fixture.Conflicting} {
		if got := r.read(events, "event", "hook-context"); !reflect.DeepEqual(got, tc.Event) {
			t.Fatalf("bridge hook event = %v, want shared wire fixture %v", got, tc.Event)
		}
	}
	r.read(events, "event", "turn-ended")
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
	events := newFrameReader(role)
	r.start()
	r.negotiate()
	r.send(r.native, `{"method":"turn/started","params":{"threadId":"`+rootThread+`","turn":{"id":"queued-turn"}}}`)
	r.read(r.shimRead, "type", "agent_start")
	r.read(events, "event", "turn-started")
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"child-thread","turnId":"queued-turn","item":{"type":"userMessage","id":"child-input","clientId":"child-client","content":[{"type":"text","text":"foreign"}]}}}`)
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"old-turn","item":{"type":"userMessage","id":"old-input","clientId":"old-client","content":[{"type":"text","text":"stale"}]}}}`)
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"queued-turn","item":{"type":"userMessage","id":"parent-input","clientId":"parent-client","content":[{"type":"text","text":"queued for the root"}]}}}`)
	if got := r.read(events, "event", "turn-input"); got["text"] != "queued for the root" || got["clientId"] != "parent-client" {
		t.Fatalf("role lifecycle input = %v", got)
	}
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"queued-turn","item":{"type":"agentMessage","text":"root answer"}}}`)
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"child-thread","turnId":"queued-turn","item":{"type":"agentMessage","text":"foreign answer"}}}`)
	r.complete(rootThread, "queued-turn", "interrupted")
	r.read(r.shimRead, "type", "agent_end")
	if got := r.read(events, "event", "turn-ended"); got["turnId"] != "queued-turn" || got["lastAssistantText"] != "root answer" || got["refused"] != true {
		t.Fatalf("role lifecycle terminal event = %v", got)
	}

	r.accepted(r.prompt())
	r.read(events, "event", "turn-started")
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"turn-1","item":{"type":"userMessage","id":"plain-input","clientId":null,"content":[{"type":"text","text":"implement this"}]}}}`)
	r.send(r.native, `{"method":"item/completed","params":{"threadId":"`+rootThread+`","turnId":"turn-1","item":{"type":"userMessage","id":"same-text","clientId":"distinct-input","content":[{"type":"text","text":"implement this"}]}}}`)
	if got := r.read(events, "event", "turn-input"); got["text"] != "implement this" || got["clientId"] != "distinct-input" {
		t.Fatalf("role lifecycle input identical to the prompt = %v", got)
	}
	r.complete(rootThread, "turn-1", "completed")
	r.finished("completed")
	r.read(events, "event", "turn-ended")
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
	events := newFrameReader(role)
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
	r.state("worker-still-ready", false)
	close(life.release)
	released = true
	select {
	case <-warned:
	case <-time.After(10 * time.Second):
		t.Fatal("the failed lifecycle feed did not report its failure")
	}
	if err := r.wait(); err == nil || !strings.Contains(err.Error(), "role lifecycle") {
		t.Fatalf("bridge returned %v after a lifecycle write failure", err)
	}
}

type watchedLifecycleInput struct {
	io.WriteCloser
	done <-chan struct{}
}

func (input watchedLifecycleInput) Done() <-chan struct{} { return input.done }

func TestBridgeStopsWhenIdleRoleLifecycleExits(t *testing.T) {
	for _, when := range []string{"before readiness", "while idle"} {
		t.Run(when, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "/bin/cat")
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = input.Close() })
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(exited)
			}()
			stopChild := func() {
				t.Helper()
				if err := cmd.Process.Kill(); err != nil {
					t.Fatalf("kill idle lifecycle fixture: %v", err)
				}
				select {
				case <-exited:
				case <-time.After(3 * time.Second):
					t.Fatal("the lifecycle fixture failed to exit")
				}
			}
			if when == "before readiness" {
				stopChild()
			}
			r := bridgeFixture(t, func(cfg *Config) {
				cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) {
					return watchedLifecycleInput{input, exited}, nil
				}
			})
			r.start()
			if when == "while idle" {
				r.negotiate()
				r.state("idle-with-lifecycle", false)
				stopChild()
			} else {
				go func() {
					_, _ = io.WriteString(r.shim, `{"type":"negotiate_protocol","id":"version","protocolVersion":2}`+"\n")
				}()
			}
			var got map[string]any
			if err := r.shimRead.Decode(&got); err != io.EOF {
				t.Fatalf("shim after lifecycle exit = %v, %v, want EOF", got, err)
			}
			if err := r.wait(); err == nil || !strings.Contains(err.Error(), "role lifecycle") {
				t.Fatalf("bridge returned %v after lifecycle child exit", err)
			}
		})
	}
}

type unacknowledgedLifecycleInput struct {
	watchedLifecycleInput
}

func (input unacknowledgedLifecycleInput) Write(data []byte) (int, error) {
	n, err := input.WriteCloser.Write(data)
	if err != nil {
		return n, err
	}
	return n, os.ErrDeadlineExceeded
}

// TestBridgeStopsWhenIdleRoleLifecycleMissesItsProbe runs on synctest's clock. The first probe
// comes roleProbeInterval (5 s) after the lifecycle starts, and the lifecycle starts after the
// thread marker's fsyncs; on the real clock slow fsyncs pushed the probe, or the negotiation
// before it, past the fixture's 10 s pipe deadline.
func TestBridgeStopsWhenIdleRoleLifecycleMissesItsProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		peer, input := net.Pipe()
		t.Cleanup(func() { _ = peer.Close(); _ = input.Close() })
		r := bridgeFixture(t, func(cfg *Config) {
			cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) {
				return unacknowledgedLifecycleInput{watchedLifecycleInput{input, make(chan struct{})}}, nil
			}
		})
		r.start()
		r.negotiate()
		r.state("idle-with-a-live-lifecycle", false)
		if err := peer.SetReadDeadline(time.Now().Add(7 * time.Second)); err != nil {
			t.Fatal(err)
		}
		r.read(newFrameReader(peer), "event", "probe")
		if err := r.wait(); err == nil || !errors.Is(err, os.ErrDeadlineExceeded) || !strings.Contains(err.Error(), "role lifecycle") {
			t.Fatalf("bridge returned %v after the idle lifecycle stopped accepting probes, want a deadline", err)
		}
	})
}

type nonreadingLifecycleInput struct {
	net.Conn
	entered chan struct{}
}

func (input nonreadingLifecycleInput) Write(data []byte) (int, error) {
	close(input.entered)
	return input.Conn.Write(data)
}

func nonreadingRoleLifecycle(t *testing.T) (*bridgeRig, nonreadingLifecycleInput) {
	t.Helper()
	peer, writer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close(); _ = writer.Close() })
	input := nonreadingLifecycleInput{writer, make(chan struct{})}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return input, nil }
	})
	r.start()
	r.accepted(r.prompt())
	select {
	case <-input.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the lifecycle fixture did not start a pipe write")
	}
	return r, input
}

func TestBridgeStopsAfterLifecycleWriteDeadline(t *testing.T) {
	r, input := nonreadingRoleLifecycle(t)
	if err := input.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(); err == nil || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("bridge returned %v, want the blocked lifecycle write deadline", err)
	}
	var got map[string]any
	if err := r.shimRead.Decode(&got); err != io.EOF {
		t.Fatalf("unfinished prompt after lifecycle deadline = %v, %v, want EOF without a terminal frame", got, err)
	}
}

func TestBridgePreservesOnePromptResultWhenLifecycleQueueFills(t *testing.T) {
	r, _ := nonreadingRoleLifecycle(t)
	const input = `{"method":"item/completed","params":{"threadId":"` + rootThread + `","turnId":"turn-1","item":{"type":"userMessage","clientId":null,"content":[{"type":"text","text":"new input"}]}}}`
	const foreign = `{"method":"turn/completed","params":{"threadId":"child-thread","turn":{"id":"turn-1","status":"failed"}}}`
	const stale = `{"method":"turn/completed","params":{"threadId":"` + rootThread + `","turn":{"id":"old-turn","status":"failed"}}}`
	const terminal = `{"method":"turn/completed","params":{"threadId":"` + rootThread + `","turn":{"id":"turn-1","status":"completed"}}}`
	r.send(r.native, strings.Repeat(input+"\n", 32)+foreign+"\n"+stale+"\n"+terminal+"\n"+terminal)
	r.finished("completed")
	if err := r.wait(); err == nil || !strings.Contains(err.Error(), "event queue") {
		t.Fatalf("bridge returned %v, want a full lifecycle event queue error", err)
	}
	var extra map[string]any
	if err := r.shimRead.Decode(&extra); err != io.EOF {
		t.Fatalf("shim after settling the prompt = %v, %v, want EOF", extra, err)
	}
}

func TestBridgeReportsOnlyActiveParentToolActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testBridgeReportsOnlyActiveParentToolActivity(t, func() { time.Sleep(time.Second) })
	})
}

func testBridgeReportsOnlyActiveParentToolActivity(t *testing.T, advanceActivityClock func()) {
	role, input := net.Pipe()
	t.Cleanup(func() { _ = role.Close(); _ = input.Close() })
	if err := role.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return input, nil }
	})
	events := newFrameReader(role)
	r.start()
	req := r.prompt()
	const shellStart = `{"type":"commandExecution","id":"shell-call","command":"make check","cwd":"/workspace","processId":"1000","source":"unifiedExecStartup","status":"inProgress","commandActions":[],"aggregatedOutput":null,"exitCode":null,"durationMs":null}`
	const shellEnd = `{"type":"commandExecution","id":"shell-call","command":"make check","cwd":"/workspace","processId":"1000","source":"unifiedExecStartup","status":"failed","commandActions":[],"aggregatedOutput":"failed check","exitCode":1,"durationMs":23}`
	item := func(method, thread, turn, body string) string {
		return `{"method":"item/` + method + `","params":{"threadId":"` + thread + `","turnId":"` + turn + `","item":` + body + `}}`
	}
	delta := func(thread, turn, id string) string {
		return `{"method":"item/commandExecution/outputDelta","params":{"threadId":"` + thread + `","turnId":"` + turn + `","itemId":"` + id + `","delta":"compiling\n"}}`
	}
	checkRoleInput := func(checkpoint string, activity bool) {
		t.Helper()
		r.send(r.native, item("completed", rootThread, "turn-1",
			`{"type":"userMessage","id":"`+checkpoint+`","clientId":null,"content":[{"type":"text","text":"`+checkpoint+`"}]}`))
		if activity {
			if got := r.read(events, "event", "tool-call"); len(got) != 1 {
				t.Fatalf("role activity event = %v, want only the tool-call event name", got)
			}
		}
		if got := r.read(events, "event", "turn-input"); got["text"] != checkpoint {
			t.Fatalf("role input event = %v, want checkpoint %q", got, checkpoint)
		}
	}
	const childActivity = `{"type":"subAgentActivity","id":"child-event","kind":"completed","agentThreadId":"child-thread","agentPath":"/root/worker","model":null,"reasoningEffort":null}`
	childShell := strings.Replace(shellStart, `"shell-call"`, `"child-shell-call"`, 1)
	r.send(r.native, strings.Join([]string{
		item("started", "child-thread", "turn-1", childShell),
		item("started", rootThread, "old-turn", shellStart),
		item("completed", rootThread, "turn-1", childActivity),
		delta(rootThread, "turn-1", "unknown-call"),
	}, "\n"))
	r.send(r.native, item("started", rootThread, "turn-1", shellStart))
	r.accepted(req)
	if frame := r.read(r.shimRead, "type", "tool_execution_start"); frame["toolCallId"] != "shell-call" || frame["toolName"] != "commandExecution" {
		t.Fatalf("parent tool start = %v", frame)
	}
	r.read(events, "event", "turn-started")
	checkRoleInput("after-tool-start", true)

	r.send(r.native, strings.Join([]string{
		item("started", "child-thread", "turn-1", childShell),
		item("started", rootThread, "turn-1", shellStart),
		item("completed", rootThread, "old-turn", shellEnd),
		item("completed", rootThread, "turn-1", childActivity),
		delta("child-thread", "turn-1", "shell-call"),
		delta(rootThread, "old-turn", "shell-call"),
		delta(rootThread, "turn-1", "unknown-call"),
		`{"method":"item/mcpToolCall/progress","params":{"threadId":"` + rootThread + `","turnId":"turn-1","itemId":"shell-call","message":"unrelated"}}`,
		`{"id":"activity-fence","method":"fixture/unsupported","params":{}}`,
	}, "\n"))
	r.read(r.nativeRead, "id", "activity-fence")
	progress := delta(rootThread, "turn-1", "shell-call")
	r.send(r.native, progress+"\n"+progress)
	if frame := r.read(r.shimRead, "type", "tool_execution_start"); frame["toolCallId"] != "" || frame["toolName"] != "commandExecution" {
		t.Fatalf("parent command progress = %v, want an activity frame without a new tool call", frame)
	}
	checkRoleInput("after-first-progress", false)

	advanceActivityClock()
	r.send(r.native, progress)
	if frame := r.read(r.shimRead, "type", "tool_execution_start"); frame["toolCallId"] != "" || frame["toolName"] != "commandExecution" {
		t.Fatalf("continued parent command progress = %v, want an activity frame without a new tool call", frame)
	}
	checkRoleInput("after-continued-progress", false)

	r.send(r.native, item("completed", rootThread, "turn-1", shellEnd))
	if frame := r.read(r.shimRead, "type", "tool_execution_end"); frame["toolCallId"] != "shell-call" || frame["toolName"] != "commandExecution" || frame["isError"] != true {
		t.Fatalf("parent tool end = %v", frame)
	}
	for range 16 {
		r.send(r.native, item("started", rootThread, "turn-1", shellStart))
		r.read(r.shimRead, "type", "tool_execution_start")
		r.send(r.native, item("completed", rootThread, "turn-1", shellEnd))
		r.read(r.shimRead, "type", "tool_execution_end")
	}
	checkRoleInput("after-tool-burst", false)
	advanceActivityClock()
	r.send(r.native, item("completed", rootThread, "turn-1", shellEnd)+"\n"+progress+"\n"+
		`{"method":"turn/completed","params":{"threadId":"`+rootThread+`","turn":{"id":"turn-1","status":"completed"}}}`)
	r.finished("completed")
	r.read(events, "event", "turn-ended")
	r.send(r.shim, `{"type":"shutdown"}`)
	if err := r.wait(); err != nil {
		t.Fatalf("bridge shutdown = %v", err)
	}
}

func TestBridgeRecordsRelayConsumptionBeforeForwardingTheInput(t *testing.T) {
	role, input := net.Pipe()
	t.Cleanup(func() { _ = role.Close(); _ = input.Close() })
	if err := role.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bridgeFixture(t, func(cfg *Config) {
		cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return input, nil }
	})
	const consumed = "01a16d62-8b29-72ab-88b3-77a7bc9478e0"
	const pending = "01a16d62-8b29-72ab-88b3-77a7bc9478e1"
	receipts := filepath.Join(filepath.Dir(r.marker), ".legion-phase-news", rootThread)
	if err := os.MkdirAll(receipts, 0o700); err != nil {
		t.Fatal(err)
	}
	const fenceVector = "../../../contracts/fixtures/codex-phase/wait-declaration-sequence"
	fence := filepath.Join(receipts, filepath.Base(fenceVector))
	publication, err := os.ReadFile(fenceVector)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fence, publication, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{consumed, pending} {
		if err := os.WriteFile(filepath.Join(receipts, id+".json"), []byte(`{"threadId":"`+rootThread+`","deliveryKey":"fixture"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	updateDir := r.marker + ".update"
	if err := os.Mkdir(updateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	updateMark := filepath.Join(updateDir, "update-answered")
	const oldUpdate = "original-update\n"
	if err := os.WriteFile(updateMark, []byte(oldUpdate), 0o600); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.negotiate()
	r.accepted(r.prompt())
	events := newFrameReader(role)
	r.read(events, "event", "turn-started")
	complete := func(thread, turn, clientID string) {
		r.send(r.native, fmt.Sprintf(`{"method":"item/completed","params":{"threadId":%q,"turnId":%q,"item":{"type":"userMessage","id":"native-user-input","clientId":%q,"content":[{"type":"text","text":"fixture relay"}]}}}`, thread, turn, clientID))
	}
	complete("child-thread", "turn-1", pending)
	complete(rootThread, "old-turn", pending)
	complete(rootThread, "turn-1", consumed)
	if got := r.read(events, "event", "turn-input"); got["clientId"] != consumed {
		t.Fatalf("forwarded user item = %v, want the consumed relay", got)
	}
	marker := filepath.Join(receipts, consumed+".consumed.json")
	data, err := os.ReadFile(marker)
	var observed, expected map[string]any
	if err != nil || json.Unmarshal(data, &observed) != nil {
		t.Fatalf("durable consumption before the lifecycle binds the wait = %s (%v)", data, err)
	}
	fixture, err := os.ReadFile("../../../contracts/fixtures/codex-phase/relay-consumption.json")
	if err != nil || json.Unmarshal(fixture, &expected) != nil || !reflect.DeepEqual(observed, expected) {
		t.Fatalf("bridge consumption = %v, want shared wire fixture %s (%v)", observed, fixture, err)
	}
	if _, err := os.Stat(filepath.Join(receipts, pending+".consumed.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending relay has a consumption marker: %v", err)
	}
	if err := os.WriteFile(updateMark, []byte("replacement-update\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fence, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(receipts, consumed+".json")
	if contents, err := os.ReadFile(receipt); err != nil || string(contents) != `{"threadId":"`+rootThread+`","deliveryKey":"fixture"}` {
		t.Fatalf("native consumption changed the unbound delivery receipt: %v", err)
	}
	binding := []byte(`{"threadId":"` + rootThread + `","deliveryKey":"fixture","binding":{"claimToken":"claim","generation":1,"target":{"kind":"wait","id":"original-wait"}}}`)
	bound := make(chan error, 1)
	go func() {
		temporary := receipt + ".binding"
		if err := os.WriteFile(temporary, binding, 0o600); err != nil {
			bound <- err
			return
		}
		bound <- os.Rename(temporary, receipt)
	}()
	complete(rootThread, "turn-1", consumed)
	r.read(events, "event", "turn-input")
	if err := <-bound; err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(receipt); err != nil || string(data) != string(binding) {
		t.Fatalf("repeated native completion changed the existing wait binding: %v", err)
	}
	if contents, err := os.ReadFile(marker); err != nil || string(contents) != string(data) {
		t.Fatalf("wait binding changed the native consumption marker: %v", err)
	}
	r.complete(rootThread, "turn-1", "completed")
	r.finished("completed")
	r.read(events, "event", "turn-ended")
}

func TestBridgeSealsOnlyCurrentParentObservationInZeroFenceReceipt(t *testing.T) {
	const clientID = "01a16d62-8b29-72ab-88b3-77a7bc9478e0"
	const otherThread = "01a16d62-8b29-72ab-88b3-77a7bc9478d3"
	const observationVector = "../../../contracts/fixtures/codex-phase/observed-wait-7"
	const fenceVector = "../../../contracts/fixtures/codex-phase/wait-declaration-sequence"
	observation, err := os.ReadFile(observationVector)
	if err != nil {
		t.Fatal(err)
	}
	publication, err := os.ReadFile(fenceVector)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, observationThread, observationGeneration, declarationFence string
		wantsObservation                                                 bool
	}{
		{name: "current parent and generation", observationThread: rootThread, observationGeneration: "7", wantsObservation: true},
		{name: "prior generation", observationThread: rootThread, observationGeneration: "6"},
		{name: "other thread", observationThread: otherThread, observationGeneration: "7"},
		{name: "missing observation"},
		{name: "journal declaration takes precedence", observationThread: rootThread, observationGeneration: "7", declarationFence: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role, input := net.Pipe()
			t.Cleanup(func() { _ = role.Close(); _ = input.Close() })
			if err := role.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			r := bridgeFixture(t, func(cfg *Config) {
				cfg.Env = append(cfg.Env, "LEGION_GENERATION=7")
				cfg.Lifecycle = func(context.Context, []string) (io.WriteCloser, error) { return input, nil }
			})
			home := filepath.Dir(r.marker)
			directory := filepath.Join(home, ".legion-phase-news", rootThread)
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.observationThread != "" {
				observedDir := filepath.Join(home, ".legion-phase-news", tc.observationThread)
				if err := os.MkdirAll(observedDir, 0o700); err != nil {
					t.Fatal(err)
				}
				name := filepath.Base(observationVector)
				if tc.observationGeneration != "7" {
					name = "observed-wait-" + tc.observationGeneration
				}
				if err := os.WriteFile(filepath.Join(observedDir, name), observation, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.declarationFence != "" {
				if err := os.WriteFile(filepath.Join(directory, filepath.Base(fenceVector)), publication, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(directory, clientID+".json"), []byte(`{"threadId":"`+rootThread+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			r.start()
			r.negotiate()
			r.accepted(r.prompt())
			r.send(r.native, fmt.Sprintf(`{"method":"item/completed","params":{"threadId":%q,"turnId":"turn-1","item":{"type":"userMessage","id":"native-user-input","clientId":%q,"content":[{"type":"text","text":"fixture relay"}]}}}`, rootThread, clientID))
			r.complete(rootThread, "turn-1", "completed")
			r.finished("completed")

			// The role pipe still holds the unread turn-start event.
			var observed map[string]any
			data, err := os.ReadFile(filepath.Join(directory, clientID+".consumed.json"))
			if err != nil || json.Unmarshal(data, &observed) != nil {
				t.Fatalf("the bridge must persist the consumption before forwarding it: %s (%v)", data, err)
			}
			declaration := 0.0
			if tc.declarationFence != "" {
				declaration = 1
			}
			expected := map[string]any{"threadId": rootThread, "clientId": clientID, "declarationSequence": declaration}
			if tc.wantsObservation {
				data, err := os.ReadFile("../../../contracts/fixtures/codex-phase/relay-consumption-zero.json")
				if err != nil || json.Unmarshal(data, &expected) != nil {
					t.Fatalf("read shared consumption vector: %s (%v)", data, err)
				}
			}
			if !reflect.DeepEqual(observed, expected) {
				t.Fatalf("bridge consumption = %v, want %v", observed, expected)
			}
			events := newFrameReader(role)
			r.read(events, "event", "turn-started")
			if event := r.read(events, "event", "turn-input"); event["clientId"] != clientID {
				t.Fatalf("forwarded input = %v, want %q", event, clientID)
			}
			r.read(events, "event", "turn-ended")
			r.send(r.shim, `{"type":"shutdown"}`)
			if err := r.wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClassifyStartupError(t *testing.T) {
	for _, tc := range []struct {
		message  string
		category string
	}{
		{"Failed to create user namespace: Operation not permitted", "namespace"},
		{"unshare(CLONE_NEWUSER): EPERM", "namespace"},
		{"clone failed: resource temporarily unavailable", "limit"},
		{"permission denied", "permission"},
		{"EPERM on /dev/null", "permission"},
		{"open: EACCES", "permission"},
		{"No space left on device (ENOSPC)", "storage"},
		{"write /tmp/x: no space left on device", "storage"},
		{"context deadline exceeded", "timeout"},
		{"operation timed out after 5s", "timeout"},
		{"too many open files", "limit"},
		{"ulimit -n 1024: resource temporarily unavailable", "limit"},
		{"flock /run/codex.lock: already running", "lock"},
		{"failed to acquire lock on state", "lock"},
		{"session already exists", "exists"},
		{"", "empty"},
		{"Internal error", "other"},
		{"something went wrong", "other"},
		{"git clone failed: exit 128", "other"},
		{"clock skew detected", "other"},
		{"blocked on IO fence", "other"},
		{"resource path not found", "other"},
	} {
		t.Run(tc.message+"/"+tc.category, func(t *testing.T) {
			got := classifyStartupError(tc.message)
			if got != tc.category {
				t.Errorf("classifyStartupError(%q) = %q, want %q", tc.message, got, tc.category)
			}
		})
	}

	for _, marker := range []string{
		"SYNTHETIC_MARKER_namespace_test: unshare failed",
		"SYNTHETIC_MARKER_permission: permission denied on secret.key",
		"SYNTHETIC_MARKER_other: unexpected internal state 0xDEAD",
	} {
		cat := classifyStartupError(marker)
		switch cat {
		case "namespace", "permission", "storage", "timeout", "limit", "lock", "exists", "empty", "other":
		default:
			t.Errorf("classifyStartupError(%q) returned unknown category %q", marker, cat)
		}
		if cat == marker {
			t.Errorf("classifyStartupError leaked raw message as category: %q", marker)
		}
	}
}

func TestStartupRefusalRedaction(t *testing.T) {
	const syntheticMessage = "REDACT_PROBE_7f3a: failed to unshare user namespace"

	r := bridgeFixture(t, nil)
	r.initialize()

	req := r.read(r.nativeRead, "method", "thread/start")

	if err := json.NewEncoder(r.native).Encode(map[string]any{
		"id":    req["id"],
		"error": map[string]any{"code": -32603, "message": syntheticMessage},
	}); err != nil {
		t.Fatal(err)
	}

	err := r.wait()
	if err == nil {
		t.Fatal("bridge returned nil error on startup refusal; expected an error")
	}

	errText := err.Error()

	if !strings.Contains(errText, "category namespace") {
		t.Errorf("bridge error missing category; got %q", errText)
	}
	if strings.Contains(errText, syntheticMessage) {
		t.Errorf("bridge error leaks raw message; got %q", errText)
	}
	if strings.Contains(errText, "REDACT_PROBE") {
		t.Errorf("bridge error leaks marker prefix; got %q", errText)
	}
}
