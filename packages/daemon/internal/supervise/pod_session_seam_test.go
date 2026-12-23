package supervise

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// seamWrite is one registration request the stub broker received.
type seamWrite struct {
	session    string
	thumbprint string
	generation int64
}

type seamRow struct {
	thumbprint string
	generation int64
}

// seamBroker serves both pod-session registration and key-bound exchange trades so machine-seam
// tests verify actual broker-bound-key trade outcomes rather than mock echoes.
type seamBroker struct {
	t   *testing.T
	pod string

	mu          sync.Mutex
	rows        map[string]seamRow
	writes      []seamWrite
	status      map[string]int
	holdSession string
	holdNext    bool
	held        chan struct{}
	release     chan struct{}
}

func newSeamBroker(t *testing.T, pod string) *seamBroker {
	t.Helper()
	return &seamBroker{
		t:      t,
		pod:    pod,
		rows:   map[string]seamRow{},
		status: map[string]int{},
	}
}

func (b *seamBroker) seedRow(sess, thumbprint string, generation int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rows[sess] = seamRow{thumbprint: thumbprint, generation: generation}
}

func (b *seamBroker) setStatus(sess string, code int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status[sess] = code
}

func (b *seamBroker) writesFor(sess string) []seamWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	var matched []seamWrite
	for _, w := range b.writes {
		if w.session == sess {
			matched = append(matched, w)
		}
	}
	return matched
}

func (b *seamBroker) armHold(sess string) (held <-chan struct{}, release func()) {
	heldCh := make(chan struct{})
	relCh := make(chan struct{})
	rel := sync.OnceFunc(func() { close(relCh) })
	b.t.Cleanup(rel)
	b.mu.Lock()
	b.holdSession = sess
	b.holdNext = true
	b.held = heldCh
	b.release = relCh
	b.mu.Unlock()
	return heldCh, rel
}

func (b *seamBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/oauth/exchange/pod-sessions":
		var body struct {
			Session    string `json:"session"`
			Thumbprint string `json:"thumbprint"`
			Generation int64  `json:"generation"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			if r.Context().Err() == nil {
				b.t.Errorf("registration body decode: %v", err)
			}
			return
		}
		b.mu.Lock()
		b.writes = append(b.writes, seamWrite{session: body.Session, thumbprint: body.Thumbprint, generation: body.Generation})
		var heldCh, relCh chan struct{}
		if b.holdNext && (b.holdSession == "" || b.holdSession == body.Session) {
			b.holdNext = false
			heldCh, relCh = b.held, b.release
		}
		b.mu.Unlock()
		if heldCh != nil {
			close(heldCh)
			<-relCh
		}
		if r.Context().Err() != nil {
			return
		}
		b.mu.Lock()
		code := b.status[body.Session]
		if code == 0 {
			code = http.StatusOK
		}
		var row seamRow
		if code == http.StatusOK {
			prev, exists := b.rows[body.Session]
			if !exists || body.Generation >= prev.generation {
				row = seamRow{thumbprint: body.Thumbprint, generation: body.Generation}
				b.rows[body.Session] = row
			} else {
				row = prev
			}
		}
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if code != http.StatusOK {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "DATABASE", "error": "temporarily unavailable"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"pod_uid":    b.pod,
			"session":    body.Session,
			"thumbprint": row.thumbprint,
			"generation": row.generation,
			"expires_at": epoch.Add(24 * time.Hour),
		})
	case "/v1/oauth/exchange":
		var body struct {
			PodUID     string `json:"pod_uid"`
			Session    string `json:"session"`
			Thumbprint string `json:"thumbprint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			b.t.Errorf("trade body decode: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		row, ok := b.rows[body.Session]
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !ok || body.PodUID != b.pod {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "POD_SESSION_NOT_REGISTERED", "error": "pod session not registered"})
			return
		}
		if row.thumbprint != body.Thumbprint {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "KEY_MISMATCH", "error": "session is bound to another key"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "traded-" + body.Session})
	default:
		http.NotFound(w, r)
	}
}

