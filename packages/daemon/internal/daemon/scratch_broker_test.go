package daemon

import (
	"crypto"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

func rigSandboxOptions(cfg config.Config, k config.Kubernetes, project string, lookup func(string) (string, bool), log *slog.Logger) (sandbox.Options, error) {
	opts, err := sandboxOptions(cfg, k, project, sandbox.DispatchCredential{Broker: cfg.DispatchTokenBroker}, lookup, log)
	if err == nil && (k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience == "") {
		opts.DispatchURL, opts.Dispatch = "", sandbox.DispatchCredential{}
	}
	return opts, err
}

const (
	scratchBrokerAccount  = "scratch-broker-account"
	scratchBrokerOperator = "scratch-operator@example.test"
)

type scratchBroker struct {
	url, accountFile, machineTokenFile string
	tokens                             sync.Map

	panesMu sync.Mutex
	panes   map[scratchPaneKey]scratchPaneRow
}

const (
	scratchPaneSessionTokenType = "urn:envoy:params:oauth:token-type:pane-session"
	scratchPaneRegistrar        = "account:scratch-daemon"
	scratchPaneRetention        = 24 * time.Hour
	scratchPersonPodPrefix      = "pod/"
)

var scratchThumbprintShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

type scratchPaneKey struct{ registrar, session string }

type scratchPaneRow struct {
	thumbprint string
	generation int64
	expiresAt  time.Time
	released   bool
}

func (row scratchPaneRow) live(now time.Time) bool {
	return !row.released && now.Before(row.expiresAt)
}

var (
	testBrokerOnce sync.Once
	testBroker     *scratchBroker
)

func sharedScratchBroker() *scratchBroker {
	testBrokerOnce.Do(func() {
		dir, err := testbuild.Dir()
		if err == nil {
			dir, err = os.MkdirTemp(dir, "scratch-broker-")
		}
		if err != nil {
			panic(err)
		}
		b := &scratchBroker{accountFile: filepath.Join(dir, "account-token"), machineTokenFile: filepath.Join(dir, "machine-token"), panes: map[scratchPaneKey]scratchPaneRow{}}
		for path, value := range map[string]string{b.accountFile: scratchBrokerAccount, b.machineTokenFile: "scratch-daemon-subject-token"} {
			if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
				panic(err)
			}
		}
		b.url = httptest.NewServer(http.HandlerFunc(b.serve)).URL
		testBroker = b
	})
	return testBroker
}

func (b *scratchBroker) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/token" && r.ParseForm() == nil:
		b.trade(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/introspect" && r.Header.Get("Authorization") == "Bearer "+scratchBrokerAccount && r.ParseForm() == nil:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(b.answer(r.PostForm.Get("token")))
	case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/exchange/pane-sessions":
		b.registerPane(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/exchange/pane-sessions/release":
		b.releasePane(w, r)
	default:
		http.Error(w, "unexpected broker request", http.StatusBadRequest)
	}
}

func (b *scratchBroker) trade(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	jkt, session := proofThumbprint(r.Header.Get("DPoP")), r.PostForm.Get("session")
	if jkt == "" || session == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request", "error_description": "the trade needs a DPoP proof of a key and a session"})
		return
	}
	if r.PostForm.Get("subject_token_type") == scratchPaneSessionTokenType && !b.paneAdmits(r.PostForm.Get("subject_token"), session, jkt) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "no live pane session registration admits this trade's session for this machine and the key this trade proved"})
		return
	}
	project, daemon := strings.CutPrefix(session, dispatch.DaemonSession(""))
	if !daemon {
		project = ""
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": b.mint(session, project, daemon, jkt), "token_type": "DPoP", "expires_in": 3600,
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	})
}

