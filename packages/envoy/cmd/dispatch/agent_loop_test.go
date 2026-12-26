//go:build multiprocess

package main

import (
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const panelRuns = "/api/v2/going-runs"

func panelProcess(t *testing.T, handler http.HandlerFunc, watchdog string) (*dispatchProcess, *store.Store, string) {
	t.Helper()
	provider := httptest.NewTLSServer(handler)
	t.Cleanup(provider.Close)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw})
	db := storetest.Open(t)
	env := panelModelEnvironment(provider.URL, writeFile(t, "panel-token", "panel-fixture-token\n"))
	env["SSL_CERT_FILE"] = writeFile(t, "panel-ca", string(cert))
	env["DISPATCH_TEST_AGENT_HOOKS"] = "1"
	env["DISPATCH_TEST_AGENT_WATCHDOG"] = watchdog
	server := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{Env: env})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch and supervised worker output:\n%s", server.Output.String())
		}
	})
	server.waitHealthy(t)
	server.call(t, http.MethodPost, "/api/v1/projects", `{"key":"PANEL","name":"Panel"}`, http.StatusCreated)
	var issue struct{ Key string }
	body := server.call(t, http.MethodPost, "/api/v2/issues", `{"project":"PANEL","title":"An issue the panel may read"}`, http.StatusCreated)
	if err := json.Unmarshal(body, &issue); err != nil || issue.Key == "" {
		t.Fatalf("read test issue: %s: %v", body, err)
	}
	return server, db, issue.Key
}

func panelQueue(t *testing.T, server *dispatchProcess, words, parent string) string {
	t.Helper()
	var run struct{ ID string }
	body := server.call(t, http.MethodPost, panelRuns, jsonBody(t, map[string]string{"words": words, "continues": parent}), http.StatusCreated)
	if err := json.Unmarshal(body, &run); err != nil || run.ID == "" {
		t.Fatalf("read test run: %s: %v", body, err)
	}
	return run.ID
}

func panelEvent(w http.ResponseWriter, kind, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
	_ = http.NewResponseController(w).Flush()
}

func panelStart(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	panelEvent(w, "message_start", `{"type":"message_start","message":{"id":"panel-fixture","type":"message","role":"assistant","model":"panel-fixture","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`)
	panelEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	textJSON, _ := json.Marshal(text)
	panelEvent(w, "content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%s}}`, textJSON))
}

func panelEnd(w http.ResponseWriter) {
	panelEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
	panelEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":10}}`)
	panelEvent(w, "message_stop", `{"type":"message_stop"}`)
}

func panelAnswer(w http.ResponseWriter, text string) {
	panelStart(w, text)
	panelEnd(w)
}

func panelEventually(t *testing.T, limit time.Duration, description string, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for !condition() {
		select {
		case <-poll.C:
		case <-deadline.C:
			t.Fatalf("did not observe %s", description)
		}
	}
}

func panelDone(t *testing.T, db *store.Store, id, want string) {
	t.Helper()
	panelEventually(t, 15*time.Second, "run "+id+" ending as "+want, func() bool {
		var state string
		if err := db.Pool.QueryRow(t.Context(), `select state from going_runs where id=$1::uuid`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != want && (state == "stopped" || state == "failed" || state == "done") {
			var reason *string
			_ = db.Pool.QueryRow(t.Context(), `select stop_reason from going_runs where id=$1::uuid`, id).Scan(&reason)
			if reason != nil {
				t.Fatalf("run ended %s: %s", state, *reason)
			}
			t.Fatalf("run ended %s, want %s", state, want)
		}
		return state == want
	})
}

func TestStopCancelsAStreamInFlight(t *testing.T) {
	firstStarted, firstCancelled, firstRelease := make(chan struct{}), make(chan struct{}), make(chan struct{})
	otherStarted, otherCancelled, otherRelease := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(firstRelease)
	releaseOther := sync.OnceFunc(func() { close(otherRelease) })
	defer releaseOther()
	startFirst := sync.OnceFunc(func() { close(firstStarted) })
	cancelFirst := sync.OnceFunc(func() { close(firstCancelled) })
	startOther := sync.OnceFunc(func() { close(otherStarted) })
	cancelOther := sync.OnceFunc(func() { close(otherCancelled) })
	var calls atomic.Int32
	const otherReply = "Concurrent run finished without cancellation."
	server, db, issue := panelProcess(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), "first stream marker"):
			panelStart(w, "Incomplete first reply")
			startFirst()
			select {
			case <-r.Context().Done():
				cancelFirst()
			case <-firstRelease:
			}
		case strings.Contains(string(body), "concurrent stream marker"):
			panelStart(w, otherReply)
			startOther()
			select {
			case <-r.Context().Done():
				cancelOther()
			case <-otherRelease:
				panelEnd(w)
			}
		default:
			panelAnswer(w, "Follow-up finished with its own budget.")
		}
	}, "")
	first := panelQueue(t, server, "What is the title of "+issue+"? first stream marker", "")
	panelWaitSignal(t, firstStarted, 10*time.Second, "the targeted provider stream opening")
	other := panelQueue(t, server, "What is the title of "+issue+"? concurrent stream marker", "")
	panelWaitSignal(t, otherStarted, 10*time.Second, "the independent provider stream opening before Stop")
	select {
	case <-firstCancelled:
		t.Fatal("the targeted stream cancelled before Stop")
	case <-otherCancelled:
		t.Fatal("the independent stream cancelled before Stop")
	default:
	}
	server.call(t, http.MethodPut, panelRuns+"/"+first+"/state", `{"state":"stopped"}`, http.StatusOK)
	panelWaitSignal(t, firstCancelled, time.Second, "Stop cancelling the targeted provider stream")
	panelDone(t, db, first, "stopped")
	select {
	case <-otherCancelled:
		t.Fatal("Stop cancelled an already active independent provider stream")
	default:
	}
	releaseOther()
	panelDone(t, db, other, "done")
	var reply string
	if err := db.Pool.QueryRow(t.Context(), `select data->>'text' from going_run_events where run_id=$1 and name='reply'`, other).Scan(&reply); err != nil || reply != otherReply {
		t.Fatalf("the original independent stream did not publish its reply: %q, %v", reply, err)
	}
	follow := panelQueue(t, server, "What is the title of "+issue+" again?", first)
	panelDone(t, db, follow, "done")
	var used int
	if err := db.Pool.QueryRow(t.Context(), `select (budget_used->>'calls')::int from going_runs where id=$1::uuid`, follow).Scan(&used); err != nil || used != 1 || calls.Load() != 3 {
		t.Fatalf("follow-up spent %d model calls, provider received %d total: %v", used, calls.Load(), err)
	}
}

