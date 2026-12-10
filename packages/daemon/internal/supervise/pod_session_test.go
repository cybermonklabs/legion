package supervise

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// holdingBroker is POST /v1/oauth/exchange/pod-sessions as a server serves it, with the pod
// and session the test registers: each write is committed, its thumbprint becoming the row's
// binding, and then answered. When holdNext is set, the next write is held open until release
// closes, and committed then — whether or not the caller is still waiting, as a server that
// received a write commits it — and committed closes once it has been.
type holdingBroker struct {
	t         *testing.T
	pod       string
	held      chan struct{}
	release   chan struct{}
	committed chan struct{}

	mu       sync.Mutex
	holdNext bool
	events   []string
	row      string
}

func (b *holdingBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session, Thumbprint string
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		b.t.Errorf("the registration's body does not decode: %v", err)
	}
	b.mu.Lock()
	hold := b.holdNext
	b.holdNext = false
	b.events = append(b.events, "received "+body.Thumbprint)
	b.mu.Unlock()
	if hold {
		close(b.held)
		<-b.release
	}
	b.mu.Lock()
	b.row = body.Thumbprint
	b.events = append(b.events, "answered "+body.Thumbprint)
	b.mu.Unlock()
	if hold {
		close(b.committed)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"pod_uid": b.pod, "session": body.Session, "thumbprint": body.Thumbprint, "expires_at": epoch.Add(24 * time.Hour),
	})
}

func (b *holdingBroker) seen() ([]string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.events), b.row
}

// renewalTimers is the clock the registrations renew by, fired by hand: firing a timer advances
// the shared machine clock to that timer's due moment without firing unrelated machine timers,
// so the client's limiter sees the elapsed wait.
type renewalTimers struct {
	clock   *fakeClock
	mu      sync.Mutex
	pending []*renewalTimer
}

type renewalTimer struct {
	at    time.Time
	order int
	f     func()
	done  bool
}

func (r *renewalTimers) now() time.Time {
	if r.clock != nil {
		return r.clock.Now()
	}
	return epoch
}

func (r *renewalTimers) after(d time.Duration, f func()) func() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	timer := &renewalTimer{at: r.now().Add(d), order: len(r.pending), f: f}
	r.pending = append(r.pending, timer)
	return func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		stopped := !timer.done
		timer.done = true
		return stopped
	}
}

// fire runs the earliest timer neither fired nor stopped.
func (r *renewalTimers) fire() {
	_ = r.fireOne()
}

func (r *renewalTimers) fireOne() bool {
	r.mu.Lock()
	var next *renewalTimer
	for _, timer := range r.pending {
		if timer.done {
			continue
		}
		if next == nil || timer.at.Before(next.at) || (timer.at.Equal(next.at) && timer.order < next.order) {
			next = timer
		}
	}
	if next == nil {
		r.mu.Unlock()
		return false
	}
	next.done = true
	at := next.at
	r.mu.Unlock()
	if r.clock != nil {
		r.clock.setNow(at)
	}
	next.f()
	return true
}

func (r *renewalTimers) fireNextBefore(cutoff time.Time) bool {
	r.mu.Lock()
	var next *renewalTimer
	for _, timer := range r.pending {
		if timer.done || !timer.at.Before(cutoff) {
			continue
		}
		if next == nil || timer.at.Before(next.at) || (timer.at.Equal(next.at) && timer.order < next.order) {
			next = timer
		}
	}
	if next == nil {
		r.mu.Unlock()
		return false
	}
	next.done = true
	at := next.at
	r.mu.Unlock()
	if r.clock != nil {
		r.clock.setNow(at)
	}
	next.f()
	return true
}

func (r *renewalTimers) armedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, timer := range r.pending {
		if !timer.done {
			n++
		}
	}
	return n
}

// clientRegistrar is the daemon's Registrar over the agent-secrets client's own renewer, as the
// daemon's adapter wires it, on the test's renewal timers.
type clientRegistrar struct {
	client *cipher.Client
	timers *renewalTimers
}

func (c clientRegistrar) KeepPodSession(ctx context.Context, s PodSession) (func(), error) {
	var latest func() int64
	if s.Latest != nil {
		latest = func() int64 { return int64(s.Latest()) }
	}
	return c.client.KeepPodSession(ctx, cipher.PodSessionRenewal{
		PodUID: s.PodUID, Session: s.Session, Thumbprint: s.Thumbprint, Generation: int64(s.Generation), Latest: latest,
		Binding: s.Binding, Taken: s.Taken, Token: s.Token, After: c.timers.after, Now: s.Now, Bound: s.Bound,
	})
}

func (c clientRegistrar) ReleasePodSessions(ctx context.Context, names []string) error {
	return c.client.ReleasePodSessions(ctx, names)
}