func (b *scratchBroker) registerPane(w http.ResponseWriter, r *http.Request) {
	registrar, ok := paneRegistrar(w, r)
	if !ok {
		return
	}
	var body struct {
		Session    string `json:"session"`
		Thumbprint string `json:"thumbprint"`
		Generation int64  `json:"generation"`
	}
	switch {
	case !readPaneBody(w, r, &body):
		return
	case !scratchPaneSessionShaped(body.Session):
		refusePaneBody(w, "session is required, and a session name is printable, carries no whitespace, '*' or '>', and is at most 200 bytes")
		return
	case !scratchThumbprintShape.MatchString(body.Thumbprint):
		refusePaneBody(w, "thumbprint is required, and is a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded")
		return
	case body.Generation < 0:
		refusePaneBody(w, "generation is 0 or more")
		return
	case scratchPaneSessionReserved(body.Session):
		refusePane(w, http.StatusBadRequest, "SESSION_INVALID", "the session is another caller's own: a person's pod's or a Legion daemon's")
		return
	}
	now, key := time.Now(), scratchPaneKey{registrar: registrar, session: body.Session}
	b.panesMu.Lock()
	row, found := b.panes[key]
	if !found || !row.live(now) || body.Generation >= row.generation {
		row = scratchPaneRow{thumbprint: body.Thumbprint, generation: body.Generation, expiresAt: now.Add(scratchPaneRetention).UTC()}
		b.panes[key] = row
	}
	b.panesMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"machine": registrar, "session": body.Session, "thumbprint": row.thumbprint, "generation": row.generation, "expires_at": row.expiresAt,
	})
}

func (b *scratchBroker) releasePane(w http.ResponseWriter, r *http.Request) {
	registrar, ok := paneRegistrar(w, r)
	if !ok {
		return
	}
	var body struct {
		Session    string `json:"session"`
		Generation int64  `json:"generation"`
	}
	if !readPaneBody(w, r, &body) {
		return
	}
	if body.Generation < 0 {
		refusePaneBody(w, "generation is 0 or more")
		return
	}
	released, key := 0, scratchPaneKey{registrar: registrar, session: body.Session}
	b.panesMu.Lock()
	if row, found := b.panes[key]; found && row.generation <= body.Generation && time.Now().Before(row.expiresAt) {
		row.released, released = true, 1
		b.panes[key] = row
	}
	b.panesMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"session": body.Session, "released": released})
}

func (b *scratchBroker) paneAdmits(registrar, session, jkt string) bool {
	b.panesMu.Lock()
	defer b.panesMu.Unlock()
	row, found := b.panes[scratchPaneKey{registrar: registrar, session: session}]
	return found && row.live(time.Now()) && row.thumbprint == jkt
}

func paneRegistrar(w http.ResponseWriter, r *http.Request) (string, bool) {
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || token == "" || r.Header.Get("X-Subject-Token-Type") == "" {
		refusePane(w, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", "a pane-session call presents the box's machine subject token as its bearer beside X-Subject-Token-Type")
		return "", false
	}
	return scratchPaneRegistrar, true
}

func readPaneBody(w http.ResponseWriter, r *http.Request, v any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil || decoder.More() {
		refusePaneBody(w, "the body is not the route's exact shape")
		return false
	}
	return true
}

func refusePaneBody(w http.ResponseWriter, why string) {
	refusePane(w, http.StatusBadRequest, "INVALID_REQUEST", "body must be one valid JSON object: "+why)
}

func refusePane(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
}

func scratchPaneSessionShaped(name string) bool {
	if name == "" || name == scratchPersonPodPrefix || len(name) > 200 || !utf8.ValidString(name) || strings.ContainsAny(name, "*>") {
		return false
	}
	return !strings.ContainsFunc(name, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) })
}

func scratchPaneSessionReserved(name string) bool {
	return strings.HasPrefix(name, scratchPersonPodPrefix) || strings.HasPrefix(name, dispatch.DaemonSessionPrefix)
}