func panelWaitSignal(t *testing.T, signal <-chan struct{}, limit time.Duration, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(limit):
		t.Fatalf("did not observe %s within %s", description, limit)
	}
}

var panelPIDLine = regexp.MustCompile(`dispatch: started the agent process.*pid=([0-9]+)`)

func panelPIDs(server *dispatchProcess) []int {
	var pids []int
	for _, match := range panelPIDLine.FindAllStringSubmatch(server.Output.String(), -1) {
		pid, _ := strconv.Atoi(match[1])
		pids = append(pids, pid)
	}
	return pids
}

func TestAStuckOrPanickingRunStopsOnlyTheAgent(t *testing.T) {
	var calls atomic.Int32
	server, db, issue := panelProcess(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), "panic case"):
			panelAnswer(w, "[[test_panic]]")
		case strings.Contains(string(body), "stuck case") && calls.Add(1) <= 3:
			panelAnswer(w, "[[test_hang]]")
		default:
			panelAnswer(w, "The replacement answered.")
		}
	}, "2s")
	panicRun := panelQueue(t, server, "What is the title of "+issue+"? panic case", "")
	panelDone(t, db, panicRun, "failed")
	if pids := panelPIDs(server); len(pids) != 1 {
		t.Fatalf("a panic in one run must keep its worker: %v", pids)
	}
	var stuck []string
	for i := range 3 {
		stuck = append(stuck, panelQueue(t, server, fmt.Sprintf("What is the title of %s? stuck case %d", issue, i), ""))
	}
	panelEventually(t, 15*time.Second, "the watchdog's worker replacement", func() bool { return len(panelPIDs(server)) >= 2 })
	if pids := panelPIDs(server); pids[0] == pids[1] {
		t.Fatalf("worker was not replaced: %v", pids)
	}
	server.call(t, http.MethodGet, "/healthz", "", http.StatusOK)
	for _, run := range stuck {
		panelDone(t, db, run, "done")
	}
}