// TestANewIncarnationsFirstWriteFollowsTheOldOnesLastWrite: a role relaunched in its pod (a new
// generation, so a new incarnation, with a new key) registers its session again with the new
// hello's thumbprint. The old incarnation's renewal may be in flight when the old process is let
// go: its write is not cancelled but waited for, so the broker answers it before the new
// incarnation's first write is sent, and the row ends bound to the new key. Were the old write
// only cancelled, the server would still commit it when it got to it, after the new write, and
// put the old key back on the row until the next renewal six hours on.
func TestANewIncarnationsFirstWriteFollowsTheOldOnesLastWrite(t *testing.T) {
	const (
		pod    = "pod-uid-9"
		oldKey = "old-incarnation-key-thumbprint-aaaaaaaaaaaa"
		newKey = "new-incarnation-key-thumbprint-bbbbbbbbbbbb"
	)
	broker := &holdingBroker{t: t, pod: pod, held: make(chan struct{}), release: make(chan struct{}), committed: make(chan struct{})}
	server := httptest.NewServer(broker)
	defer server.Close()
	released := sync.OnceFunc(func() { close(broker.release) })
	defer released()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t)
	h.withSecrets()
	timers := &renewalTimers{clock: h.clock}
	h.deps.Registrar = clientRegistrar{client: &cipher.Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile}, timers: timers}
	h.start(h.store.load(h.token))
	h.conn.SetAgentSecretsToken(testIdentity.PodToken)
	inPod := func(generation uint64) fake.SpawnResult {
		return fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation(pod, generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: generation},
		}}
	}
	hello := func(thumbprint string) error {
		h.conns.Register(h.token, h.conn)
		return h.handle(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: testIdentity.PodToken}})
	}

	h.rt.ScriptSpawn(inPod(1))
	h.launch()
	if err := hello(oldKey); err != nil {
		t.Fatal(err)
	}
	h.register()
	h.ready()
	if events, row := broker.seen(); row != oldKey {
		t.Fatalf("after the first incarnation registered, the broker saw %v and binds %q, want %q", events, row, oldKey)
	}

	broker.mu.Lock()
	broker.holdNext = true
	broker.mu.Unlock()
	go timers.fire()
	<-broker.held

	h.rt.ScriptResume(inPod(2))
	relaunched := make(chan error, 1)
	go func() {
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); err != nil {
			relaunched <- err
			return
		}
		if err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator}); err != nil {
			relaunched <- err
			return
		}
		relaunched <- hello(newKey)
	}()
	for wait := time.Now().Add(2 * time.Second); time.Now().Before(wait); time.Sleep(10 * time.Millisecond) {
		if events, _ := broker.seen(); slices.Contains(events, "received "+newKey) {
			break
		}
	}
	released()
	if err := <-relaunched; err != nil {
		t.Fatalf("the relaunch: %v", err)
	}
	<-broker.committed

	events, row := broker.seen()
	lastOld := -1
	for i, event := range events {
		if event == "answered "+oldKey {
			lastOld = i
		}
	}
	switch first := slices.Index(events, "received "+newKey); {
	case first == -1:
		t.Fatalf("the broker saw %v: the new incarnation wrote nothing", events)
	case first < lastOld:
		t.Errorf("the broker saw %v: the new incarnation's first write arrived before the old incarnation's last write was answered", events)
	}
	if row != newKey {
		t.Fatalf("the broker's row of %s for %s ends bound to %q, want the new incarnation's key, %q (events %v)", pod, session, row, newKey, events)
	}
}

// keyRecorder is a Registrar that records the thumbprint, the generation and the claim's-current-
// generation reader of every registration a machine starts.
type keyRecorder struct {
	mu      sync.Mutex
	keys    []string
	gens    []uint64
	latests []func() uint64
}

func (r *keyRecorder) KeepPodSession(_ context.Context, s PodSession) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, s.Thumbprint)
	r.gens = append(r.gens, s.Generation)
	r.latests = append(r.latests, s.Latest)
	return func() {}, nil
}

func (*keyRecorder) ReleasePodSessions(context.Context, []string) error { return nil }

func (r *keyRecorder) registered() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.keys)
}

func (r *keyRecorder) generations() []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.gens)
}

