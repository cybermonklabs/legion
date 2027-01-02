package tmux

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type paneBrokerLog struct {
	t *testing.T

	mu          sync.Mutex
	events      []string
	calls       []paneBrokerCall
	refusal     int
	refusalCode string
}

type paneBrokerCall struct {
	route, authorization, tokenType string
	body                            map[string]any
}

const paneMachineToken = "box-machine-token"

func newPaneBrokerLog(t *testing.T) (*paneBrokerLog, string) {
	t.Helper()
	b := &paneBrokerLog{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/exchange/pane-sessions", b.handle("register"))
	mux.HandleFunc("POST /v1/oauth/exchange/pane-sessions/release", b.handle("release"))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return b, server.URL
}

func (b *paneBrokerLog) handle(route string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		call := paneBrokerCall{route: route, authorization: r.Header.Get("Authorization"), tokenType: r.Header.Get("X-Subject-Token-Type")}
		if err := json.Unmarshal(raw, &call.body); err != nil {
			b.t.Errorf("the %s body %q is not JSON: %v", route, raw, err)
		}
		b.mu.Lock()
		b.calls = append(b.calls, call)
		b.events = append(b.events, route)
		refusal, code := b.refusal, cmp.Or(b.refusalCode, "PANE_REGISTRAR_NOT_LISTED")
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case route == "register" && refusal != 0:
			w.WriteHeader(refusal)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": "the broker refused the registration"})
		case route == "register":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine": "system:serviceaccount:legion:box", "session": call.body["session"], "thumbprint": call.body["thumbprint"],
				"generation": call.body["generation"], "expires_at": time.Now().Add(24 * time.Hour).UTC(),
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"session": call.body["session"], "released": 1})
		}
	}
}

func (b *paneBrokerLog) note(event string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, event)
}

func (b *paneBrokerLog) received(route string) []paneBrokerCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []paneBrokerCall
	for _, call := range b.calls {
		if call.route == route {
			out = append(out, call)
		}
	}
	return out
}

func (b *paneBrokerLog) order() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.events)
}

func brokerEnviron(t *testing.T, url string) (environ []string, tokenFile string) {
	t.Helper()
	bin, err := stubTmuxBin()
	if err != nil {
		t.Fatal(err)
	}
	tokenFile = filepath.Join(t.TempDir(), "machine-token")
	if err := os.WriteFile(tokenFile, []byte(paneMachineToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + bin, "AGENT_SECRETS_URL=" + url, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + tokenFile, "AGENT_SECRETS_MACHINE_AUDIENCE=https://broker.example"}, tokenFile
}

func brokerPaneRuntime(t *testing.T, b *paneBrokerLog, url string, change func(*Options)) (*fakeServerRuntime, string) {
	t.Helper()
	environ, tokenFile := brokerEnviron(t, url)
	f := newFakeServerRuntimeWith(t, nil, quietLog(), func(o *Options) {
		o.DispatchURL, o.DispatchTokenFile, o.DispatchTokenBroker = "https://dispatch.example", "/state/secrets/dispatch-token", true
		o.Environ = environ
		if change != nil {
			change(o)
		}
	})
	run := f.run
	f.run = func(ctx context.Context, argv []string) (result, error) {
		b.note("tmux " + verb(argv))
		return run(ctx, argv)
	}
	return f, tokenFile
}

func paneStillRuns(f *fakeServerRuntime) {
	run, readProc := f.run, f.readProc
	f.run = func(ctx context.Context, argv []string) (result, error) {
		if verb(argv) == "list-panes" && slices.Contains(argv, "%1") {
			return result{stdout: "%1 4242\n"}, nil
		}
		return run(ctx, argv)
	}
	f.readProc = func(path string) ([]byte, error) {
		if path == "/proc/4242/cmdline" {
			return []byte(strings.Join(shimArgv(), "\x00") + "\x00"), nil
		}
		return readProc(path)
	}
}

func paneKeyThumbprint(pub *ecdsa.PublicKey) string {
	b64 := base64.RawURLEncoding.EncodeToString
	x, y := pub.X.FillBytes(make([]byte, 32)), pub.Y.FillBytes(make([]byte, 32))
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + b64(x) + `","y":"` + b64(y) + `"}`))
	return b64(sum[:])
}

