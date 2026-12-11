//go:build hotreadsprocess

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pendingHop struct {
	Destination string          `json:"destination"`
	Query       string          `json:"query"`
	Status      int             `json:"status"`
	Answer      json.RawMessage `json:"answer,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// This is an HTTP request router, not a broker implementation. Every successful
// pending answer is read from the selected actual process, byte for byte. Choosing
// on each HTTP request makes head-first/base-next deterministic under keep-alive.
// The only generated responses are declared transport faults, never pending rows.
// Its fixture control is loopback-only and exists only in this tagged driver.
// Neither credentials nor unrestricted logs enter the captured hops.
type pendingFront struct {
	mu                               sync.Mutex
	server                           *httptest.Server
	head, base, fake, mode, dispatch string
	hops                             []pendingHop
	entered                          chan struct{}
	browser                          bool
}

func pendingNewFront(t *testing.T) *pendingFront {
	t.Helper()
	front := &pendingFront{mode: "head"}
	front.server = httptest.NewServer(http.HandlerFunc(front.serve))
	t.Cleanup(front.server.Close)
	return front
}

func (f *pendingFront) selectMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.hops, f.entered = mode, nil, make(chan struct{}, 1)
}

func (f *pendingFront) observations() []pendingHop {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pendingHop(nil), f.hops...)
}

func (f *pendingFront) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/__pending/") {
		f.control(w, r)
		return
	}
	f.mu.Lock()
	mode, destination, after, entered := f.mode, f.head, r.URL.Query().Get("after"), f.entered
	if mode == "base" || mode == "mixed" && after != "" {
		destination = f.base
	}
	if mode == "fake" {
		destination = f.fake
	}
	f.mu.Unlock()
	query := r.URL.Query()
	// Dispatch's dev account is alice; the broker authenticates Workspace email.
	if query.Get("approver") == "alice" {
		query.Set("approver", "alice@example.com")
	}
	if query.Get("approver") == "bob" {
		query.Set("approver", "bob@example.com")
	}
	hop := pendingHop{Destination: destination, Query: query.Encode()}
	if r.URL.Path == "/v1/pending" && after != "" && (mode == "failure" || mode == "cancel") {
		if mode == "cancel" {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			hop.Error = "caller cancelled continuation"
		} else {
			hop.Status = 503
			hop.Error = "declared later-page transport failure"
		}
		f.record(r, hop)
		if mode == "failure" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "DECLARED_PAGE_FAILURE", "error": hop.Error})
		}
		return
	}
	if destination == "" {
		http.Error(w, "actual broker not ready", 503)
		return
	}
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, destination+r.URL.Path+"?"+query.Encode(), r.Body)
	if err != nil {
		http.Error(w, "upstream request", 502)
		return
	}
	upstream.Header = r.Header.Clone()
	response, err := http.DefaultClient.Do(upstream)
	if err != nil {
		hop.Error = "upstream transport failed"
		f.record(r, hop)
		http.Error(w, hop.Error, 502)
	} else {
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		hop.Status = response.StatusCode
		if readErr != nil {
			hop.Error = "upstream body failed"
			f.record(r, hop)
			http.Error(w, hop.Error, 502)
		} else {
			if r.URL.Path == "/v1/pending" && json.Valid(body) {
				hop.Answer = body
			}
			// Record the completed upstream response before the caller can finish
			// reading it, independent of chunking, buffering or Content-Length.
			f.record(r, hop)
			for name, values := range response.Header {
				if name == "Set-Cookie" {
					continue
				}
				for _, value := range values {
					w.Header().Add(name, value)
				}
			}
			w.WriteHeader(response.StatusCode)
			_, _ = w.Write(body)
		}
	}
}

func (f *pendingFront) record(r *http.Request, hop pendingHop) {
	if r.URL.Path != "/v1/pending" {
		return
	}
	f.mu.Lock()
	f.hops = append(f.hops, hop)
	f.mu.Unlock()
}

func (f *pendingFront) control(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	enabled := f.browser
	f.mu.Unlock()
	if !enabled {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/__pending/identity" {
		w.Header().Set("Content-Type", "application/json")
		f.mu.Lock()
		broker, dispatch := f.head, f.dispatch
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"driver": "hotreadsprocess", "owns_stack": true, "broker_url": broker, "dispatch_url": dispatch})
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/__pending/transport" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Transport string `json:"transport"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Transport != "real" && body.Transport != "fake" {
		http.Error(w, "transport must be fake or real", 400)
		return
	}
	mode := body.Transport
	if mode == "real" {
		mode = "head"
	}
	f.selectMode(mode)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func pendingStopGroup(t *testing.T, p *cmdtest.Process, cmd *exec.Cmd, unjudged *bool) {
	t.Helper()
	t.Cleanup(func() {
		select {
		case <-p.Exited:
			*unjudged = true
			t.Error("owned process exited before driver teardown; unjudged")
			return
		default:
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-p.Exited:
		case <-time.After(stopGrace):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-p.Exited
			*unjudged = true
			t.Error("process group needed SIGKILL; teardown is unjudged")
		}
	})
}

func pendingProcEnv(t *testing.T, pid string) map[string]string {
	t.Helper()
	if _, err := strconv.Atoi(pid); err != nil {
		t.Fatal("invalid owned process pid")
	}
	raw, err := os.ReadFile("/proc/" + pid + "/environ")
	if err != nil {
		t.Fatal("cannot inspect owned process environment")
	}
	values := map[string]string{}
	for _, entry := range strings.Split(string(raw), "\x00") {
		if k, v, ok := strings.Cut(entry, "="); ok {
			values[k] = v
		}
	}
	return values
}

type pendingStack struct {
	root, inputs           string
	exports                map[string]string
	pendingURL             string
	brokerEnv, dispatchEnv map[string]string
	front                  *pendingFront
	groups                 *pendingGroupStand
	unjudged               *bool
	store                  *store.Store
}

func pendingStartStack(t *testing.T, root, inputs string, front *pendingFront, unjudged *bool) *pendingStack {
	t.Helper()
	admin := os.Getenv("PENDING_POSTGRES_URL")
	if admin == "" {
		t.Fatal("PENDING_POSTGRES_URL must name a disposable PostgreSQL server with database-creation permission")
	}
	groupStand := pendingGroups(t)
	work := t.TempDir()
	cmd := exec.Command("bash", filepath.Join(root, "packages/envoy/scripts/dev-stack.sh"), "--pending-proof", "--binaries", filepath.Join(inputs, "bin"))
	cmd.Dir, cmd.SysProcAttr = filepath.Join(root, "packages/envoy"), &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(append(pendingEnv(t), groupStand.env...), "TMPDIR="+work, "LEGION_TEST_PG_DSN="+admin, "DEV_STACK_PENDING_RELAY_URL="+front.server.URL)
	process := cmdtest.Start(t, "actual pending dev-stack", cmd)
	pendingStopGroup(t, process, cmd, unjudged)
	startCtx, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, time.Minute, time.Second))
	defer cancel()
	exports := testwait.Until(t, "owned dev-stack ready without a substituted process", func() (map[string]string, bool) {
		text := process.Output.String()
		for line := range strings.Lines(text) {
			if strings.HasPrefix(line, "dev-stack: broker ") {
				front.mu.Lock()
				front.head = strings.TrimSpace(strings.TrimPrefix(line, "dev-stack: broker "))
				front.mu.Unlock()
			}
		}
		select {
		case <-process.Exited:
			t.Fatal("dev-stack failed before ready (unjudged; private child log not retained)")
		default:
		}
		values, ready, err := ciphertest.RigBannerExports(startCtx, filepath.Join(root, "packages/envoy/scripts"), work, "DEV_STACK_BANNER", text)
		if err != nil {
			t.Fatal("owned dev-stack banner could not be read (unjudged): ", err)
		}
		return values, ready
	})
	for _, name := range []string{"AGENT_SECRETS_URL", "AGENT_SECRETS_ACCOUNT_TOKEN_FILE", "DEV_STACK_BROKER_PID", "DEV_STACK_DISPATCH_PID", "DISPATCH_URL", "DEV_STACK_DIR"} {
		if exports[name] == "" {
			t.Fatal("missing owned dev-stack export: ", name)
		}
	}
	stack := &pendingStack{root: root, inputs: inputs, exports: exports, pendingURL: exports["AGENT_SECRETS_URL"], front: front, groups: groupStand, unjudged: unjudged,
		brokerEnv: pendingProcEnv(t, exports["DEV_STACK_BROKER_PID"]), dispatchEnv: pendingProcEnv(t, exports["DEV_STACK_DISPATCH_PID"])}
	for name, pid := range map[string]string{"broker": exports["DEV_STACK_BROKER_PID"], "dispatch": exports["DEV_STACK_DISPATCH_PID"]} {
		actual, err := os.Readlink("/proc/" + pid + "/exe")
		if err != nil || pendingDigest(t, actual) != pendingDigest(t, filepath.Join(inputs, "bin", name)) {
			t.Fatal("harness did not execute supplied ", name)
		}
	}
	// The harness is authoritative for DSNs. Never take a session/live DSN or run
	// a second schema/bootstrap implementation. Store.Open only opens its migrated DB.
	st, err := store.Open(t.Context(), stack.brokerEnv["BROKER_DATABASE_URL"])
	if err != nil {
		t.Fatal("open isolated owned broker database")
	}
	stack.store = st
	front.mu.Lock()
	front.dispatch = exports["DISPATCH_URL"]
	front.mu.Unlock()
	t.Cleanup(st.Close)
	return stack
}