func TestTheAgentHoldsNoSecret(t *testing.T) {
	server, db, issue := panelProcess(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "panel-fixture-token" {
			http.Error(w, "missing configured worker file key", http.StatusUnauthorized)
			return
		}
		panelAnswer(w, "Read-only control.")
	}, "")
	id := panelQueue(t, server, "What is the title of "+issue+"?", "")
	panelDone(t, db, id, "done")
	pids := panelPIDs(server)
	if len(pids) != 1 {
		t.Fatalf("expected one actual worker, got %v", pids)
	}
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pids[0]))
	if err != nil {
		t.Fatal(err)
	}
	var socket string
	for _, entry := range strings.Split(strings.TrimSuffix(string(environ), "\x00"), "\x00") {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed child environment: %q", name)
		}
		switch name {
		case "DISPATCH_AGENT_SOCKET":
			socket = value
		case "DISPATCH_TEST_HOOKS":
			if value != "1" {
				t.Error("fixture child did not have the test opt-in")
			}
		case "DISPATCH_COMMAND_BAR_MODEL_KIND", "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT", "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE", "DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT", "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE", "SSL_CERT_FILE", "DISPATCH_AGENT_SLOTS", "DISPATCH_TEST_AGENT_HOOKS", "GOMAXPROCS", "GOMEMLIMIT":
		default:
			t.Errorf("unexpected setting in worker: %s", name)
		}
	}
	if socket == "" {
		t.Fatal("no worker socket in the worker's environment")
	}
	info, err := os.Stat(filepath.Dir(socket))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("worker socket directory has mode %o", got)
	}
	for _, key := range [][]byte{nil, make([]byte, agentwire.SecretSize)} {
		client := agentwire.Client{Path: socket, Secret: key}
		_, err := client.Hello(t.Context(), agentwire.HelloRequest{Instance: "not-the-worker"})
		if refusal, ok := err.(*agentwire.Error); !ok || refusal.Code != agentwire.CodeUnauthorized {
			t.Fatalf("socket accepted a missing or wrong secret: %v", err)
		}
	}
}

// The supervised fixture shares the server's account and mount namespace.
// Reading both harmless canaries is the positive control; the separate S7a
// worker's deployed boundary check proves file isolation.
func TestS7SharedUserCanReadTheServerCanary(t *testing.T) {
	const probe = "s7-file-probe"
	const serverCanary = "server-only synthetic fixture\n"
	const workerCanary = "worker-readable synthetic fixture\n"
	const workerFile = "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE"
	if args := flag.Args(); len(args) == 2 && args[0] == probe {
		var socketSecret [agentwire.SecretSize]byte
		if _, err := io.ReadFull(os.Stdin, socketSecret[:]); err != nil {
			t.Fatalf("child was not launched with the supervisor's socket handshake: %v", err)
		}
		raw, err := os.ReadFile(os.Getenv(workerFile))
		if err != nil || string(raw) != workerCanary {
			t.Fatalf("child did not read its configured chat file: %v", err)
		}
		t.Log("child read its configured chat canary")
		raw, err = os.ReadFile(args[1])
		if err != nil || string(raw) != serverCanary {
			t.Fatalf("child sharing the server account did not read the expected server canary: %v", err)
		}
		t.Log("child sharing the server account read the server canary (positive control)")
		return
	}

	serverFile := writeFile(t, "server-decision-canary", serverCanary)
	chatFile := writeFile(t, "worker-chat-canary", workerCanary)
	values := panelModelEnvironment("https://chat.example", chatFile)
	values["DISPATCH_DECISION_MODEL_TOKEN_FILE"] = serverFile
	cfg := resolveWith(t, decisionEnvironment(values))
	if cfg.Decision.TokenFile != serverFile || cfg.Writing.CommandBarModel.KeyFile != chatFile {
		t.Fatal("boot did not bind the two fixture files to separate providers")
	}
	if raw, err := os.ReadFile(cfg.Decision.TokenFile); err != nil || string(raw) != serverCanary {
		t.Fatalf("server-side control did not read its configured decision file: %v", err)
	}
	limits := agentLimits(0)
	supervisor := &agentSupervisor{
		end:      panelFileProbeEnd{},
		command:  []string{dispatchCopy(t), "-test.run=^TestS7SharedUserCanReadTheServerCanary$", "-test.v", "--", probe, serverFile},
		env:      agentEnvironment(cfg.Writing.CommandBarModel, filepath.Join(t.TempDir(), "agent.sock"), limits, "", agentTestHooks{}),
		limits:   limits,
		stopping: make(chan struct{}),
		slots:    limits.Slots,
	}
	cmd, err := supervisor.start()
	if err != nil {
		t.Fatal(err)
	}
	defer supervisor.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("supervised shared-user file control failed: %v", err)
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("supervised child never reported its disk probe")
	}
}

type panelFileProbeEnd struct{ agentEnd }

func (panelFileProbeEnd) Secret() []byte { return make([]byte, agentwire.SecretSize) }