func readPaneKey(t *testing.T, dir string) *ecdsa.PrivateKey {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "key.pem"))
	if err != nil {
		t.Fatalf("the pane's key: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" {
		t.Fatalf("the pane's key.pem holds no PRIVATE KEY block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("the pane's key is no PKCS#8 key: %v", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("the pane's key is %T, want a P-256 ECDSA key", parsed)
	}
	return key
}

func TestAPanesBrokerIsRefusedAtASpellingOfLocalhostThatGoSendsToAProxy(t *testing.T) {
	t.Parallel()
	for address, refused := range map[string]bool{"http://LOCALHOST:8443": true, "http://localhost:8443": false, "http://broker.example.test": false} {
		_, err := newPaneBroker([]string{cipherclient.BrokerURLVar + "=" + address}, nil)
		if (err != nil) != refused || (refused && !strings.Contains(err.Error(), "HTTP_PROXY")) {
			t.Errorf("newPaneBroker for a broker at %s = %v, want a refusal: %t", address, err, refused)
		}
	}
}

func TestABrokerPaneRegistersItsOwnKeyAndSessionBeforeItOpens(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	f, tokenFile := brokerPaneRuntime(t, b, url, nil)
	spec := f.spec(t, claim.RoleTester)
	spec.Generation = 7

	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}

	registrations := b.received("register")
	if len(registrations) != 1 {
		t.Fatalf("the broker received %d registrations, want the pane's one", len(registrations))
	}
	order := b.order()
	registered, opened := slices.Index(order, "register"), slices.Index(order, "tmux new-window")
	if registered < 0 || opened < 0 || registered > opened {
		t.Errorf("the broker and the tmux server were asked %q, want the registration before the pane's new-window", order)
	}
	pairs := f.pairs(t)
	for name, want := range map[string]string{
		"DISPATCH_URL": "https://dispatch.example", "DISPATCH_TOKEN_BROKER": "1", "AGENT_SECRETS_URL": url,
		"AGENT_SECRETS_MACHINE_IDENTITY": "pane", "AGENT_SECRETS_PANE_REGISTRAR": "system:serviceaccount:legion:box",
	} {
		if got, ok := pairValue(pairs, name); !ok || got != want {
			t.Errorf("the pane is told %s=%q (told: %v), want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"DISPATCH_TOKEN_FILE", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_MACHINE_AUDIENCE", "AGENT_SECRETS_POOL_ACCOUNT", "AGENT_SECRETS_POOL_AUDIENCE"} {
		if got, ok := pairValue(pairs, name); ok {
			t.Errorf("the pane is told %s=%s, want no machine identity and no shared bearer under the broker", name, got)
		}
	}
	for _, pair := range pairs {
		if strings.Contains(pair, tokenFile) || strings.Contains(pair, paneMachineToken) {
			t.Errorf("the pane is told %s, which names the box's machine token", pair)
		}
	}
	_ = filepath.WalkDir(f.stateDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if raw, err := os.ReadFile(path); err == nil && strings.Contains(string(raw), paneMachineToken) {
			t.Errorf("the launch wrote %s, which holds the box's machine token", path)
		}
		return nil
	})
	keyDir, ok := pairValue(pairs, "AGENT_SECRETS_KEY_DIR")
	if want := filepath.Join(f.stateDir, "secrets", string(spec.Claim)+"-agent_secrets"); !ok || keyDir != want {
		t.Fatalf("the pane is told AGENT_SECRETS_KEY_DIR=%q (told: %v), want %s, the claim's directory the daemon prunes with its other secret files", keyDir, ok, want)
	}
	for _, path := range []string{keyDir, filepath.Join(keyDir, "key.pem")} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("the pane's %s = %v, %v; want it the daemon's user's alone with no pane user", path, info, err)
		}
	}
	registration := registrations[0]
	if want := paneKeyThumbprint(&readPaneKey(t, keyDir).PublicKey); registration.body["thumbprint"] != want {
		t.Errorf("the registration names the thumbprint %v, want %s, the pane's own key's", registration.body["thumbprint"], want)
	}
	if registration.body["generation"] != float64(7) {
		t.Errorf("the registration names the generation %v, want the launch's 7", registration.body["generation"])
	}
	identity, err := cipherclient.MachineIdentity(func(name string) string {
		value, _ := pairValue([]string{"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE=" + tokenFile}, name)
		return value
	})
	if err != nil {
		t.Fatal(err)
	}
	_, tokenType, err := identity.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if registration.authorization != "Bearer "+paneMachineToken || registration.tokenType != tokenType {
		t.Errorf("the registration presented Authorization %q and X-Subject-Token-Type %q, want the box's machine token and its type %q",
			registration.authorization, registration.tokenType, tokenType)
	}
	session, _ := registration.body["session"].(string)
	command := f.paneCommand(t)
	if session == "" || !strings.Contains(command, " --session-id "+session+" ") || strings.Contains(command, "--resume") {
		t.Errorf("the pane's command = %q, want it to start Oh My Pi under --session-id %q, the session registered, and resume nothing", command, session)
	}
}