func pendingExtraBroker(t *testing.T, stack *pendingStack, binary string, access ...string) string {
	t.Helper()
	// Reuse check-stack's readiness/log readers and exec-env's exact environment
	// copy. Only a scoped visibility broker adds the two access settings, through
	// this shell's private environment rather than process arguments.
	// A no-proxy broker is ready at its API, not an airlock readiness line.
	body := `. "$1/lib/exec-env.sh"; . "$1/lib/check-stack.sh"
access=()
for name in BROKER_PROJECT_ACCESS_URL BROKER_PROJECT_ACCESS_TOKEN_FILE; do
  if [[ -v $name ]]; then access+=("$name=${!name}"); fi
done
broker_env_of "$2" BROKER_LISTEN_ADDR=127.0.0.1:0 BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 "BROKER_PUBLIC_URL=$3" "${access[@]}"
with_broker_env "$4"`
	cmd := exec.Command("bash", "-c", body, "pending-extra", filepath.Join(stack.root, "packages/envoy/scripts"), stack.exports["DEV_STACK_BROKER_PID"], stack.exports["AGENT_SECRETS_URL"], binary)
	cmd.Dir, cmd.Env, cmd.SysProcAttr = filepath.Join(stack.root, "packages/envoy"), append(pendingEnv(t), access...), &syscall.SysProcAttr{Setpgid: true}
	process := cmdtest.Start(t, "actual extra broker", cmd)
	pendingStopGroup(t, process, cmd, stack.unjudged)
	log := filepath.Join(t.TempDir(), "broker.log")
	return testwait.Until(t, "extra broker's actual API listener", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatal("extra broker failed to start (unjudged)")
		default:
		}
		if err := os.WriteFile(log, []byte(process.Output.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		reader := exec.Command("bash", "-c", `. "$1/lib/check-stack.sh"; logged_addr 'broker listening' "$2"`, "pending-address", filepath.Join(stack.root, "packages/envoy/scripts"), log)
		reader.Dir, reader.Env = stack.root, pendingEnv(t)
		out, err := reader.Output()
		address := strings.TrimSpace(string(out))
		if err != nil || address == "" {
			return "", false
		}
		actual, err := os.Readlink("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/exe")
		values := pendingProcEnv(t, strconv.Itoa(cmd.Process.Pid))
		if err != nil || pendingDigest(t, actual) != pendingDigest(t, binary) || values["BROKER_DATABASE_URL"] != stack.brokerEnv["BROKER_DATABASE_URL"] || values["BROKER_PUBLIC_URL"] != stack.exports["AGENT_SECRETS_URL"] {
			t.Fatal("extra executable/database/public-audience identity mismatch")
		}
		expected := map[string]string{
			"BROKER_PROJECT_ACCESS_URL":        stack.brokerEnv["BROKER_PROJECT_ACCESS_URL"],
			"BROKER_PROJECT_ACCESS_TOKEN_FILE": stack.brokerEnv["BROKER_PROJECT_ACCESS_TOKEN_FILE"],
		}
		for _, setting := range access {
			name, value, _ := strings.Cut(setting, "=")
			expected[name] = value
		}
		for name, value := range expected {
			actual, present := values[name]
			if actual != value || present != (value != "") {
				t.Fatal("extra broker project-access configuration mismatch")
			}
		}
		return "http://" + address, true
	})
}