func (b *scratchBroker) mint(session, project string, legionStatus bool, jkt string) string {
	answer := ciphertest.Introspection{
		Active: true, Session: session, Person: scratchBrokerOperator, ProjectScope: "named",
		ClientID: "dispatch-token-exchange", Thumbprint: jkt, ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
	if project != "" {
		answer.Projects = []string{project}
	}
	if legionStatus {
		answer.Scope = "legion-status"
	}
	return b.store(answer)
}

func (b *scratchBroker) store(answer ciphertest.Introspection) string {
	if answer.Active && answer.ValidFor == nil {
		answer.ValidFor = new(int64(8))
	}
	token := "scratch-broker-token-" + rand.Text()
	b.tokens.Store(token, answer)
	return token
}

func (b *scratchBroker) answer(token string) ciphertest.Introspection {
	if answer, ok := b.tokens.Load(token); ok {
		return answer.(ciphertest.Introspection)
	}
	return ciphertest.Introspection{}
}

func (b *scratchBroker) dispatchEnv() []string {
	return []string{"DISPATCH_AGENT_SECRETS_URL=" + b.url, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + b.accountFile}
}

func (b *scratchBroker) withDaemonIdentity(environ []string) []string {
	identity := []string{"AGENT_SECRETS_URL=" + b.url, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE=" + b.machineTokenFile}
	kept := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		return strings.HasPrefix(entry, "AGENT_SECRETS_")
	})
	return append(kept, identity...)
}

func (b *scratchBroker) presented(r *http.Request) (ciphertest.Introspection, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
	if !ok || r.Header.Get("DPoP") == "" {
		return ciphertest.Introspection{}, false
	}
	answer := b.answer(token)
	return answer, answer.Active
}

func scratchDaemonProof(t *testing.T, project, base string) http.RoundTripper {
	t.Helper()
	env := make(map[string]string)
	for _, entry := range sharedScratchBroker().withDaemonIdentity(nil) {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	cfg := config.Config{Project: project, DispatchURL: base, DispatchTokenBroker: true}
	client, _, err := tradeBrokerCredential(t.Context(), cfg, func(name string) string { return env[name] }, quietLogger())
	if err != nil {
		t.Fatalf("trade a fixture credential for the daemon of %s: %v", project, err)
	}
	return cipherclient.NewTokenTransport(client, http.DefaultTransport)
}

func (b *scratchBroker) daemonTransport(project string, next http.RoundTripper) http.RoundTripper {
	token := b.mint(dispatch.DaemonSession(project), project, true, "stand-in-jkt")
	if next == nil {
		next = http.DefaultTransport
	}
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "DPoP "+token)
		r.Header.Set("DPoP", "a-proof-the-stand-in-does-not-check")
		return next.RoundTrip(r)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (b *scratchBroker) answersWhoami(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !b.servesBrokerDaemon(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

func (b *scratchBroker) servesBrokerDaemon(w http.ResponseWriter, r *http.Request) bool {
	answer, minted := b.presented(r)
	switch {
	case minted && r.Method == http.MethodGet && r.URL.Path == "/api/v2/me":
		caller := map[string]any{"kind": "agent", "person": answer.Person, "session": answer.Session, "service": nil, "scopes": []string{}, "project": nil}
		if len(answer.Projects) == 1 {
			caller["project"] = answer.Projects[0]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(caller)
		return true
	case minted && r.Method == http.MethodGet && len(answer.Projects) == 1 &&
		r.URL.Path == "/api/v2/projects/"+answer.Projects[0]+"/legion/daemon":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
		return true
	case minted && r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v2/projects/") && strings.HasSuffix(r.URL.Path, "/controller"):
		var binding legion.ProjectControllerRecord
		if err := json.NewDecoder(r.Body).Decode(&binding); err != nil {
			http.Error(w, "the controller publication is no JSON body", http.StatusBadRequest)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(legion.ProjectControllerRecord{Session: binding.Session,
			StatusSession: binding.StatusSession, Revision: binding.Revision, WrittenAt: new(time.Now().UTC())})
		return true
	}
	return false
}

func proofThumbprint(proof string) string {
	signed, err := jose.ParseSigned(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 || signed.Signatures[0].Header.JSONWebKey == nil {
		return ""
	}
	sum, err := signed.Signatures[0].Header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}