func TestCodexPaneCredentialFollowsItsRegisteredNativeThread(t *testing.T) {
	t.Parallel()
	const thread = "01991617-91b2-7000-8000-000000000007"
	const foreign = "01991617-91b2-7000-8000-000000000008"
	ctx := context.Background()
	b, url := newPaneBrokerLog(t)
	clk := clocktest.New(time.Now())
	f, _ := brokerPaneRuntime(t, b, url, func(o *Options) {
		o.Clock = clk
		o.Launchers[runtime.BackendCodex] = NewCodexLauncher(runtime.CodexInstall{}, "https://models.example/v1", "codex-example", "/state/gateway-token")
	})
	spec := f.spec(t, claim.RoleImplementer)
	spec.Backend, spec.Generation = runtime.BackendCodex, 7
	loc, err := f.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.received("register"); len(got) != 0 {
		t.Fatalf("before native registration the broker received %v", got)
	}
	pairs := f.pairs(t)
	for _, name := range []string{"DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_PANE_REGISTRAR"} {
		if value, ok := pairValue(pairs, name); ok {
			t.Errorf("the Codex launch passed %s=%q", name, value)
		}
	}
	receipt, hasReceipt := pairValue(pairs, "LEGION_CODEX_PANE_RECEIPT")
	keyDir, hasKeyDir := pairValue(pairs, "AGENT_SECRETS_KEY_DIR")
	if !hasReceipt || !hasKeyDir || !filepath.IsAbs(receipt) || !filepath.IsAbs(keyDir) {
		t.Fatalf("the Codex launch named receipt %q and key directory %q, want absolute paths for both", receipt, keyDir)
	}
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Fatalf("the receipt exists before native registration: %v", err)
	}
	home, _ := pairValue(pairs, "CODEX_HOME")
	marker, _ := pairValue(pairs, "LEGION_CODEX_THREAD_FILE")
	transcript := filepath.Join(home, "sessions", "rollout-"+thread+".jsonl")
	foreignTranscript := filepath.Join(home, "sessions", "rollout-"+foreign+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{transcript, foreignTranscript} {
		if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(map[string]string{"threadId": thread, "transcriptPath": transcript})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, body, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, other := range []runtime.SessionAdoption{
		{Locator: loc, Backend: runtime.BackendOmp},
		{Locator: loc, Backend: runtime.BackendClaude},
		{Locator: runtime.Locator{Runtime: runtime.RuntimeSandbox}, Backend: runtime.BackendCodex},
	} {
		if activate, err := f.PrepareSessionAdoption(ctx, other); activate != nil || err != nil {
			t.Fatalf("the tmux runtime tried to adopt a session outside its Codex launch: %+v, error %v", other, err)
		}
	}
	other := loc
	other.Claim = "legion-omp-legion-44-implementer"
	for _, bad := range []struct {
		name       string
		loc        runtime.Locator
		generation uint64
		thread     string
		file       string
	}{
		{"foreign claim", other, 7, thread, transcript},
		{"foreign thread", loc, 7, foreign, foreignTranscript},
		{"stale generation", loc, 6, thread, transcript},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if _, err := f.PrepareSessionAdoption(ctx, runtime.SessionAdoption{
				Locator: bad.loc, Backend: runtime.BackendCodex, Generation: bad.generation, Session: bad.thread, SessionFile: bad.file,
			}); err == nil {
				t.Fatal("the runtime accepted a registration for another native launch")
			}
		})
	}
	if got := b.received("register"); len(got) != 0 {
		t.Fatalf("refused bindings reached the broker: %+v", got)
	}
	adoption := runtime.SessionAdoption{Locator: loc, Backend: runtime.BackendCodex, Generation: 7, Session: thread, SessionFile: transcript}
	changedFile := adoption
	changedFile.PreviousSessionFile = foreignTranscript
	if _, err := f.PrepareSessionAdoption(ctx, changedFile); !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("adopting a different transcript for an already registered thread: %v", err)
	}
	activate, err := f.PrepareSessionAdoption(ctx, adoption)
	if err != nil {
		t.Fatal(err)
	}
	if err := activate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := activate(ctx); err != nil {
		t.Fatalf("retry after accepting registration: %v", err)
	}
	want := map[string]any{
		"session": thread, "generation": float64(7),
		"thumbprint": paneKeyThumbprint(&readPaneKey(t, keyDir).PublicKey),
	}
	readRegistration := func(count int) {
		t.Helper()
		calls := b.received("register")
		if len(calls) != count {
			t.Fatalf("broker registrations = %v, want %d", calls, count)
		}
		for _, call := range calls {
			for field, value := range want {
				if call.body[field] != value {
					t.Errorf("registration's %s = %v, want %v", field, call.body[field], value)
				}
			}
		}
	}
	readRegistration(1)
	raw, err := os.ReadFile(receipt)
	var proof struct {
		Session    string `json:"session"`
		Generation int    `json:"generation"`
		Registrar  string `json:"registrar"`
	}
	if err != nil || json.Unmarshal(raw, &proof) != nil || proof.Session != thread || proof.Generation != 7 ||
		proof.Registrar != "system:serviceaccount:legion:box" {
		t.Fatalf("receipt = %s (%v), want the broker registrar for the exact native launch", raw, err)
	}
	clk.AwaitArmed(t, "the Codex pane registration's renewal", 1)
	clk.Advance(cipher.RegistrationRenewal)
	testwait.Eventually(t, "the Codex pane registration renewed", func() bool { return len(b.received("register")) == 2 })
	readRegistration(2)
	if err := f.Release(ctx, runtime.Known{Claim: spec.Claim, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	releases := b.received("release")
	if len(releases) != 1 || releases[0].body["session"] != thread || releases[0].body["generation"] != float64(7) {
		t.Fatalf("releases = %+v, want the exact native thread at generation 7", releases)
	}
	clk.Advance(2 * cipher.RegistrationRenewal)
	readRegistration(2)
	if err := activate(ctx); err == nil {
		t.Fatal("a retired pane reactivated its registration")
	}
}

func TestAReopenedCodexPaneDoesNotAdoptItsPredecessorsOMPRegistration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, url := newPaneBrokerLog(t)
	codex := NewCodexLauncher(runtime.CodexInstall{}, "https://models.example/v1", "codex-example", "/state/gateway-token")
	f, _ := brokerPaneRuntime(t, b, url, func(o *Options) { o.Launchers[runtime.BackendCodex] = codex })
	spec := f.spec(t, claim.RoleImplementer)
	spec.Generation = 6
	old, err := f.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Stop(ctx, old); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(runtime.AgentSecretsDir(f.stateDir, spec.Claim), "registration.json")
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the OMP predecessor left no registration file for the control: %v", err)
	}
	readProc := f.readProc
	f.readProc = func(path string) ([]byte, error) {
		if path == "/proc/4242/stat" {
			return []byte("4242 (sh) " + strings.Replace(statTail, "1234567", "1234568", 1)), nil
		}
		return readProc(path)
	}
	spec.Generation, spec.Backend = 7, runtime.BackendCodex
	next, err := f.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if next.Incarnation == old.Incarnation {
		t.Fatal("the OMP and Codex fixtures must have distinct pane incarnations")
	}
	restarted, _ := brokerPaneRuntime(t, b, url, func(o *Options) {
		o.StateDir, o.Launchers[runtime.BackendCodex] = f.stateDir, codex
	})
	known := runtime.Known{Claim: spec.Claim, Locator: &next, Backend: spec.Backend, Generation: spec.Generation}
	if err := restarted.ReconcileOrphans(ctx, []runtime.Known{known}, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.endPaneSession(spec.Claim, next.Incarnation) })

	const thread = "01991617-91b2-7000-8000-000000000007"
	root, err := codexSessionsDir(f.stateDir, spec.Claim)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "7")
	transcript := filepath.Join(home, "sessions", "rollout-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker, err := json.Marshal(map[string]string{"threadId": thread, "transcriptPath": transcript})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "thread-7.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	activate, err := restarted.PrepareSessionAdoption(ctx, runtime.SessionAdoption{
		Locator: next, Backend: runtime.BackendCodex, Generation: 7, Session: thread, SessionFile: transcript,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := activate(ctx); err != nil {
		t.Fatalf("the adopted Codex pane could not register its own thread: %v", err)
	}
	calls := b.received("register")
	if len(calls) != 2 || calls[0].body["generation"] != float64(6) ||
		calls[1].body["generation"] != float64(7) || calls[1].body["session"] != thread {
		t.Fatalf("broker registrations = %+v, want the OMP launch once followed by the Codex launch", calls)
	}
}

func TestALauncherPaneSignsInWithAKeyOfItsLaunchUnderTheConversationOfItsAgent(t *testing.T) {
	t.Parallel()
	const conversation = "01a2c573-907b-73c1-982f-1973c7ba6c22"
	codexAgent := func() Launcher {
		return NewCodexAgentLauncher(runtime.CodexInstall{Binary: "/bin/true"}, "https://models.example/v1", "codex-example", "/state/gateway-token", "/bin/true", "/bin/true")
	}
	for _, program := range []string{shimwire.AgentProgramOhMyPi, shimwire.AgentProgramClaudeCode, shimwire.AgentProgramCodex} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, url := newPaneBrokerLog(t)
			clk := clocktest.New(time.Now())
			f, tokenFile := brokerPaneRuntime(t, b, url, func(o *Options) {
				o.Clock = clk
				o.Launchers[runtime.BackendClaude], o.Launchers[runtime.BackendCodex] = NewClaudeLauncher(testClaude), codexAgent()
			})
			spec := f.spec(t, claim.RoleTester)
			spec.AgentProgram, spec.Generation = program, 3
			switch program {
			case shimwire.AgentProgramClaudeCode:
				spec.Backend = runtime.BackendClaude
			case shimwire.AgentProgramCodex:
				spec.Backend = runtime.BackendCodex
			}
			var start shimwire.LauncherStart
			loc, err := f.launchPane(ctx, spec, &start)
			if err != nil || start.Agent == nil {
				t.Fatalf("launchPane = %v, order %+v; want a launcher pane with the order of its agent", err, start.Agent)
			}
			pairs := f.pairs(t)
			for name, want := range map[string]string{
				"DISPATCH_URL": "https://dispatch.example", "DISPATCH_TOKEN_BROKER": "1", "AGENT_SECRETS_URL": url,
				"AGENT_SECRETS_MACHINE_IDENTITY": "pane", "AGENT_SECRETS_PANE_REGISTRAR": "system:serviceaccount:legion:box",
				"AGENT_SECRETS_KEY_DIR": filepath.Join(runtime.AgentSecretsDir(f.stateDir, spec.Claim), "launch-3"),
			} {
				if got, ok := pairValue(pairs, name); !ok || got != want {
					t.Fatalf("the launcher pane is told %s=%q (told: %v), want %q", name, got, ok, want)
				}
			}
			for _, pair := range pairs {
				if strings.HasPrefix(pair, "DISPATCH_TOKEN_FILE=") || strings.Contains(pair, tokenFile) || strings.Contains(pair, paneMachineToken) {
					t.Errorf("the launcher pane is told %s, want neither the shared Dispatch token nor the box's machine token", pair)
				}
			}
			keyDir, _ := pairValue(pairs, "AGENT_SECRETS_KEY_DIR")
			thumbprint := paneKeyThumbprint(&readPaneKey(t, keyDir).PublicKey)
			learned, released := b.received("register"), b.received("release")
			if len(learned) != 1 || len(released) != 1 || released[0].body["session"] != learned[0].body["session"] ||
				learned[0].body["session"] == conversation || learned[0].body["thumbprint"] == thumbprint {
				t.Fatalf("before its agent ran, the broker got the registrations %+v and the releases %+v; want one registration of a session and key of its own, released at once, by which the daemon learns its registrar", learned, released)
			}
			if order := b.order(); slices.Index(order, "release") > slices.Index(order, "tmux new-window") {
				t.Errorf("the broker and the tmux server were asked %q, want the registrar learned before the pane opened", order)
			}

			adoption := runtime.SessionAdoption{Locator: loc, Backend: spec.Backend, Generation: 3, Session: conversation}
			activate, err := f.PrepareSessionAdoption(ctx, adoption)
			if err != nil || activate == nil {
				t.Fatalf("PrepareSessionAdoption of the agent's conversation = %v (write: %t), want the broker write of that conversation", err, activate != nil)
			}
			if err := activate(ctx); err != nil {
				t.Fatalf("the broker write of the agent's conversation: %v", err)
			}
			registered := b.received("register")
			if len(registered) != 2 {
				t.Fatalf("the broker got %d registrations, want the agent's conversation after the one that learned the registrar", len(registered))
			}
			for field, want := range map[string]any{"session": conversation, "thumbprint": thumbprint, "generation": float64(3)} {
				if registered[1].body[field] != want {
					t.Errorf("the registration of the agent's conversation names %s %v, want %v", field, registered[1].body[field], want)
				}
			}
			if registered[1].authorization != "Bearer "+paneMachineToken {
				t.Errorf("the registration presented %q, want the box's machine token", registered[1].authorization)
			}
			raw, err := os.ReadFile(filepath.Join(runtime.AgentSecretsDir(f.stateDir, spec.Claim), "registration.json"))
			var record struct {
				Session, Thumbprint, Incarnation, Registrar string
				Generation                                  int64
			}
			if err != nil || json.Unmarshal(raw, &record) != nil || record.Session != conversation || record.Thumbprint != thumbprint ||
				record.Generation != 3 || record.Incarnation != loc.Incarnation || record.Registrar != "system:serviceaccount:legion:box" {
				t.Errorf("the record of the registration = %s (%v), want the conversation, the launch's key and generation, the pane and the registrar", raw, err)
			}
			if again, err := f.PrepareSessionAdoption(ctx, adoption); err != nil || again != nil {
				t.Errorf("the agent's conversation registered again = %v (write: %t), want nothing more to write", err, again != nil)
			}
			stale := adoption
			stale.Generation = 2
			if _, err := f.PrepareSessionAdoption(ctx, stale); err == nil {
				t.Error("the pane's agent registered a conversation of another generation, want a refusal")
			}
			clk.AwaitArmed(t, "the renewal of the conversation's registration", 1)
			clk.Advance(cipher.RegistrationRenewal)
			testwait.Eventually(t, "the conversation's registration renewed", func() bool { return len(b.received("register")) == 3 })

			restarted, _ := brokerPaneRuntime(t, b, url, func(o *Options) {
				o.StateDir, o.Launchers[runtime.BackendClaude], o.Launchers[runtime.BackendCodex] = f.stateDir, NewClaudeLauncher(testClaude), codexAgent()
			})
			paneStillRuns(restarted)
			known := runtime.Known{Claim: spec.Claim, Locator: &loc, Backend: spec.Backend, Generation: 3}
			if err := restarted.ReconcileOrphans(ctx, []runtime.Known{known}, 0); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the adopted pane's registration written", func() bool { return len(b.received("register")) == 4 })
			if adopted := b.received("register")[3]; adopted.body["session"] != conversation || adopted.body["thumbprint"] != thumbprint {
				t.Errorf("after a restart the daemon wrote %+v, want the conversation under the launch's key", adopted.body)
			}
			restarted.adoptExactly(nil)
			if releases := b.received("release"); len(releases) != 2 || releases[1].body["session"] != conversation || releases[1].body["generation"] != float64(3) {
				t.Errorf("the broker got the releases %+v, want the conversation at generation 3 released with its pane", releases)
			}
		})
	}
}

func TestEachLaunchOfALauncherPaneHasAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, url := newPaneBrokerLog(t)
	f, _ := brokerPaneRuntime(t, b, url, nil)
	spec := f.spec(t, claim.RoleTester)
	spec.AgentProgram, spec.Generation = shimwire.AgentProgramOhMyPi, 3
	var start shimwire.LauncherStart
	first, err := f.launchPane(ctx, spec, &start)
	if err != nil {
		t.Fatal(err)
	}
	dir := runtime.AgentSecretsDir(f.stateDir, spec.Claim)
	earlier := paneKeyThumbprint(&readPaneKey(t, filepath.Join(dir, "launch-3")).PublicKey)
	f.untrackClaim(spec.Claim)
	readProc := f.readProc
	f.readProc = func(path string) ([]byte, error) {
		if path == "/proc/4242/stat" {
			return []byte("4242 (sh) " + strings.Replace(statTail, "1234567", "1234568", 1)), nil
		}
		return readProc(path)
	}
	f.argvs = nil
	spec.Generation = 4
	next, err := f.launchPane(ctx, spec, &start)
	if err != nil {
		t.Fatal(err)
	}
	if keyDir, _ := pairValue(f.pairs(t), "AGENT_SECRETS_KEY_DIR"); keyDir != filepath.Join(dir, "launch-4") {
		t.Fatalf("the next launch is told AGENT_SECRETS_KEY_DIR=%q, want %s", keyDir, filepath.Join(dir, "launch-4"))
	}
	if _, err := os.Stat(filepath.Join(dir, "launch-3")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the key of the earlier launch is still there (%v), want it removed with its launch", err)
	}
	later := paneKeyThumbprint(&readPaneKey(t, filepath.Join(dir, "launch-4")).PublicKey)
	if later == earlier {
		t.Fatal("the next launch has the key of the earlier one, want a key of its own")
	}
	if got := len(b.received("register")); got != 1 {
		t.Errorf("the broker got %d registrations over two launches, want the registrar learned once", got)
	}
	if _, err := f.PrepareSessionAdoption(ctx, runtime.SessionAdoption{Locator: next, Backend: runtime.BackendOmp, Generation: 3, Session: "01a2c573-907b-73c1-982f-1973c7ba6c23"}); err == nil {
		t.Error("the next pane's agent registered a conversation of the earlier launch, want a refusal")
	}
	activate, err := f.PrepareSessionAdoption(ctx, runtime.SessionAdoption{Locator: next, Backend: runtime.BackendOmp, Generation: 4, Session: "01a2c573-907b-73c1-982f-1973c7ba6c24"})
	if err != nil || activate == nil {
		t.Fatalf("PrepareSessionAdoption of the next launch = %v (write: %t)", err, activate != nil)
	}
	if err := activate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.received("register"); len(got) != 2 || got[1].body["thumbprint"] != later || got[1].body["generation"] != float64(4) {
		t.Errorf("the broker got %+v, want the next launch's conversation under its own key at generation 4", got)
	}
	if first.Incarnation == next.Incarnation {
		t.Fatal("the fixture's two launches must have distinct pane incarnations")
	}
}