// TestEachProcessRegistersAtItsLaunchGeneration: every registration carries the launch generation
// of the process it registers — the claim's generation, which each launch raises and stores before
// it starts the process (launchTries), and which the locator records (SandboxLocator.Generation) — so
// the broker can order two processes' writes of one (pod, session) row. A relaunch in the same pod
// registers at a higher generation than the process it replaced, and a daemon restart, which
// registers the running process again at its shim's first hello, sends that process's own
// generation again, never a lower one.
func TestEachProcessRegistersAtItsLaunchGeneration(t *testing.T) {
	const pod = "pod-uid-8"
	h := newHarness(t)
	h.withSecrets()
	recorder := &keyRecorder{}
	h.deps.Registrar = recorder
	h.start(h.store.load(h.token))
	inPod := func(generation uint64) fake.SpawnResult {
		return fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation(pod, generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: generation},
		}}
	}
	hello := func() {
		t.Helper()
		h.conns.Register(h.token, h.conn)
		h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken}})
	}

	h.rt.ScriptSpawn(inPod(1))
	h.launch()
	hello()
	h.register()
	h.ready()
	h.rt.ScriptResume(inPod(2))
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	hello()
	h.restart()
	hello()

	if got, want := h.generation(), uint64(2); got != want || h.locator().Sandbox.Generation != want {
		t.Fatalf("the claim is at generation %d, its locator at %d, want both %d: the test drives two launches", got, h.locator().Sandbox.Generation, want)
	}
	if got, want := recorder.generations(), []uint64{1, 2, 2}; !slices.Equal(got, want) {
		t.Fatalf("the session of pod %s was registered at generations %v, want %v: the first process at 1, the relaunch at 2, and the restart registering the running process again at its own 2", pod, got, want)
	}
}

// TestARegistrationReadsTheClaimsCurrentGenerationWhenItIsAnswered: a registration reads the claim's
// current generation when an answer comes back at a later one (PodSession.Latest), to tell a later
// process of this claim from a registration this daemon never made. It reads it then, not when the
// registration started: the first process's registration, asked after the relaunch, answers the
// claim's generation 2. It reads it without the machine's lock, from the view each decision
// publishes, since a renewal's answer comes back on the clock's goroutine while a decision may hold
// that lock.
func TestARegistrationReadsTheClaimsCurrentGenerationWhenItIsAnswered(t *testing.T) {
	const pod = "pod-uid-11"
	h := newHarness(t)
	h.withSecrets()
	recorder := &keyRecorder{}
	h.deps.Registrar = recorder
	h.start(h.store.load(h.token))
	inPod := func(generation uint64) fake.SpawnResult {
		return fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation(pod, generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: generation},
		}}
	}
	hello := func() {
		t.Helper()
		h.conns.Register(h.token, h.conn)
		h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken}})
	}

	h.rt.ScriptSpawn(inPod(1))
	h.launch()
	hello()
	h.register()
	h.ready()
	recorder.mu.Lock()
	first := recorder.latests[0]
	recorder.mu.Unlock()
	if first == nil {
		t.Fatal("the registration carries no reader of the claim's current generation")
	}
	if got := first(); got != 1 {
		t.Fatalf("the first process's registration reads the claim's generation as %d, want 1", got)
	}
	h.rt.ScriptResume(inPod(2))
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	if got := first(); got != 2 {
		t.Fatalf("after the relaunch the first process's registration reads the claim's generation as %d, want 2, the claim's current one", got)
	}

	// Read while a decision holds the machine's lock: it must not wait on it.
	h.m.mu.Lock()
	read := make(chan uint64, 1)
	go func() { read <- first() }()
	select {
	case got := <-read:
		if got != 2 {
			t.Errorf("read under a held lock, the claim's generation is %d, want 2", got)
		}
	case <-time.After(time.Second):
		t.Error("reading the claim's current generation waited on the machine's lock")
	}
	h.m.mu.Unlock()
}

// TestARegistrationKeepsTheKeyItsProcessFirstHelloNamed: a registration's thumbprint is pinned at
// the first hello of its process (incarnation) that names one. A later hello of the same process
// naming another key — which only the holder of that claim's boot token can send, and which an
// honest shim, caching its thumbprint, never does — is logged naming both keys and changes no
// registration: one already made is not made again with the new key, and one made after it uses
// the first.
func TestARegistrationKeepsTheKeyItsProcessFirstHelloNamed(t *testing.T) {
	const (
		pod    = "pod-uid-7"
		first  = "first-hello-key-thumbprint-aaaaaaaaaaaaaaaa"
		second = "second-hello-key-thumbprint-bbbbbbbbbbbbbbb"
	)
	for name, registerBetween := range map[string]bool{
		"a later hello once registered":    true,
		"a later hello before registering": false,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.withSecrets()
			recorder := &keyRecorder{}
			h.deps.Registrar = recorder
			h.start(h.store.load(h.token))
			h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation(pod, 1),
				Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: 1},
			}})
			hello := func(thumbprint string) {
				t.Helper()
				h.conns.Register(h.token, h.conn)
				h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: testIdentity.PodToken}})
			}
			h.launch()
			hello(first)
			if registerBetween {
				h.register()
			}
			hello(second)
			if !registerBetween {
				h.register()
			}
			if got := recorder.registered(); !slices.Equal(got, []string{first}) {
				t.Fatalf("the session of pod %s was registered with %q, want once, with the key the process's first hello named, %s, and never with %s", pod, got, first, second)
			}
			if logged := h.logs.String(); !strings.Contains(logged, first) || !strings.Contains(logged, second) {
				t.Errorf("the later hello's other key was not logged naming both keys:\n%s", logged)
			}
		})
	}
}