func (b *seamBroker) trade(serverURL string, client *http.Client, sess, thumbprint string) (int, string) {
	b.t.Helper()
	payload, err := json.Marshal(map[string]string{
		"pod_uid":    b.pod,
		"session":    sess,
		"thumbprint": thumbprint,
	})
	if err != nil {
		b.t.Fatalf("encode trade: %v", err)
	}
	resp, err := client.Post(serverURL+"/v1/oauth/exchange", "application/json", bytes.NewReader(payload))
	if err != nil {
		b.t.Fatalf("post trade: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("read trade response: %v", err)
	}
	return resp.StatusCode, string(raw)
}

// seamRig wires a real supervise.Machine to cipher.Client through clientRegistrar and renewalTimers.
type seamRig struct {
	t         *testing.T
	pod       string
	broker    *seamBroker
	server    *httptest.Server
	tokenFile string
	h         *harness
	secrets   *fakeEnroller
	timers    *renewalTimers
	client    *cipher.Client
	records   *logRecords
}

func newSeamRig(t *testing.T, pod string) *seamRig {
	t.Helper()
	broker := newSeamBroker(t, pod)
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	secrets := h.withSecrets()
	rig := &seamRig{
		t:         t,
		pod:       pod,
		broker:    broker,
		server:    server,
		tokenFile: tokenFile,
		h:         h,
		secrets:   secrets,
	}
	t.Cleanup(func() {
		rig.h.shutdown()
		if rig.h.m != nil {
			testwait.Returns(t, "the machine's decisions in flight to end", rig.h.m.Wait)
		}
	})
	rig.wireClient()
	rig.h.start(rig.h.store.load(rig.h.token))
	return rig
}

func (r *seamRig) wireClient() {
	r.records = &logRecords{}
	clientLog := slog.New(logRecorder{
		Handler: slog.NewTextHandler(io.Discard, nil),
		records: r.records,
	})
	r.timers = &renewalTimers{clock: r.h.clock}
	r.client = &cipher.Client{URL: r.server.URL, HTTP: r.server.Client(), TokenFile: r.tokenFile, Log: clientLog}
	r.h.deps.Registrar = clientRegistrar{client: r.client, timers: r.timers}
}

func (r *seamRig) inPod(generation uint64) fake.SpawnResult {
	return fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: r.h.token, Incarnation: runtime.SandboxIncarnation(r.pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: r.pod, Container: "roles", Generation: generation},
	}}
}

func (r *seamRig) hello(thumbprint string) error {
	tok := podToken(r.h.clock.Now().Add(time.Hour))
	r.h.conn.SetAgentSecretsToken(tok)
	r.h.conns.Register(r.h.token, r.h.conn)
	return r.h.handle(StreamHello{
		Claim:        r.h.token,
		Generation:   r.h.generation(),
		AgentSecrets: &AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: tok},
	})
}

// fillQueue spends the client's burst of 1 and queues queued additional writes behind it.
func (r *seamRig) fillQueue(queued int) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	tok := podToken(r.h.clock.Now().Add(time.Hour))
	for i := range queued + 1 {
		stop, err := r.client.KeepPodSession(ctx, cipher.PodSessionRenewal{
			PodUID:     r.pod,
			Session:    fmt.Sprintf("ses_queue_%03d", i),
			Thumbprint: fmt.Sprintf("queue-key-%03d", i),
			Generation: 1,
			Token:      func(context.Context) (string, error) { return tok, nil },
			After:      r.timers.after,
			Now:        r.timers.now,
			Bound:      time.Second,
		})
		if err != nil {
			r.t.Fatalf("fill registration queue %d: %v", i, err)
		}
		r.t.Cleanup(stop)
	}
}

// restart ends the previous daemon's context and machine, then rebuilds a fresh client, timer
// wheel, and machine from the stored claim.
func (r *seamRig) restart() {
	r.t.Helper()
	r.h.shutdown()
	if r.h.m != nil {
		testwait.Returns(r.t, "the previous machine's decisions in flight to end", r.h.m.Wait)
	}
	r.h.ctx, r.h.cancel = context.WithCancel(context.Background())
	r.t.Cleanup(r.h.cancel)
	r.h.clock.dropAll()
	r.wireClient()
	r.h.start(r.h.store.load(r.h.token))
}

// restore writes c to the store and starts a fresh daemon over it.
func (r *seamRig) restore(c Claim) {
	r.t.Helper()
	if _, err := r.h.store.PutClaim(context.Background(), c); err != nil {
		r.t.Fatalf("seed stored claim: %v", err)
	}
	r.restart()
}

func (r *seamRig) recordsFor(message, sess string) []loggedRecord {
	var matched []loggedRecord
	for _, rec := range r.records.of(message) {
		if v, ok := rec.attr("session"); ok && v.String() == sess {
			matched = append(matched, rec)
		}
	}
	return matched
}

func wantRecordAttr(t *testing.T, rec loggedRecord, key, want string) {
	t.Helper()
	v, ok := rec.attr(key)
	if !ok {
		t.Fatalf("log %q lacks attribute %q (attrs %v)", rec.message, key, rec.attrs)
	}
	if got := v.String(); got != want {
		t.Fatalf("log %q attribute %s = %q, want %q", rec.message, key, got, want)
	}
}