func TestABrokerPaneWhoseRegistrationIsRefusedDoesNotOpen(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	b.refusal = http.StatusForbidden
	f, _ := brokerPaneRuntime(t, b, url, nil)
	spec := f.spec(t, claim.RoleTester)

	_, err := f.Spawn(context.Background(), spec)

	if err == nil || !strings.Contains(err.Error(), "PANE_REGISTRAR_NOT_LISTED") || !strings.Contains(err.Error(), string(spec.Claim)) {
		t.Fatalf("Spawn over a refused registration = %v, want a failed launch naming the claim and the broker's refusal", err)
	}
	if slices.Contains(b.order(), "tmux new-window") || slices.Contains(b.order(), "tmux split-window") {
		t.Errorf("the tmux server was asked %q, want no pane opened for a launch whose registration was refused", b.order())
	}
}

func TestABootWhoseBrokerDoesNotListTheDaemonIsRefusedAndNamesBrokerPaneRegistrars(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	b.refusal = http.StatusForbidden
	f, _ := brokerPaneRuntime(t, b, url, nil)

	err := f.LearnPaneRegistrar(context.Background())

	if err == nil || !strings.Contains(err.Error(), "BROKER_PANE_REGISTRARS") || !strings.Contains(err.Error(), "PANE_REGISTRAR_NOT_LISTED") {
		t.Fatalf("the boot under a broker that does not list the daemon = %v, want a refusal that names BROKER_PANE_REGISTRARS and the broker's answer", err)
	}
}