// TestAHelloPinsItsKeyOnlyWhereTheMachineRegisters: the pin of a hello's key exists for the
// registration alone (ensureRegistered), so a machine with no registrar — the daemon's wiring with
// runtime.kubernetes.agent_secrets.exchange_audience unset — pins no key, and a later hello of the
// same process naming another key logs no Warn of a registration that does not exist (R9). With a
// registrar the first hello's key is pinned and the later one logged, naming both keys.
func TestAHelloPinsItsKeyOnlyWhereTheMachineRegisters(t *testing.T) {
	const (
		pod    = "pod-uid-9"
		first  = "first-hello-key-thumbprint-aaaaaaaaaaaaaaaa"
		second = "second-hello-key-thumbprint-bbbbbbbbbbbbbbb"
	)
	for name, registrar := range map[string]Registrar{
		"with no registrar": nil,
		"with a registrar":  &keyRecorder{},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.withSecrets()
			h.deps.Registrar = registrar
			h.start(h.store.load(h.token))
			incarnation := runtime.SandboxIncarnation(pod, 1)
			h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: incarnation,
				Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: 1},
			}})
			hello := func(thumbprint string) {
				t.Helper()
				h.conns.Register(h.token, h.conn)
				h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: testIdentity.PodToken}})
			}
			h.launch()
			hello(first)
			h.register()
			hello(second)

			h.m.mu.Lock()
			pinned := h.m.helloKey
			h.m.mu.Unlock()
			warned := h.logs.lines("level=WARN", second)
			if registrar == nil {
				if pinned != (helloKey{}) {
					t.Errorf("the machine with no registrar pinned %+v, want no key: no registration exists to keep one", pinned)
				}
				if len(warned) != 0 {
					t.Errorf("the machine with no registrar logged a Warn naming the later hello's key %s, want none:\n%s", second, strings.Join(warned, "\n"))
				}
				return
			}
			if want := (helloKey{incarnation: incarnation, thumbprint: first}); pinned != want {
				t.Errorf("the machine with a registrar pinned %+v, want %+v, the key the process's first hello named", pinned, want)
			}
			if len(warned) != 1 || !strings.Contains(warned[0], first) {
				t.Errorf("the machine with a registrar logged %q, want one Warn naming both the first hello's key %s and the later one's %s", warned, first, second)
			}
		})
	}
}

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
			rig.h.m.Wait()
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
		r.h.m.Wait()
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
	if err := r.h.store.PutClaim(context.Background(), c); err != nil {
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

func TestAHelloDecisionDoesNotWaitOnTheRegistrationQueue(t *testing.T) {
	const (
		pod = "pod-uid-queue-hello"
		key = "reconnecting-key-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("reconnecting hello: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("reconnecting hello sent %d extra broker writes inline, want 0 (queued behind 100 writes)", got-writesBefore)
	}
	if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
		t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
	}
	for r.timers.fireNextBefore(r.h.clock.Now().Add(time.Minute)) {
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore+1 {
		t.Fatalf("after draining queued turns, broker writes for %s = %d, want %d", session, got, writesBefore+1)
	}
}

func TestANewProcessesRegistrationIsWrittenInItsHelloDecision(t *testing.T) {
	const (
		pod    = "pod-uid-new-binding"
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(oldKey); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	r.h.rt.ScriptResume(r.inPod(2))
	r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})
	r.h.must(RequestResume{Claim: r.h.token, By: SuspendedByOperator})
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(newKey); err != nil {
		t.Fatalf("new incarnation hello: %v", err)
	}
	writes := r.broker.writesFor(session)
	if len(writes) != writesBefore+1 || writes[len(writes)-1].thumbprint != newKey {
		t.Fatalf("broker writes for %s after new incarnation hello = %+v, want inline binding write for %s", session, writes, newKey)
	}
	wantInc := runtime.SandboxIncarnation(pod, 2)
	if got := r.h.claim().PodSessionRegistered; got != wantInc {
		t.Fatalf("in-memory PodSessionRegistered = %q, want %q", got, wantInc)
	}
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != wantInc {
		t.Fatalf("stored PodSessionRegistered = %q, want %q", got, wantInc)
	}
	if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
		t.Fatalf("trade with new key after hello = %d (%s), want 200", status, body)
	}
}

