//go:build multiprocess

package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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
	env := map[string]string{
		"DISPATCH_ANSWERER": "endpoint", "DISPATCH_CHAT_ENDPOINT": provider.URL,
		"DISPATCH_CHAT_MODEL": "panel-fixture", "DISPATCH_CHAT_TOKEN_FILE": writeFile(t, "panel-token", "panel-fixture-token\n"),
		"DISPATCH_CHAT_TOKENS_PER_MINUTE": "1000000", "SSL_CERT_FILE": writeFile(t, "panel-ca", string(cert)),
		"DISPATCH_TEST_AGENT_HOOKS": "1", "DISPATCH_TEST_AGENT_WATCHDOG": watchdog,
	}
	server := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{Env: env})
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

func panelChunk(w http.ResponseWriter, delta map[string]string, end any) {
	data, _ := json.Marshal(map[string]any{"id": "panel-fixture", "object": "chat.completion.chunk", "model": "panel-fixture", "created": 1,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": end}}})
	fmt.Fprintf(w, "data: %s\n\n", data)
	_ = http.NewResponseController(w).Flush()
}

func panelAnswer(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	panelChunk(w, map[string]string{"role": "assistant", "content": text}, nil)
	panelChunk(w, nil, "stop")
	fmt.Fprint(w, "data: [DONE]\n\n")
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
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	server, db, issue := panelProcess(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 {
			panelAnswer(w, "Second run finished independently.")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		panelChunk(w, map[string]string{"role": "assistant", "content": "Incomplete first reply"}, nil)
		close(started)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-release:
		}
	}, "")
	first := panelQueue(t, server, "What is the title of "+issue+"?", "")
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker never opened a prose stream")
	}
	// The control has no stop and must not cancel its active stream.
	select {
	case <-cancelled:
		t.Fatal("the open stream cancelled before Stop")
	default:
	}
	server.call(t, http.MethodPut, panelRuns+"/"+first+"/state", `{"state":"stopped"}`, http.StatusOK)
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("Stop did not cancel the provider stream within one second")
	}
	panelDone(t, db, first, "stopped")
	second := panelQueue(t, server, "What is the title of "+issue+" again?", first)
	panelDone(t, db, second, "done")
	var used int
	if err := db.Pool.QueryRow(t.Context(), `select (budget_used->>'calls')::int from going_runs where id=$1::uuid`, second).Scan(&used); err != nil || used != 1 || calls.Load() != 2 {
		t.Fatalf("follow-up spent %d model calls, provider received %d total: %v", used, calls.Load(), err)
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
	server, db, issue := panelProcess(t, func(w http.ResponseWriter, r *http.Request) { panelAnswer(w, "Read-only control.") }, "")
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
		case "DISPATCH_ANSWERER", "DISPATCH_CHAT_ENDPOINT", "DISPATCH_CHAT_TOKEN_FILE", "DISPATCH_CHAT_MODEL", "DISPATCH_CHAT_TOKENS_PER_MINUTE", "SSL_CERT_FILE", "DISPATCH_AGENT_SLOTS", "DISPATCH_TEST_AGENT_HOOKS", "GOMAXPROCS", "GOMEMLIMIT":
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