func TestABootLearnsThePaneRegistrarOrLeavesItToTheFirstLaunch(t *testing.T) {
	t.Parallel()
	launch := func(t *testing.T, f *fakeServerRuntime) {
		t.Helper()
		spec := f.spec(t, claim.RoleTester)
		spec.AgentProgram, spec.Generation = shimwire.AgentProgramOhMyPi, 3
		if _, err := f.launchPane(context.Background(), spec, &shimwire.LauncherStart{}); err != nil {
			t.Fatalf("launchPane: %v", err)
		}
		if registrar, _ := pairValue(f.pairs(t), paneRegistrarVar); registrar != "system:serviceaccount:legion:box" {
			t.Errorf("the first launcher pane is told %s=%q, want the registrar the broker answered", paneRegistrarVar, registrar)
		}
	}
	t.Run("the broker answers", func(t *testing.T) {
		t.Parallel()
		b, url := newPaneBrokerLog(t)
		f, _ := brokerPaneRuntime(t, b, url, nil)
		if err := f.LearnPaneRegistrar(context.Background()); err != nil {
			t.Fatalf("LearnPaneRegistrar: %v", err)
		}
		learned, released := b.received("register"), b.received("release")
		if len(learned) != 1 || len(released) != 1 || released[0].body["session"] != learned[0].body["session"] {
			t.Fatalf("at boot the broker got the registrations %+v and the releases %+v, want one registration, released at once", learned, released)
		}
		launch(t, f)
		if got := len(b.received("register")); got != 1 {
			t.Errorf("the broker got %d registrations after the first launcher pane, want the one of the boot", got)
		}
	})
	t.Run("the broker is unavailable at boot", func(t *testing.T) {
		t.Parallel()
		b, url := newPaneBrokerLog(t)
		b.refusal, b.refusalCode = http.StatusServiceUnavailable, "BROKER_UNAVAILABLE"
		f, _ := brokerPaneRuntime(t, b, url, nil)
		if err := f.LearnPaneRegistrar(context.Background()); err != nil {
			t.Fatalf("the boot under an unavailable broker = %v, want it to go on", err)
		}
		b.mu.Lock()
		b.refusal = 0
		b.mu.Unlock()
		launch(t, f)
		if got := len(b.received("register")); got != 2 {
			t.Errorf("the broker got %d registrations, want the refused one of the boot and the one of the first launch", got)
		}
	})
	t.Run("the broker cannot be reached", func(t *testing.T) {
		t.Parallel()
		b, _ := newPaneBrokerLog(t)
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		f, _ := brokerPaneRuntime(t, b, closed.URL, nil)
		if err := f.LearnPaneRegistrar(context.Background()); err != nil {
			t.Fatalf("the boot under a broker that cannot be reached = %v, want it to go on", err)
		}
	})
}

func TestBrokerPaneFileSetupFailureStartsNoProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, filename, operation string
	}{
		{name: "agent key", filename: cipherclient.RoleKeyFile, operation: "write the pane's agent-secrets key"},
		{name: "registration record", filename: paneRegistrationFile, operation: "write the record of the pane's registration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, url := newPaneBrokerLog(t)
			f, _ := brokerPaneRuntime(t, b, url, nil)
			spec := f.spec(t, claim.RoleTester)
			if err := os.MkdirAll(filepath.Join(runtime.AgentSecretsDir(f.stateDir, spec.Claim), tc.filename), 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := f.Spawn(t.Context(), spec)
			if err == nil || !strings.Contains(err.Error(), tc.operation) {
				t.Fatalf("Spawn error = %v, want a failure during %s", err, tc.operation)
			}
			if len(b.received("register")) != 0 || opened(f.argvs) ||
				slices.Contains(b.order(), "tmux new-session") {
				t.Fatalf("setup sent a registration or made a pane: %q", b.order())
			}
			if !errors.Is(err, runtime.ErrNoProcessStarted) {
				t.Errorf("Spawn error = %v, want it to match ErrNoProcessStarted", err)
			}
		})
	}
}

func TestABrokerPanesEndReleasesItsRegistration(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"Release", "Stop"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			b, url := newPaneBrokerLog(t)
			f, _ := brokerPaneRuntime(t, b, url, nil)
			spec := f.spec(t, claim.RoleTester)
			spec.Generation = 4
			loc, err := f.Spawn(context.Background(), spec)
			if err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			registered := b.received("register")
			if len(registered) != 1 {
				t.Fatalf("the broker received %d registrations, want one", len(registered))
			}
			if len(b.received("release")) != 0 {
				t.Fatal("the broker received a release while the pane runs")
			}

			if end == "Release" {
				err = f.Release(context.Background(), runtime.Known{Claim: spec.Claim, Locator: &loc})
			} else {
				err = f.Stop(context.Background(), loc)
			}
			if err != nil {
				t.Fatalf("%s: %v", end, err)
			}

			releases := b.received("release")
			if len(releases) != 1 {
				t.Fatalf("the broker received %d releases after the pane's %s, want one", len(releases), end)
			}
			if got := releases[0]; got.body["session"] != registered[0].body["session"] || got.body["generation"] != float64(4) || got.authorization != "Bearer "+paneMachineToken {
				t.Errorf("the release = %+v, want the registered session %v at generation 4 under the box's machine token", got, registered[0].body["session"])
			}
		})
	}
}