func TestARestartBeforeTheFirstRegistrationIsTakenKeepsItABindingWrite(t *testing.T) {
	const (
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	t.Run("shim_connected", func(t *testing.T) {
		const pod = "pod-uid-restart-shim"
		r := newSeamRig(t, pod)
		r.h.rt.ScriptSpawn(r.inPod(1))
		r.h.launch()
		if err := r.hello(oldKey); err != nil {
			t.Fatal(err)
		}
		r.h.register()
		r.h.ready()

		r.h.rt.ScriptResume(r.inPod(2))
		r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})
		r.h.must(RequestResume{Claim: r.h.token, By: SuspendedByOperator})
		r.broker.setStatus(session, http.StatusServiceUnavailable)
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		stored := r.h.store.load(r.h.token)
		if stored.State != StateShimConnected || stored.PodSessionRegistered != runtime.SandboxIncarnation(pod, 1) {
			t.Fatalf("stored claim before restart = state %s registered %q, want shim_connected with gen 1 marker", stored.State, stored.PodSessionRegistered)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusForbidden || !strings.Contains(body, "bound to another key") {
			t.Fatalf("control trade with new key before restart = %d (%s), want 403 bound to another key", status, body)
		}

		r.broker.setStatus(session, http.StatusOK)
		r.restart()
		r.fillQueue(100)
		if err := r.hello(newKey); err != nil {
			t.Fatalf("hello after restart: %v", err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after restart hello = %d (%s), want 200", status, body)
		}
		if got, want := r.h.store.load(r.h.token).PodSessionRegistered, runtime.SandboxIncarnation(pod, 2); got != want {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, want)
		}
	})

	t.Run("registered", func(t *testing.T) {
		const pod = "pod-uid-restart-reg"
		r := newSeamRig(t, pod)
		r.broker.seedRow(session, oldKey, 0)
		r.broker.setStatus(session, http.StatusServiceUnavailable)
		r.h.rt.ScriptSpawn(r.inPod(1))
		r.h.launch()
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		r.h.register()
		stored := r.h.store.load(r.h.token)
		if stored.State != StateRegistered || stored.PodSessionRegistered != "" {
			t.Fatalf("stored claim before restart = state %s registered %q, want registered with empty marker", stored.State, stored.PodSessionRegistered)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusForbidden || !strings.Contains(body, "bound to another key") {
			t.Fatalf("control trade with new key before restart = %d (%s), want 403 bound to another key", status, body)
		}

		r.broker.setStatus(session, http.StatusOK)
		r.restart()
		r.fillQueue(100)
		if err := r.hello(newKey); err != nil {
			t.Fatalf("hello after restart: %v", err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after restart hello = %d (%s), want 200", status, body)
		}
		if got, want := r.h.store.load(r.h.token).PodSessionRegistered, runtime.SandboxIncarnation(pod, 1); got != want {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, want)
		}
	})
}

func TestARetryTakenLaterRecordsTheRegistration(t *testing.T) {
	const (
		pod = "pod-uid-retry-taken"
		key = "retry-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.broker.setStatus(session, http.StatusServiceUnavailable)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered after failed initial write = %q, want empty", got)
	}

	r.broker.setStatus(session, http.StatusOK)
	r.timers.fire()
	r.h.m.Wait()
	wantInc := runtime.SandboxIncarnation(pod, 1)
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != wantInc {
		t.Fatalf("stored PodSessionRegistered after retry succeeded = %q, want %q", got, wantInc)
	}
	r.h.ready()

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello after restart: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("re-write after recorded retry sent %d writes inline, want 0", got-writesBefore)
	}
	if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
		t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
	}
}

func TestAReconnectWhoseEnrollmentFailedIsPaced(t *testing.T) {
	const (
		pod = "pod-uid-enroll-failed"
		key = "enroll-failed-key-aaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.secrets.enrollErr = errors.New("broker enrollment down")
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	wantInc := runtime.SandboxIncarnation(pod, 1)
	stored := r.h.store.load(r.h.token)
	if stored.Enrollment != nil {
		t.Fatalf("stored Enrollment = %+v, want nil after enrollment failure", stored.Enrollment)
	}
	if stored.PodSessionRegistered != wantInc {
		t.Fatalf("stored PodSessionRegistered = %q, want %q persisted independently of enrollment", stored.PodSessionRegistered, wantInc)
	}

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello after restart: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("re-write sent %d writes inline, want 0 (paced despite missing enrollment)", got-writesBefore)
	}
	if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
		t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
	}
}

