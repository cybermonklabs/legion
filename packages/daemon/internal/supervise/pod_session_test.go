package supervise

import (
	"context"
	"encoding/json"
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
	return r.clock.Now()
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

func (r *renewalTimers) fire() {
	_ = r.fireNextBefore(time.Time{})
}

func (r *renewalTimers) fireNextBefore(cutoff time.Time) bool {
	r.mu.Lock()
	var next *renewalTimer
	for _, timer := range r.pending {
		if timer.done || !cutoff.IsZero() && !timer.at.Before(cutoff) {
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
	r.clock.setNow(at)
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

func TestANewIncarnationsFirstWriteFollowsTheOldOnesLastWrite(t *testing.T) {
	t.Parallel()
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
	testwait.Receive(t, "the old incarnation's renewal write at the broker", broker.held)

	h.rt.ScriptResume(inPod(2))
	relaunched := make(chan error, 1)
	go func() {
		if err := h.handle(RequestEnd{Claim: h.token}); err != nil {
			relaunched <- err
			return
		}
		if err := h.handle(RequestSpawn{Claim: h.token, Exempt: true}); err != nil {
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
	if err := testwait.Receive(t, "the relaunch's answer", relaunched); err != nil {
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

type keyRecorder struct {
	mu      sync.Mutex
	keys    []string
	gens    []uint64
	podUIDs []string
	latests []func() uint64
}

func (r *keyRecorder) KeepPodSession(_ context.Context, s PodSession) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, s.Thumbprint)
	r.gens = append(r.gens, s.Generation)
	r.podUIDs = append(r.podUIDs, s.PodUID)
	r.latests = append(r.latests, s.Latest)
	return func() {}, nil
}

func (*keyRecorder) ReleasePodSessions(context.Context, []string) error { return nil }

func (r *keyRecorder) registered() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.keys)
}

func (r *keyRecorder) pods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.podUIDs)
}

func (r *keyRecorder) generations() []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.gens)
}

func TestEachProcessRegistersAtItsLaunchGeneration(t *testing.T) {
	t.Parallel()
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
	h.must(RequestEnd{Claim: h.token})
	h.must(RequestSpawn{Claim: h.token, Exempt: true})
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

func TestARegistrationReadsTheClaimsCurrentGenerationWhenItIsAnswered(t *testing.T) {
	t.Parallel()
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
	h.must(RequestEnd{Claim: h.token})
	h.must(RequestSpawn{Claim: h.token, Exempt: true})
	if got := first(); got != 2 {
		t.Fatalf("after the relaunch the first process's registration reads the claim's generation as %d, want 2, the claim's current one", got)
	}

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

func TestARegistrationKeepsTheKeyItsProcessFirstHelloNamed(t *testing.T) {
	t.Parallel()
	const (
		pod    = "pod-uid-7"
		first  = "first-hello-key-thumbprint-aaaaaaaaaaaaaaaa"
		second = "second-hello-key-thumbprint-bbbbbbbbbbbbbbb"
	)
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
	hello(second)
	h.register()
	if got := recorder.registered(); !slices.Equal(got, []string{first}) {
		t.Fatalf("the session of pod %s was registered with %q, want once, with the key the process's first hello named, %s, and never with %s", pod, got, first, second)
	}
	if logged := h.logs.String(); !strings.Contains(logged, first) || !strings.Contains(logged, second) {
		t.Errorf("the later hello's other key was not logged naming both keys:\n%s", logged)
	}
}

func TestAHelloPinsItsKeyOnlyWhereTheMachineRegisters(t *testing.T) {
	t.Parallel()
	const (
		pod    = "pod-uid-9"
		first  = "first-hello-key-thumbprint-aaaaaaaaaaaaaaaa"
		second = "second-hello-key-thumbprint-bbbbbbbbbbbbbbb"
	)
	for name, tc := range map[string]struct {
		of        Claim
		registrar *keyRecorder
		registers bool
	}{
		"with no registrar": {of: queuedClaim()},
		"with a registrar":  {of: queuedClaim(), registrar: &keyRecorder{}, registers: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarnessOf(t, tc.of)
			h.withSecrets()
			if tc.registrar != nil {
				h.deps.Registrar = tc.registrar
			}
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
			var registered []string
			if tc.registrar != nil {
				registered = tc.registrar.registered()
			}
			recorded := h.store.load(h.token).PodSessionRegistered
			if !tc.registers {
				if pinned != (helloKey{}) {
					t.Errorf("the machine that registers nothing pinned %+v, want no key: no registration exists to keep one", pinned)
				}
				if len(warned) != 0 {
					t.Errorf("the machine that registers nothing logged a Warn naming the later hello's key %s, want none:\n%s", second, strings.Join(warned, "\n"))
				}
				if len(registered) != 0 || recorded != "" {
					t.Errorf("the machine that registers nothing registered %q and recorded %q, want neither", registered, recorded)
				}
				return
			}
			if want := (helloKey{incarnation: incarnation, thumbprint: first}); pinned != want {
				t.Errorf("the machine with a registrar pinned %+v, want %+v, the key the process's first hello named", pinned, want)
			}
			if len(warned) != 1 || !strings.Contains(warned[0], first) {
				t.Errorf("the machine with a registrar logged %q, want one Warn naming both the first hello's key %s and the later one's %s", warned, first, second)
			}
			if !slices.Equal(registered, []string{first}) || recorded != incarnation {
				t.Errorf("the machine with a registrar registered %q and recorded %q, want %s once and %s", registered, recorded, first, incarnation)
			}
		})
	}
}