func pendingFetch(ctx context.Context, client *http.Client, method, target, token string, body io.Reader) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	return response.StatusCode, raw, err
}

func pendingToken(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read private ephemeral account input")
	}
	return strings.TrimSpace(string(raw))
}

func pendingDirect(t *testing.T, stack *pendingStack, query string) (int, wire.PendingResponse, []byte) {
	t.Helper()
	status, raw, err := pendingFetch(t.Context(), http.DefaultClient, "GET", stack.pendingURL+"/v1/pending?"+query, pendingToken(t, stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]), nil)
	var response wire.PendingResponse
	if err != nil || status == 200 && json.Unmarshal(raw, &response) != nil {
		t.Fatal("actual pending response transport/JSON failed")
	}
	return status, response, raw
}

func pendingQuery(approver string, states []string, limit string) string {
	q := url.Values{"approver": {approver}}
	if states != nil {
		q["state"] = states
	}
	if limit != "" {
		q.Set("limit", limit)
	}
	return q.Encode()
}

func pendingIDs(entries []wire.PendingEntry) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.RecordID
	}
	return ids
}

func pendingSame(entries []wire.PendingEntry, expected []string, origin string, ordered bool) bool {
	ids := pendingIDs(entries)
	if !ordered {
		slices.Sort(ids)
		expected = append([]string(nil), expected...)
		slices.Sort(expected)
	}
	if len(ids) != len(expected) {
		return false
	}
	for i, id := range ids {
		if id != expected[i] {
			return false
		}
	}
	for _, entry := range entries {
		if entry.ApproveURL != origin+"/approve/"+entry.RecordID {
			return false
		}
	}
	return true
}

// Only the digest leaves this function. Canonical request signatures and full
// database rows are private ephemeral read inputs, never evidence artifacts.
func pendingFrozen(t *testing.T, stack *pendingStack, ids []string) string {
	t.Helper()
	var raw string
	err := stack.store.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_object(
		'record',to_jsonb(cr),'request',to_jsonb(r),'secrets',
		(select jsonb_agg(to_jsonb(s) order by to_jsonb(s)::text) from request_secrets s where s.request_id=r.id)
	) order by cr.id)::text,'[]')
	from credential_requests cr join requests r on r.record_id=cr.id where cr.id=any($1::text[])`, ids).Scan(&raw)
	if err != nil {
		t.Fatal("read frozen canonical corpus digest")
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