func TestAClaimWithNoRecordCountsByItsReadyTime(t *testing.T) {
	const (
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	t.Run("ready 2 hours before", func(t *testing.T) {
		const pod = "pod-uid-unrecorded-2h"
		r := newSeamRig(t, pod)
		r.h.clock.Advance(3 * time.Hour)
		inc := runtime.SandboxIncarnation(pod, 1)
		c := r.h.store.load(r.h.token)
		c.State = StateReady
		c.Generation = 1
		c.Session, c.SessionFile = session, sessionFile
		loc := r.inPod(1).Locator
		c.Locator = &loc
		c.Enrollment = &Enrollment{ID: "enr-1", Incarnation: inc}
		c.LastReady = r.h.clock.Now().Add(-2 * time.Hour)
		c.PodSessionRegistered = ""
		r.restore(c)

		r.fillQueue(100)
		writesBefore := len(r.broker.writesFor(session))
		if err := r.hello(oldKey); err != nil {
			t.Fatal(err)
		}
		if got := len(r.broker.writesFor(session)); got != writesBefore {
			t.Fatalf("ready-2h-ago claim sent %d writes inline, want 0", got-writesBefore)
		}
		if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
			t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
		}
		for r.timers.fireNextBefore(r.h.clock.Now().Add(time.Minute)) {
		}
		r.h.m.Wait()
		if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
			t.Fatalf("stored PodSessionRegistered after queued write succeeded = %q, want %q", got, inc)
		}
	})

	t.Run("ready 10 minutes before", func(t *testing.T) {
		const pod = "pod-uid-unrecorded-10m"
		r := newSeamRig(t, pod)
		r.h.clock.Advance(time.Hour)
		r.broker.seedRow(session, oldKey, 1)
		inc := runtime.SandboxIncarnation(pod, 2)
		c := r.h.store.load(r.h.token)
		c.State = StateReady
		c.Generation = 2
		c.Session, c.SessionFile = session, sessionFile
		loc := r.inPod(2).Locator
		c.Locator = &loc
		c.Enrollment = &Enrollment{ID: "enr-2", Incarnation: inc}
		c.LastReady = r.h.clock.Now().Add(-10 * time.Minute)
		c.PodSessionRegistered = ""
		r.restore(c)

		r.fillQueue(100)
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusForbidden || !strings.Contains(body, "bound to another key") {
			t.Fatalf("control trade with new key before hello = %d (%s), want 403 bound to another key", status, body)
		}
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after hello behind full queue = %d (%s), want 200", status, body)
		}
		if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, inc)
		}
	})

	t.Run("registered", func(t *testing.T) {
		const pod = "pod-uid-unrecorded-reg"
		r := newSeamRig(t, pod)
		r.h.clock.Advance(3 * time.Hour)
		r.broker.seedRow(session, oldKey, 1)
		inc := runtime.SandboxIncarnation(pod, 2)
		c := r.h.store.load(r.h.token)
		c.State = StateRegistered
		c.Generation = 2
		c.Session, c.SessionFile = session, sessionFile
		loc := r.inPod(2).Locator
		c.Locator = &loc
		c.LastReady = r.h.clock.Now().Add(-2 * time.Hour)
		c.PodSessionRegistered = ""
		r.restore(c)

		r.fillQueue(100)
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after registered hello = %d (%s), want 200", status, body)
		}
		if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, inc)
		}
	})
}

func TestAnUnmarkedNonbindingWriteStoppedBeforePersistenceFallsBackSafelyOnRestart(t *testing.T) {
	const (
		pod = "pod-uid-unmarked-unpersisted"
		key = "unmarked-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.clock.Advance(3 * time.Hour)
	inc := runtime.SandboxIncarnation(pod, 1)
	c := r.h.store.load(r.h.token)
	c.State = StateReady
	c.Generation = 1
	c.Session, c.SessionFile = session, sessionFile
	loc := r.inPod(1).Locator
	c.Locator = &loc
	c.Enrollment = &Enrollment{ID: "enr-1", Incarnation: inc}
	c.LastReady = r.h.clock.Now().Add(-2 * time.Hour)
	c.PodSessionRegistered = ""
	r.restore(c)

	// Prevent the async Taken event from persisting before restart, modelling a stop before save.
	r.h.store.fail("PutClaim", errors.New("store closed before event persistence"))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello with empty queue: %v", err)
	}
	r.h.m.Wait()
	failures := r.h.records.of("supervise: recording the pod-session registration")
	if len(failures) != 1 || failures[0].level != slog.LevelError {
		t.Fatalf("Taken persistence failure records = %+v, want one at Error", failures)
	}
	wantRecordAttr(t, failures[0], "incarnation", inc)
	if got, ok := failures[0].attr("error"); !ok || !strings.Contains(got.String(), "store closed before event persistence") {
		t.Fatalf("Taken persistence failure = %v, want the injected store error", got)
	}
	r.h.store.fail("PutClaim", nil)
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered = %q, want empty when event persistence failed", got)
	}

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello after restart: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("unmarked 2h-old claim sent %d writes inline on restart, want 0 (age fallback)", got-writesBefore)
	}
	for r.timers.fireNextBefore(r.h.clock.Now().Add(time.Minute)) {
	}
	r.h.m.Wait()
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
		t.Fatalf("stored PodSessionRegistered after queued write persisted = %q, want %q", got, inc)
	}
}

