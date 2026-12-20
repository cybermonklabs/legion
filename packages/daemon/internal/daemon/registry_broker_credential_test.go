package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The registry routes the mirror of project example writes, and the token the broker mints on a
// trade after the first in the re-trade tests.
const (
	registryProjectPath  = "/v1/legion/projects/example"
	registryBatchPath    = "/v1/legion/agents"
	registryEntryPath    = "/v1/legion/agents/sessions/ses_registry_new"
	renewedRegistryToken = "renewed-registry-token"
)

// registryWrites are the mirror's first three writes, in the order its Run makes them: the
// heartbeat, the boot batch of the recorded history, then the queued registration.
var registryWrites = []string{
	http.MethodPut + " " + registryProjectPath,
	http.MethodPut + " " + registryBatchPath,
	http.MethodPut + " " + registryEntryPath,
}

// checkRegistryCredential is the stand-in listener's admission check for the three registry
// routes. The expected origin is the server's own, not a value supplied in the request.
func checkRegistryCredential(r *http.Request, origin, token string, bearer bool) error {
	if r.Method != http.MethodPut {
		return fmt.Errorf("registry method %q, want PUT", r.Method)
	}
	switch r.URL.EscapedPath() {
	case registryProjectPath, registryBatchPath, registryEntryPath:
	default:
		return fmt.Errorf("unexpected registry path %q", r.URL.EscapedPath())
	}
	if bearer {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("DPoP") != "" {
			return fmt.Errorf("registry request lacks the shared bearer or carries a proof")
		}
		return nil
	}
	if r.Header.Get("Authorization") != "DPoP "+token {
		return fmt.Errorf("registry request lacks the expected broker credential")
	}
	signed, err := jose.ParseSigned(r.Header.Get("DPoP"), []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return fmt.Errorf("registry proof is not one signed ES256 object")
	}
	header := signed.Signatures[0].Protected
	if header.JSONWebKey == nil || header.ExtraHeaders["typ"] != "dpop+jwt" {
		return fmt.Errorf("registry proof lacks its public key or type")
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		return fmt.Errorf("registry proof signature is invalid: %w", err)
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		ATH string `json:"ath"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return fmt.Errorf("registry proof claims do not decode: %w", err)
	}
	hash := sha256.Sum256([]byte(token))
	if claims.HTM != http.MethodPut || claims.HTU != origin+r.URL.EscapedPath() || claims.ATH != base64.RawURLEncoding.EncodeToString(hash[:]) {
		return fmt.Errorf("registry proof does not bind this method, URL and token")
	}
	return nil
}

// freshRegistryProof is a DPoP proof signed by a new ES256 key that it carries as its jwk, naming
// method, target and the hash of token: what a client that chose those three would present.
func freshRegistryProof(t *testing.T, method, target, token string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate a proof key: %v", err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		t.Fatalf("build a proof signer: %v", err)
	}
	hash := sha256.Sum256([]byte(token))
	claims, err := json.Marshal(map[string]any{
		"jti": strconv.FormatInt(time.Now().UnixNano(), 10), "htm": method, "htu": target,
		"iat": time.Now().Unix(), "ath": base64.RawURLEncoding.EncodeToString(hash[:]),
	})
	if err != nil {
		t.Fatalf("encode the proof claims: %v", err)
	}
	signed, err := signer.Sign(claims)
	if err != nil {
		t.Fatalf("sign the proof: %v", err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatalf("serialize the proof: %v", err)
	}
	return compact
}

// checkRegistryAdmissionControls shows the stand-in's admission check can refuse: the daemon's
// own presentation is admitted, and each row changes one binding of it, which the same check must
// refuse. The method row is a PUT whose own valid proof names POST, so only the check of the
// proof's htm can refuse it; a fresh proof naming PUT, admitted, is its control.
func checkRegistryAdmissionControls(t *testing.T, origin string, recorded listenerRequest) {
	t.Helper()
	request := httptest.NewRequest(recorded.method, origin+recorded.path, nil)
	request.Header = recorded.header.Clone()
	if err := checkRegistryCredential(request, origin, daemonBrokerToken, false); err != nil {
		t.Fatalf("the listener refused its valid control: %v", err)
	}
	fresh := func(method string) *http.Request {
		r := httptest.NewRequest(http.MethodPut, origin+recorded.path, nil)
		r.Header.Set("Authorization", "DPoP "+daemonBrokerToken)
		r.Header.Set("DPoP", freshRegistryProof(t, method, origin+recorded.path, daemonBrokerToken))
		return r
	}
	if err := checkRegistryCredential(fresh(http.MethodPut), origin, daemonBrokerToken, false); err != nil {
		t.Fatalf("the listener refused a fresh proof naming PUT, the method row's control: %v", err)
	}
	for _, tc := range []struct {
		name    string
		token   string
		request func() *http.Request
	}{
		{"missing proof", daemonBrokerToken, func() *http.Request {
			r := request.Clone(request.Context())
			r.Header.Del("DPoP")
			return r
		}},
		{"a proof naming POST", daemonBrokerToken, func() *http.Request { return fresh(http.MethodPost) }},
		{"wrong URL", daemonBrokerToken, func() *http.Request {
			r := request.Clone(request.Context())
			r.URL.Path = registryBatchPath
			if recorded.path == registryBatchPath {
				r.URL.Path = registryProjectPath
			}
			return r
		}},
		{"wrong token hash", "another-token", func() *http.Request {
			r := request.Clone(request.Context())
			r.Header.Set("Authorization", "DPoP another-token")
			return r
		}},
		{"wrong signature", daemonBrokerToken, func() *http.Request {
			r := request.Clone(request.Context())
			parts := strings.Split(r.Header.Get("DPoP"), ".")
			first := "A"
			if strings.HasPrefix(parts[2], first) {
				first = "B"
			}
			parts[2] = first + parts[2][1:]
			r.Header.Set("DPoP", strings.Join(parts, "."))
			return r
		}},
	} {
		if err := checkRegistryCredential(tc.request(), origin, tc.token, false); err == nil {
			t.Errorf("the listener admitted a registry request with %s", tc.name)
		}
	}
}

// registryAttempt is one registry write the stand-in received, and why it refused it: "" for a
// write it admitted.
type registryAttempt struct {
	request listenerRequest
	refusal string
}

// registryStandIn is the Envoy listener's registry as the mirror's writes reach it. It records
// every write it is sent, admitted or refused, before it answers, so a test can wait on the
// writes a broken credential sends as well as on those a sound one does.
type registryStandIn struct {
	*httptest.Server
	mu       sync.Mutex
	attempts []registryAttempt
}

// newRegistryStandIn answers each write after checkRegistryCredential: token(n) is the credential
// the nth write, counting from zero, must present, and answer(w, n) answers one it admits. A
// refused write is answered 401 with no code, as a listener refuses a credential. A role lookup,
// which the boot makes under a broker token, names a live holder and is not a registry write.
func newRegistryStandIn(t *testing.T, bearer bool, token func(n int) string, answer func(w http.ResponseWriter, n int)) *registryStandIn {
	t.Helper()
	s := &registryStandIn{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`)
			return
		}
		s.mu.Lock()
		n := len(s.attempts)
		refusal := ""
		if err := checkRegistryCredential(r, s.URL, token(n), bearer); err != nil {
			refusal = err.Error()
		}
		s.attempts = append(s.attempts, registryAttempt{request: listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()}, refusal: refusal})
		s.mu.Unlock()
		if refusal != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid registry credential"}`)
			return
		}
		answer(w, n)
	}))
	s.Start()
	t.Cleanup(s.Close)
	return s
}

