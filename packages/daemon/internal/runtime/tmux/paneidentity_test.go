package tmux

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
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

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// paneBrokerLog is the secrets broker a broker pane's launch registers at, serving the two
// pane-session routes as the contract writes them, and the record, in the one order they happened,
// of its calls and of every command the runtime handed the private tmux server ("tmux <verb>").
// refusal, when set, is the status every registration is refused with, as 403
// PANE_REGISTRAR_NOT_LISTED.
type paneBrokerLog struct {
	t *testing.T

	mu      sync.Mutex
	events  []string
	calls   []paneBrokerCall
	refusal int
	// refusalCode is the code a refused registration carries, PANE_REGISTRAR_NOT_LISTED where "".
	refusalCode string
}

// paneBrokerCall is one call the broker received: "register" or "release", its credential headers
// and its body.
type paneBrokerCall struct {
	route, authorization, tokenType string
	body                            map[string]any
}

// paneMachineToken is the box's machine identity as its projected token file holds it.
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

// brokerEnviron is a daemon environment under dispatch_token_broker: the broker at url, and the
// box's machine identity, a projected token in tokenFile, with an audience beside it, which the
// kubernetes identity does not read and no pane may be told either.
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

// brokerPaneRuntime is a fake server runtime under dispatch_token_broker, its Dispatch at
// https://dispatch.example and its broker b at url, whose every tmux command is noted in b's order.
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

// paneKeyThumbprint is the RFC 7638 thumbprint of an EC P-256 public key, from the members the RFC
// names: SHA-256 over {"crv","kty","x","y"} in that order with no white space, base64url with no
// padding.
func paneKeyThumbprint(pub *ecdsa.PublicKey) string {
	b64 := base64.RawURLEncoding.EncodeToString
	x, y := pub.X.FillBytes(make([]byte, 32)), pub.Y.FillBytes(make([]byte, 32))
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + b64(x) + `","y":"` + b64(y) + `"}`))
	return b64(sum[:])
}

// readPaneKey is the P-256 key in dir's key.pem, as `agent-secrets` reads it: one PKCS#8 PEM block.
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

// Under dispatch_token_broker a fresh Oh My Pi pane gets a Dispatch identity of its own before it
// opens: the launch writes a key of the pane's own into a key directory of the pane's own under
// the state directory, which only the daemon's user enters with no pane user, chooses the Oh My Pi
// session the pane starts under, and registers at the secrets broker, under the box's machine
// identity, that the session may trade with that key at the launch's generation — and only then
// opens the pane. The pane starts Oh My Pi with `--session-id <that session>`, and is told the
// broker, the pane identity kind (AGENT_SECRETS_MACHINE_IDENTITY=pane), the registrar the broker
// answered at that registration (AGENT_SECRETS_PANE_REGISTRAR), its key directory and
// DISPATCH_TOKEN_BROKER=1. It is told nothing of the box's machine identity — no token file, no
// audience — and no DISPATCH_TOKEN_FILE, and no file the launch wrote holds the machine token: a
// pane holding that token could trade it for the daemon's own entry, legion-daemon:<project>.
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