func TestATakenEventOfAnOlderIncarnationRecordsNothing(t *testing.T) {
	const (
		pod    = "pod-uid-stale-taken"
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	r := newSeamRig(t, pod)
	r.broker.setStatus(session, http.StatusServiceUnavailable)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(oldKey); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered after failed write = %q, want empty", got)
	}

	r.broker.setStatus(session, http.StatusOK)
	held, release := r.broker.armHold(session)
	go r.timers.fire()
	testwait.Receive(t, "held old-incarnation retry write", held)

	r.h.rt.ScriptResume(r.inPod(2))
	relaunched := make(chan error, 1)
	go func() {
		if err := r.h.handle(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator}); err != nil {
			relaunched <- err
			return
		}
		relaunched <- r.h.handle(RequestResume{Claim: r.h.token, By: SuspendedByOperator})
	}()
	testwait.Eventually(t, "suspend waiting on held registration write", func() bool {
		_, ok := r.h.m.Deciding().(RequestSuspend)
		return ok
	})
	release()
	if err := testwait.Receive(t, "relaunch completion", relaunched); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	r.h.m.Wait()

	// A stale Taken event arriving once the claim already holds the new incarnation is also ignored.
	r.h.must(PodSessionTaken{Claim: r.h.token, Incarnation: runtime.SandboxIncarnation(pod, 1)})
	if got := r.h.claim().PodSessionRegistered; got != "" {
		t.Fatalf("in-memory PodSessionRegistered after stale Taken = %q, want empty", got)
	}
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered after stale Taken = %q, want empty", got)
	}

	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(newKey); err != nil {
		t.Fatalf("new incarnation hello: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore+1 {
		t.Fatalf("new incarnation hello sent %d writes inline, want 1 (still binding)", got-writesBefore)
	}
	if got, want := r.h.store.load(r.h.token).PodSessionRegistered, runtime.SandboxIncarnation(pod, 2); got != want {
		t.Fatalf("stored PodSessionRegistered after new incarnation bound = %q, want %q", got, want)
	}
}

func TestBindingWrite(t *testing.T) {
	now := epoch.Add(3 * time.Hour)
	loc := runtime.Locator{
		Runtime:     runtime.RuntimeSandbox,
		Incarnation: runtime.SandboxIncarnation("pod-uid-table", 2),
		Sandbox:     &runtime.SandboxLocator{PodUID: "pod-uid-table", Generation: 2},
	}
	otherInc := runtime.SandboxIncarnation("pod-uid-table", 1)

	records := []struct {
		name   string
		marker string
	}{
		{"empty", ""},
		{"this incarnation", loc.Incarnation},
		{"another incarnation", otherInc},
	}
	states := []ClaimState{StateRegistered, StateReady}
	readyAges := []struct {
		name string
		age  time.Duration
	}{
		{"10m before", 10 * time.Minute},
		{"exactly 30m before", 30 * time.Minute},
		{"2h before", 2 * time.Hour},
	}

	for _, rec := range records {
		for _, state := range states {
			for _, readyAge := range readyAges {
				want := false
				switch rec.marker {
				case loc.Incarnation:
					want = false
				case otherInc:
					want = true
				default:
					want = state == StateRegistered || readyAge.age < 30*time.Minute
				}
				t.Run(fmt.Sprintf("%s/%s/%s", rec.name, state, readyAge.name), func(t *testing.T) {
					c := Claim{
						State:                state,
						LastReady:            now.Add(-readyAge.age),
						PodSessionRegistered: rec.marker,
					}
					if got := BindingWrite(&c, &loc, now); got != want {
						t.Fatalf("BindingWrite(%+v, %s, %s) = %t, want %t", c, loc.Incarnation, now, got, want)
					}
				})
			}
		}
	}
}

func TestARoleStoppedWhileItsWriteIsQueuedIsCountedCancelled(t *testing.T) {
	const (
		pod = "pod-uid-stop-queued"
		key = "stop-queued-key-aaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})

	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("stopped queued write reached broker %d times, want 0", got-writesBefore)
	}
	writeCancelled := r.recordsFor("agent-secrets: the pod's session registration write was cancelled", session)
	if len(writeCancelled) != 1 {
		t.Fatalf("write cancelled lines for %s = %d, want 1", session, len(writeCancelled))
	}
	wantRecordAttr(t, writeCancelled[0], "reason", "stopped")
	wantRecordAttr(t, writeCancelled[0], "stage", "queued")

	regCancelled := r.recordsFor("agent-secrets: the pod's session registration was cancelled", session)
	if len(regCancelled) != 1 {
		t.Fatalf("registration cancelled lines for %s = %d, want 1", session, len(regCancelled))
	}
	wantRecordAttr(t, regCancelled[0], "reason", "stopped")
	wantRecordAttr(t, regCancelled[0], "at", "write")
	wantRecordAttr(t, regCancelled[0], "stage", "queued")
}