// received is every registry write the stand-in has received, in order.
func (s *registryStandIn) received() []registryAttempt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.attempts)
}

// settled reports whether the stand-in has received n registry writes or refused any: a sound
// credential reaches n at once, and a broken one is refused on its first write, so a wait on it
// ends within moments either way, never on the mirror's minute retry.
func (s *registryStandIn) settled(n int) bool {
	attempts := s.received()
	return len(attempts) >= n || slices.ContainsFunc(attempts, func(a registryAttempt) bool { return a.refusal != "" })
}

// describeRegistryAttempts names each write for a failure message: its route, its Authorization
// header and the stand-in's verdict.
func describeRegistryAttempts(attempts []registryAttempt) string {
	lines := make([]string, 0, len(attempts))
	for i, a := range attempts {
		verdict := "admitted"
		if a.refusal != "" {
			verdict = "refused: " + a.refusal
		}
		lines = append(lines, fmt.Sprintf("%d: %s %s, Authorization %q (%s)", i, a.request.method, a.request.path, a.request.header.Get("Authorization"), verdict))
	}
	return "[" + strings.Join(lines, "; ") + "]"
}

// requireRegistryWrites fails unless the stand-in admitted every registry write it received, and
// the first of them are want, in order.
func requireRegistryWrites(t *testing.T, attempts []registryAttempt, want []string) {
	t.Helper()
	for i, a := range attempts {
		if a.refusal != "" {
			t.Fatalf("the listener refused registry write %d: %s; received %s", i, a.refusal, describeRegistryAttempts(attempts))
		}
	}
	if len(attempts) < len(want) {
		t.Fatalf("the listener received %s, want the writes %v", describeRegistryAttempts(attempts), want)
	}
	for i, route := range want {
		if got := attempts[i].request.method + " " + attempts[i].request.path; got != route {
			t.Fatalf("registry write %d = %s, want %s; received %s", i, got, route, describeRegistryAttempts(attempts))
		}
	}
}