func TestABrokerPaneResumeRegistersTheSessionItResumes(t *testing.T) {
	t.Parallel()
	const recorded = "01a1f5de-4835-7667-b005-e99e3e17ee00"
	b, url := newPaneBrokerLog(t)
	f, _ := brokerPaneRuntime(t, b, url, nil)
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSessionFile = filepath.Join(t.TempDir(), "sessions", resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl")
	spec.ResumeSessionID = recorded
	writeSession(t, spec.ResumeSessionFile, time.Now())

	if _, err := f.Resume(context.Background(), nil, spec); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	registrations := b.received("register")
	if len(registrations) != 1 || registrations[0].body["session"] != recorded {
		t.Fatalf("the broker received %+v, want one registration of the session %s", registrations, recorded)
	}
	if command := openedCommand(f); !strings.Contains(command, "--resume="+spec.ResumeSessionFile) || strings.Contains(command, "--session-id") {
		t.Errorf("the pane's command = %q, want it to resume %s and start under no chosen id", command, spec.ResumeSessionFile)
	}
}

func TestABrokerPanesRegistrationIsRenewedWhileItRuns(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	clk := clocktest.New(time.Now())
	f, _ := brokerPaneRuntime(t, b, url, func(o *Options) { o.Clock = clk })
	spec := f.spec(t, claim.RoleTester)
	loc, err := f.Spawn(context.Background(), spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	clk.AwaitArmed(t, "the registration's renewal", 1)

	clk.Advance(cipher.RegistrationRenewal)

	testwait.Eventually(t, "the registration written again", func() bool { return len(b.received("register")) == 2 })
	registrations := b.received("register")
	for _, field := range []string{"session", "thumbprint", "generation"} {
		if registrations[1].body[field] != registrations[0].body[field] {
			t.Errorf("the renewal names %s %v, want the registration's %v", field, registrations[1].body[field], registrations[0].body[field])
		}
	}
	if err := f.Release(context.Background(), runtime.Known{Claim: spec.Claim, Locator: &loc}); err != nil {
		t.Fatalf("Release: %v", err)
	}
	clk.Advance(2 * cipher.RegistrationRenewal)
	if n := len(b.received("register")); n != 2 {
		t.Errorf("the broker received %d registrations after the pane ended, want the two written while it ran", n)
	}
}

func TestABrokerPanesRenewalRefusedForAnExpiredMachineTokenIsWrittenAgain(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	clk := clocktest.New(time.Now())
	f, _ := brokerPaneRuntime(t, b, url, func(o *Options) { o.Clock = clk })
	if _, err := f.Spawn(context.Background(), f.spec(t, claim.RoleTester)); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	clk.AwaitArmed(t, "the registration's renewal", 1)
	b.mu.Lock()
	b.refusal, b.refusalCode = http.StatusUnauthorized, "MACHINE_TOKEN_EXPIRED"
	b.mu.Unlock()

	clk.Advance(cipher.RegistrationRenewal)

	testwait.Eventually(t, "the renewal refused for the expired token", func() bool { return len(b.received("register")) == 2 })
	clk.AwaitArmed(t, "the renewal's retry after the expired machine token", 1)
	b.mu.Lock()
	b.refusal = 0
	b.mu.Unlock()
	clk.Advance(paneRetryMax)
	testwait.Eventually(t, "the registration written again after the refusal", func() bool { return len(b.received("register")) == 3 })
}

func TestAnAdoptedBrokerPaneKeepsItsRegistrationAndReleasesIt(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	first, _ := brokerPaneRuntime(t, b, url, nil)
	spec := first.spec(t, claim.RoleTester)
	spec.Generation = 9
	loc, err := first.Spawn(context.Background(), spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	registered := b.received("register")
	if len(registered) != 1 {
		t.Fatalf("the broker received %d registrations at the launch, want one", len(registered))
	}
	launched := registered[0]
	restarted, _ := brokerPaneRuntime(t, b, url, func(o *Options) { o.StateDir = first.stateDir })
	paneStillRuns(restarted)
	known := runtime.Known{Claim: spec.Claim, Locator: &loc}

	if err := restarted.ReconcileOrphans(context.Background(), []runtime.Known{known}, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}

	testwait.Eventually(t, "the adopted pane's registration written", func() bool { return len(b.received("register")) == 2 })
	adopted := b.received("register")[1]
	for _, field := range []string{"session", "thumbprint", "generation"} {
		if adopted.body[field] != launched.body[field] {
			t.Errorf("the adoption's write names %s %v, want the launch's %v", field, adopted.body[field], launched.body[field])
		}
	}
	if err := restarted.Release(context.Background(), known); err != nil {
		t.Fatalf("Release: %v", err)
	}
	releases := b.received("release")
	if len(releases) != 1 || releases[0].body["session"] != launched.body["session"] || releases[0].body["generation"] != float64(9) {
		t.Errorf("the broker received the releases %+v, want one of the launch's session at generation 9", releases)
	}
}

func TestAnAdoptedBrokerPaneLetGoReleasesItsRegistration(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	first, _ := brokerPaneRuntime(t, b, url, nil)
	spec := first.spec(t, claim.RoleTester)
	loc, err := first.Spawn(context.Background(), spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	restarted, _ := brokerPaneRuntime(t, b, url, func(o *Options) { o.StateDir = first.stateDir })
	paneStillRuns(restarted)
	if err := restarted.ReconcileOrphans(context.Background(), []runtime.Known{{Claim: spec.Claim, Locator: &loc}}, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}
	testwait.Eventually(t, "the adopted pane's registration written", func() bool { return len(b.received("register")) == 2 })

	restarted.adoptExactly(nil)

	releases := b.received("release")
	if len(releases) != 1 || releases[0].body["session"] != b.received("register")[0].body["session"] {
		t.Errorf("the broker received the releases %+v after the adopted pane was let go, want one of its session", releases)
	}
}

func TestAKnownClaimWhosePaneEndedIsNotRegisteredAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, program string
		agentEnded    bool
	}{
		{name: "an Oh My Pi pane that ended"},
		{name: "a launcher pane that ended", program: shimwire.AgentProgramOhMyPi},
		{name: "a launcher pane whose agent ended", program: shimwire.AgentProgramOhMyPi, agentEnded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, url := newPaneBrokerLog(t)
			first, _ := brokerPaneRuntime(t, b, url, nil)
			spec := first.spec(t, claim.RoleTester)
			spec.AgentProgram, spec.Generation = tc.program, 5
			var loc runtime.Locator
			var err error
			if tc.program == "" {
				loc, err = first.Spawn(ctx, spec)
			} else {
				loc, err = first.launchPane(ctx, spec, &shimwire.LauncherStart{})
			}
			if err != nil {
				t.Fatalf("the launch: %v", err)
			}
			if tc.program != "" {
				activate, err := first.PrepareSessionAdoption(ctx, runtime.SessionAdoption{Locator: loc, Backend: spec.Backend, Generation: 5, Session: "01a2d600-ac11-7000-8000-000000000005"})
				if err != nil || activate == nil {
					t.Fatalf("PrepareSessionAdoption = %v (write: %t)", err, activate != nil)
				}
				if err := activate(ctx); err != nil {
					t.Fatal(err)
				}
			}
			record := filepath.Join(runtime.AgentSecretsDir(first.stateDir, spec.Claim), paneRegistrationFile)
			raw, err := os.ReadFile(record)
			var recorded paneRegistration
			if err != nil || json.Unmarshal(raw, &recorded) != nil || recorded.Session == "" {
				t.Fatalf("the launch left no record of its registration: %s (%v)", raw, err)
			}
			written, released := len(b.received("register")), len(b.received("release"))
			restarted, _ := brokerPaneRuntime(t, b, url, func(o *Options) { o.StateDir = first.stateDir })
			if tc.agentEnded {
				paneStillRuns(restarted)
				issue, _ := spec.Claim.Issue()
				session := restarted.paneLaunchers.Accept(spec.Claim, issue, time.Time{}, shimwire.LauncherHello{PodUID: loc.LauncherID(), LauncherID: loc.LauncherID()})
				server, peer := net.Pipe()
				t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
				go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
				if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 5}}); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the launcher's report that its agent ended", func() bool {
					state, connected := restarted.paneLaunchers.State(spec.Claim, loc.LauncherID())
					return connected && state.LastExit != nil
				})
			} else {
				readProc := restarted.readProc
				restarted.readProc = func(path string) ([]byte, error) {
					if path == "/proc/4242/stat" {
						return nil, os.ErrNotExist
					}
					return readProc(path)
				}
			}
			known := runtime.Known{Claim: spec.Claim, Locator: &loc, Backend: spec.Backend, Generation: 5}

			for sweep := 1; sweep <= 2; sweep++ {
				if err := restarted.ReconcileOrphans(ctx, []runtime.Known{known}, 0); err != nil {
					t.Fatalf("ReconcileOrphans %d: %v", sweep, err)
				}
			}

			restarted.paneMu.Lock()
			kept := restarted.paneSessions[spec.Claim]
			restarted.paneMu.Unlock()
			if kept != nil {
				t.Errorf("after a restart the daemon keeps writing the registration of the session %s, whose pane ended, want no registration kept", kept.registration.Session)
			}
			if got := len(b.received("register")); got != written {
				t.Errorf("the broker got %d registrations after the restart, want the %d written before the pane ended", got, written)
			}
			releases := b.received("release")[released:]
			if len(releases) != 1 || releases[0].body["session"] != recorded.Session || releases[0].body["generation"] != float64(5) {
				t.Errorf("over two orphan sweeps after the restart the broker got the releases %+v, want one of the recorded session %s at generation 5", releases, recorded.Session)
			}
			if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the record of the released registration is still there (%v), want it removed with the release", err)
			}
		})
	}
}