func TestARoleStoppedWhileItsWriteIsInFlightIsCountedCancelled(t *testing.T) {
	const key = "stop-inflight-key-aaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name           string
		status         int
		wantRegistered int
		wantWriteCanc  int
	}{
		{name: "taken answer", status: http.StatusOK, wantRegistered: 2, wantWriteCanc: 0},
		{name: "retryable answer", status: http.StatusServiceUnavailable, wantRegistered: 1, wantWriteCanc: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeamRig(t, "pod-uid-stop-inflight-"+strings.ReplaceAll(tc.name, " ", "-"))
			r.h.rt.ScriptSpawn(r.inPod(1))
			r.h.launch()
			if err := r.hello(key); err != nil {
				t.Fatal(err)
			}
			r.h.register()
			r.h.ready()

			r.broker.setStatus(session, tc.status)
			held, release := r.broker.armHold(session)
			go r.timers.fire()
			testwait.Receive(t, "held in-flight write", held)

			stopped := make(chan error, 1)
			go func() {
				stopped <- r.h.handle(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})
			}()
			testwait.Eventually(t, "suspend waiting on held in-flight write", func() bool {
				_, ok := r.h.m.Deciding().(RequestSuspend)
				return ok
			})
			select {
			case err := <-stopped:
				t.Fatalf("suspend returned before held write answered: %v", err)
			default:
			}
			release()
			if err := testwait.Receive(t, "suspend return", stopped); err != nil {
				t.Fatalf("suspend: %v", err)
			}

			if got := len(r.recordsFor("agent-secrets: registered the pod to trade under its session", session)); got != tc.wantRegistered {
				t.Fatalf("registered lines = %d, want %d", got, tc.wantRegistered)
			}
			writeCancelled := r.recordsFor("agent-secrets: the pod's session registration write was cancelled", session)
			if len(writeCancelled) != tc.wantWriteCanc {
				t.Fatalf("write cancelled lines = %d, want %d", len(writeCancelled), tc.wantWriteCanc)
			}
			if tc.wantWriteCanc == 1 {
				wantRecordAttr(t, writeCancelled[0], "reason", "stopped")
				wantRecordAttr(t, writeCancelled[0], "stage", "answered")
			}
			if retries := r.recordsFor("agent-secrets: the pod's session registration was not written; writing it again", session); len(retries) != 0 {
				t.Fatalf("retry lines after stop = %d, want 0", len(retries))
			}
			if armed := r.timers.armedCount(); armed != 0 {
				t.Fatalf("armed timers after stop = %d, want 0 (no retry scheduled)", armed)
			}
			regCancelled := r.recordsFor("agent-secrets: the pod's session registration was cancelled", session)
			if len(regCancelled) != 1 {
				t.Fatalf("registration cancelled lines = %d, want 1", len(regCancelled))
			}
			wantRecordAttr(t, regCancelled[0], "reason", "stopped")
			wantRecordAttr(t, regCancelled[0], "at", "write")
			wantRecordAttr(t, regCancelled[0], "stage", "answered")
		})
	}
}

func TestAMachineEndedWhileItsWriteIsInFlightIsCountedCancelled(t *testing.T) {
	const (
		pod = "pod-uid-ctx-ended"
		key = "ctx-ended-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	held, release := r.broker.armHold(session)
	defer release()
	go r.timers.fire()
	testwait.Receive(t, "held renewal write", held)

	r.h.shutdown()
	r.h.m.Wait()

	writeCancelled := r.recordsFor("agent-secrets: the pod's session registration write was cancelled", session)
	if len(writeCancelled) != 1 {
		t.Fatalf("write cancelled lines = %d, want 1", len(writeCancelled))
	}
	wantRecordAttr(t, writeCancelled[0], "reason", "context ended")
	wantRecordAttr(t, writeCancelled[0], "stage", "call")

	regCancelled := r.recordsFor("agent-secrets: the pod's session registration was cancelled", session)
	if len(regCancelled) != 1 {
		t.Fatalf("registration cancelled lines = %d, want 1", len(regCancelled))
	}
	wantRecordAttr(t, regCancelled[0], "reason", "context ended")
	wantRecordAttr(t, regCancelled[0], "at", "write")
	wantRecordAttr(t, regCancelled[0], "stage", "call")
}