// answerNotActive is the listener's answer to a broker token the broker ended early.
func answerNotActive(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
}

// registryCredentialStore seeds a history entry and returns a second registration to queue.
func registryCredentialStore(t *testing.T) (*store.Store, store.AgentConversation) {
	t.Helper()
	st, err := store.Open(t.Context(), testDSN(t))
	if err != nil {
		t.Fatalf("open the conversation store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the conversation store: %v", err)
	}
	now := time.Now().UTC()
	row := store.AgentConversation{
		Session: "ses_registry_boot", Project: "example", Role: claim.RoleController,
		Token: claim.ControllerToken("example"), Harness: runtime.BackendOmp,
		Location: "/sessions/boot.jsonl", StartedAt: now, RecordedAt: now,
	}
	if _, err := st.RegisterConversation(t.Context(), row); err != nil {
		t.Fatalf("record the boot conversation: %v", err)
	}
	row.Session, row.Location = "ses_registry_new", "/sessions/new.jsonl"
	return st, row
}

// runRegistryCredentialMirror uses the daemon's registryRecorder, not a separately built writer.
func runRegistryCredentialMirror(t *testing.T, cfg config.Config, credential listenerCredential, st *store.Store, row store.AgentConversation, log *slog.Logger) {
	t.Helper()
	recorder := registryRecorder(cfg, plan{project: "example", listener: credential}, st, nil, log)
	if recorder.Mirror == nil {
		t.Fatal("the daemon built no registry mirror")
	}
	recorder.Mirror.Put(row)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		recorder.Mirror.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// The three registry writes go through the very listener credential settled at daemon boot, and
// the stand-in admits each only after checking it. The bearer cases are the control. With
// p.listener.transport removed from registryRecorder, the broker case's first write carries no
// credential, the stand-in refuses it, and requireRegistryWrites fails at once, while the bearer
// cases still pass.
func TestRegistryMirrorPresentsTheDaemonListenerCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bearer bool
		tmux   bool
	}{
		{name: "broker token"},
		{name: "control: shared bearer under kubernetes", bearer: true},
		{name: "control: shared bearer under tmux", bearer: true, tmux: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newCredentialBroker(t, mintsTheDaemonsToken)
			token := daemonBrokerToken
			if tc.bearer {
				token = "envoy-bearer"
			}
			listener := newRegistryStandIn(t, tc.bearer, func(int) string { return token }, func(w http.ResponseWriter, _ int) { w.WriteHeader(http.StatusOK) })
			cfg := listenerBrokerConfig(listener.URL)
			if tc.tmux {
				cfg.Runtime = config.Runtime{Name: "tmux"}
			}
			bearer := ""
			if tc.bearer {
				cfg.EnvoyTokenFile, bearer = "/var/run/legion/ENVOY_TOKEN", "envoy-bearer"
			}
			credentials, err := settleCredentials(t.Context(), cfg, bearer, "", getenvOf(podIdentity(t, broker.url)), quietLogger())
			if err != nil {
				t.Fatalf("settle listener credential: %v", err)
			}
			st, row := registryCredentialStore(t)
			runRegistryCredentialMirror(t, cfg, credentials.listener, st, row, quietLogger())
			testwait.Eventually(t, "three registry writes, or a refused one", func() bool { return listener.settled(len(registryWrites)) })
			attempts := listener.received()
			requireRegistryWrites(t, attempts, registryWrites)
			if !tc.bearer {
				checkRegistryAdmissionControls(t, listener.URL, attempts[0].request)
			}
			wantTrades := int64(1)
			if tc.bearer {
				wantTrades = 0
			}
			if trades := broker.trades.Load(); trades != wantTrades {
				t.Fatalf("broker trades = %d, want %d", trades, wantTrades)
			}
		})
	}
}