func TestABrokerPaneStartsUnderTheReservedSession(t *testing.T) {
	t.Parallel()
	broker, endpoint := newPaneBrokerLog(t)
	f, _ := brokerPaneRuntime(t, broker, endpoint, nil)
	spec := f.spec(t, claim.RoleTester)
	const reserved = "0149118c-5d06-43bb-8027-50f529d29856"
	spec.Session.SessionID = reserved
	if _, err := f.Spawn(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if calls := broker.received("register"); len(calls) != 1 || calls[0].body["session"] != reserved {
		t.Fatal("broker did not register the reserved session exactly once")
	}
	if command := f.paneCommand(t); !strings.Contains(command, " --session-id "+reserved+" ") {
		t.Fatal("the pane did not start under the registered session")
	}
}

// A pane whose registration the broker refuses — here a registrar it does not list yet — is a
// failed launch: no pane opens with the shared bearer in its place, or with no identity at all.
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

// A broker pane's end releases its registration at the broker, by its session and the launch's
// generation, so a key left behind trades nothing: the claim's Release, and its Suspend, each end
// the pane and release.
func TestABrokerPanesEndReleasesItsRegistration(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"Release", "Suspend"} {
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
				err = f.Suspend(context.Background(), loc)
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

// A resume of a broker pane registers the session it resumes, so the pane's `dispatch` trades under
// the session it runs: the id the claim recorded beside the file where it recorded one, else the
// id the Oh My Pi file's name `<timestamp>_<id>.jsonl` gives. The pane resumes the file the launch
// found, and starts under no chosen id.
func TestABrokerPaneResumeRegistersTheSessionItResumes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recorded, want string
	}{
		{"the file's name alone", "", resumeSessionID},
		{"the id the claim recorded", "01a1f5de-4835-7667-b005-e99e3e17ee00", "01a1f5de-4835-7667-b005-e99e3e17ee00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, url := newPaneBrokerLog(t)
			f, _ := brokerPaneRuntime(t, b, url, nil)
			spec := f.spec(t, claim.RoleTester)
			spec.ResumeSessionFile = filepath.Join(t.TempDir(), "sessions", resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl")
			spec.ResumeSessionID = tc.recorded
			writeSession(t, spec.ResumeSessionFile, time.Now())

			if _, err := f.Resume(context.Background(), nil, spec); err != nil {
				t.Fatalf("Resume: %v", err)
			}

			registrations := b.received("register")
			if len(registrations) != 1 || registrations[0].body["session"] != tc.want {
				t.Fatalf("the broker received %+v, want one registration of the session %s", registrations, tc.want)
			}
			if command := openedCommand(f); !strings.Contains(command, "--resume="+spec.ResumeSessionFile) || strings.Contains(command, "--session-id") {
				t.Errorf("the pane's command = %q, want it to resume %s and start under no chosen id", command, spec.ResumeSessionFile)
			}
		})
	}
}

// A broker pane's registration is written again every cipher.RegistrationRenewal while the pane
// runs, with the same session, key and generation, since the broker honours a registration only a
// day past its last write and a pane can outlive a day; its end stops the renewal.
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

// A renewal the broker refuses because the box's machine token has expired (401
// MACHINE_TOKEN_EXPIRED) is written again on the retry's backoff, with the token the identity reads
// then, rather than ending the renewal for good: the broker's own text says the daemon retries it,
// and a renewal that stopped would leave the pane's trades refused a day after its last write.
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

// A daemon that restarts over a broker pane it adopts keeps that pane's registration written —
// once at the adoption, since the earlier daemon's last write may be hours old, and on the renewal's
// schedule from then on — and releases it at the pane's end, from the record the launch left beside
// the pane's key: the same session, key and generation the launch registered.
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

// An adopted broker pane that a later sweep no longer names (adoptExactly lets it go, as for a
// claim retired between two sweeps) ends the registration the runtime keeps for it: its renewal
// stops and the broker is told to release it, as when a watched pane is found gone.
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

// The process watch owns the registration: a renewal kept for an incarnation the runtime no longer
// watches — a sweep found the pane gone between the watch's publication and the renewal, at a
// launch or at an adoption — ends at once and is released, whichever caller kept it.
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

// A runtime under dispatch_token_broker that has no box identity to give its panes is refused when
// it is built, naming what is missing, rather than at each launch: no machine identity, no broker,
// and no Dispatch to trade for.
func TestNewRefusesABrokerRuntimeWithNoIdentityToGiveItsPanes(t *testing.T) {
	t.Parallel()
	_, url := newPaneBrokerLog(t)
	environ, _ := brokerEnviron(t, url)
	without := func(name string) []string {
		return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
	}
	for _, tc := range []struct {
		name, want, dispatch string
		environ              []string
	}{
		{"no machine identity", "AGENT_SECRETS_MACHINE_IDENTITY", "https://dispatch.example", without("AGENT_SECRETS_MACHINE_IDENTITY")},
		{"no broker", "AGENT_SECRETS_URL", "https://dispatch.example", without("AGENT_SECRETS_URL")},
		{"no Dispatch", "dispatch_url", "", environ},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bin, err := stubTmuxBin()
			if err != nil {
				t.Fatal(err)
			}
			opts := Options{
				Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
				EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
				Conns: fake.NewConns(), Environ: tc.environ, TmuxPath: filepath.Join(bin, "tmux"),
				Executable: func() (string, error) { return "/opt/legion", nil }, Log: quietLog(), DispatchTokenBroker: true,
			}
			if tc.dispatch != "" {
				opts.DispatchURL, opts.DispatchTokenFile = tc.dispatch, "/state/secrets/dispatch-token"
			}
			if _, err := New(opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New under dispatch_token_broker with %s = %v, want a refusal naming %s", tc.name, err, tc.want)
			}
		})
	}
}