func TestARenewalKeptForAPaneNoLongerWatchedIsReleasedAtOnce(t *testing.T) {
	t.Parallel()
	b, url := newPaneBrokerLog(t)
	f, _ := brokerPaneRuntime(t, b, url, nil)
	token := claim.Token("legion-omp-legion-43-tester")
	reg := paneRegistration{Session: "01a29f00-0000-7000-8000-000000000001", Thumbprint: strings.Repeat("A", 43), Generation: 4}

	f.keepPaneSession(token, "4242/99", reg, false)

	testwait.Eventually(t, "the unwatched pane's registration released", func() bool { return len(b.received("release")) == 1 })
	if got := b.received("release")[0].body["session"]; got != reg.Session {
		t.Errorf("the broker released %v, want the unwatched pane's session %s", got, reg.Session)
	}
}

func TestNewRefusesAPaneVariableTheBrokerSets(t *testing.T) {
	t.Parallel()
	_, url := newPaneBrokerLog(t)
	environ, _ := brokerEnviron(t, url)
	const want = "tmux runtime: pane variable AGENT_SECRETS_KEY_DIR is one the runtime sets on every pane itself"
	for _, broker := range []bool{true, false} {
		bin, err := stubTmuxBin()
		if err != nil {
			t.Fatal(err)
		}
		opts := Options{
			Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
			EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
			Conns: fake.NewConns(), Environ: environ, TmuxPath: filepath.Join(bin, "tmux"),
			Executable: func() (string, error) { return "/opt/legion", nil }, Log: quietLog(),
			DispatchURL: "https://dispatch.example", DispatchTokenFile: "/state/secrets/dispatch-token", DispatchTokenBroker: broker,
			PaneEnv: map[string]string{"AGENT_SECRETS_KEY_DIR": "/srv/keys"},
		}
		_, err = New(opts)
		switch {
		case broker && (err == nil || err.Error() != want):
			t.Errorf("New under dispatch_token_broker = %v, want the refusal %q", err, want)
		case !broker && err != nil:
			t.Errorf("New without dispatch_token_broker = %v, want it built", err)
		}
	}
}