// The first registry write presents the boot token and is answered with the listener's not-active
// code, so the next write must trade again; the broker refuses that trade, and the write reaches
// no listener at all, rather than sending the dropped token or no credential. The wait ends on the
// refused re-trade's own log line, or on a second write in any form, so a token transport that
// sends the write anyway fails the count below within moments.
func TestRegistryMirrorSendsNothingWhenRetradeIsRefused(t *testing.T) {
	t.Parallel()
	const (
		transportFailure = "legion daemon could not write to the agent registry; trying again"
		batchRefused     = "the Envoy listener refuses the daemon's credential on " + http.MethodPut + " " + registryBatchPath + ";"
	)
	broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
		if n == 0 {
			return mintsTheDaemonsToken(n)
		}
		return http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "exchange refused"}
	})
	listener := newRegistryStandIn(t, false, func(int) string { return daemonBrokerToken }, func(w http.ResponseWriter, _ int) { answerNotActive(w) })
	cfg := listenerBrokerConfig(listener.URL)
	credentials, err := settleCredentials(t.Context(), cfg, "", "", getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("settle listener credential: %v", err)
	}
	st, row := registryCredentialStore(t)
	var logged testlog.Buffer
	runRegistryCredentialMirror(t, cfg, credentials.listener, st, row, slog.New(slog.NewTextHandler(&logged, nil)))
	testwait.Eventually(t, "the refused re-trade, or a second registry write", func() bool {
		if listener.settled(2) {
			return true
		}
		text := logged.String()
		return broker.trades.Load() >= 2 && (strings.Contains(text, transportFailure) || strings.Contains(text, batchRefused))
	})
	attempts := listener.received()
	if len(attempts) != 1 {
		t.Fatalf("the listener received %s, want the first registry write alone: a refused re-trade sends nothing", describeRegistryAttempts(attempts))
	}
	if attempts[0].refusal != "" || attempts[0].request.method+" "+attempts[0].request.path != registryWrites[0] {
		t.Fatalf("the listener received %s, want %s admitted under the boot token", describeRegistryAttempts(attempts), registryWrites[0])
	}
	if trades := broker.trades.Load(); trades < 2 {
		t.Fatalf("broker trades = %d, want the boot trade and the refused re-trade", trades)
	}
	if !strings.Contains(logged.String(), transportFailure) {
		t.Fatalf("the mirror logged\n%s\nwant the refused re-trade logged as a write that reached no listener", logged.String())
	}
}

// After the listener marks the boot token inactive, the mirror's next registry write trades for
// and presents the new token, with a proof for that write rather than the refused request. A
// transport that kept presenting the boot token is refused on its second write, which ends the wait
// at once and fails requireRegistryWrites.
func TestRegistryMirrorRetradesAnInactiveToken(t *testing.T) {
	t.Parallel()
	broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
		if n == 0 {
			return mintsTheDaemonsToken(n)
		}
		return http.StatusOK, map[string]any{
			"access_token": renewedRegistryToken, "token_type": "DPoP", "expires_in": 3600,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		}
	})
	listener := newRegistryStandIn(t, false, func(n int) string {
		if n == 0 {
			return daemonBrokerToken
		}
		return renewedRegistryToken
	}, func(w http.ResponseWriter, n int) {
		if n == 0 {
			answerNotActive(w)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	cfg := listenerBrokerConfig(listener.URL)
	credentials, err := settleCredentials(t.Context(), cfg, "", "", getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("settle listener credential: %v", err)
	}
	st, row := registryCredentialStore(t)
	runRegistryCredentialMirror(t, cfg, credentials.listener, st, row, quietLogger())
	testwait.Eventually(t, "three registry writes, or a refused one", func() bool { return listener.settled(len(registryWrites)) })
	requireRegistryWrites(t, listener.received(), registryWrites)
	if trades := broker.trades.Load(); trades != 2 {
		t.Fatalf("broker trades = %d, want the boot trade and the re-trade", trades)
	}
}
