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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// rigSandboxOptions is sandboxOptions for a rig that builds the Sandbox runtime itself, with the
// Dispatch credential the boot hands it (readBoot): every launch's role trades its own under
// dispatch_token_broker. A rig whose kubernetes block names no exchange audience builds no
// Dispatch into the runtime: Dispatch needs the broker, the broker needs the audience, and the
// loader refuses a kubernetes daemon with the one and not the other, so such a rig exercises the
// runtime alone.
func rigSandboxOptions(cfg config.Config, k config.Kubernetes, project string, lookup func(string) (string, bool), log *slog.Logger) (sandbox.Options, error) {
	opts, err := sandboxOptions(cfg, k, project, sandbox.DispatchCredential{Broker: cfg.DispatchTokenBroker}, lookup, log)
	if err == nil && (k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience == "") {
		opts.DispatchURL, opts.Dispatch = "", sandbox.DispatchCredential{}
	}
	return opts, err
}

// scratchBrokerAccount is the bearer a Dispatch presents at the test broker's introspection
// (DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE), and scratchBrokerOperator the person every token the
// broker mints names: the operator an exchange entry acts for, which the daemon requires its own
// token to name (checkDaemonCaller).
const (
	scratchBrokerAccount  = "scratch-broker-account"
	scratchBrokerOperator = "scratch-operator@example.test"
)

// scratchBroker is the secrets broker of the package's tests, which every daemon on
// dispatch_token_broker trades its machine identity at and every Dispatch, real or stand-in, reads
// the daemon's token back from. POST /v1/oauth/token mints a token for the form's session, bound
// to the key of the DPoP proof beside it, as a daemon's own broker client trades
// (cipherclient's trade): for the session legion-daemon:<P> the daemon's own token, which the
// kubernetes provider's daemon entry mints, naming the one project P and holding legion-status;
// for any other session a token naming no project and no scope. It checks no subject token. POST
// /v1/oauth/introspect answers what it minted for a token, presented with scratchBrokerAccount, as
// the introspection fake of delivery_rank_scope_live_test.go answers, and a token it never minted
// is not live. A test mints a token of its own (mint) to present one Dispatch must refuse.
type scratchBroker struct {
	url, accountFile, machineTokenFile string
	tokens                             sync.Map // access token -> ciphertest.Introspection
}

var (
	testBrokerOnce sync.Once
	testBroker     *scratchBroker
)

// sharedScratchBroker is the package's one scratchBroker, started at its first use and serving
// until the test binary exits: every scratch Dispatch (startScratchDispatchOn), every Dispatch
// stand-in (dispatchBoard, newLiveDispatch) and every daemon boot on dispatch_token_broker
// (bootEnviron) reach the same one, so a token one mints is one the other reads back.
func sharedScratchBroker() *scratchBroker {
	testBrokerOnce.Do(func() {
		dir, err := os.MkdirTemp("", "scratch-broker-")
		if err != nil {
			panic(err)
		}
		b := &scratchBroker{accountFile: filepath.Join(dir, "account-token"), machineTokenFile: filepath.Join(dir, "machine-token")}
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
	default:
		http.Error(w, "unexpected broker request", http.StatusBadRequest)
	}
}

// trade answers a token exchange as cipherclient reads the answer: an access token of the DPoP
// type and a positive expires_in. A trade with no proof of a key, or naming no session, is refused
// 400, as the broker refuses it.
func (b *scratchBroker) trade(w http.ResponseWriter, r *http.Request) {
	jkt, session := proofThumbprint(r.Header.Get("DPoP")), r.PostForm.Get("session")
	if jkt == "" || session == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request", "error_description": "the trade needs a DPoP proof of a key and a session"})
		return
	}
	project, daemon := strings.CutPrefix(session, dispatch.DaemonSession(""))
	if !daemon {
		project = ""
	}
	writeScratchAccessToken(w, b.mint(session, project, daemon, jkt))
}

// The subject file is given to one worker pane. Its first exchange binds the fixture
// to that pane's generated session, which the proof checks independently in Envoy's list.
type scratchWorkerExchange struct {
	broker                      *scratchBroker
	subject, tokenFile, project string
	mu                          sync.Mutex
	session                     string
	issued                      map[string]bool
}

func (b *scratchBroker) workerExchange(t *testing.T, project string) *scratchWorkerExchange {
	t.Helper()
	subject := "scratch-worker-subject-" + rand.Text()
	path := filepath.Join(t.TempDir(), "worker-token")
	if err := os.WriteFile(path, []byte(subject+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch worker's subject file: %v", err)
	}
	return &scratchWorkerExchange{broker: b, subject: subject, tokenFile: path, project: project, issued: make(map[string]bool)}
}

func (x *scratchWorkerExchange) serve(w http.ResponseWriter, r *http.Request) {
	const exchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	const kubernetes = "urn:envoy:params:oauth:token-type:kubernetes-service-account"
	if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != exchange ||
		r.PostForm.Get("subject_token_type") != kubernetes || r.PostForm.Get("subject_token") != x.subject {
		http.Error(w, "not the scratch worker's token exchange", http.StatusBadRequest)
		return
	}
	session, jkt := r.PostForm.Get("session"), proofThumbprint(r.Header.Get("DPoP"))
	if session == "" || strings.HasPrefix(session, dispatch.DaemonSession("")) || jkt == "" {
		http.Error(w, "the worker exchange needs its session and proof key", http.StatusBadRequest)
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.session != "" && x.session != session {
		http.Error(w, "the worker exchange is bound to another session", http.StatusBadRequest)
		return
	}
	x.session = session
	token := x.broker.mint(session, x.project, false, jkt)
	x.issued[token] = true
	writeScratchAccessToken(w, token)
}

// Read only tokens this exchange issued, not the daemon's token or an HTTP probe's token.
func (x *scratchWorkerExchange) presented(r *http.Request) ciphertest.Introspection {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
	if !ok || r.Header.Get("DPoP") == "" {
		return ciphertest.Introspection{}
	}
	x.mu.Lock()
	issued := x.issued[token]
	x.mu.Unlock()
	if !issued {
		return ciphertest.Introspection{}
	}
	return x.broker.answer(token)
}

func writeScratchAccessToken(w http.ResponseWriter, token string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": token, "token_type": "DPoP", "expires_in": 3600,
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	})
}

// mint stores and answers a live token of session, bound to the key whose thumbprint is jkt,
// naming project where it is not "" and holding legion-status where legionStatus is set.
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

// store keeps answer as the introspection of a new token and answers the token.
func (b *scratchBroker) store(answer ciphertest.Introspection) string {
	token := "scratch-broker-token-" + rand.Text()
	b.tokens.Store(token, answer)
	return token
}

// answer is what the broker minted for token, or not live for a token it never minted.
func (b *scratchBroker) answer(token string) ciphertest.Introspection {
	if answer, ok := b.tokens.Load(token); ok {
		return answer.(ciphertest.Introspection)
	}
	return ciphertest.Introspection{}
}

// dispatchEnv is the settings a Dispatch reads the broker's tokens back with.
func (b *scratchBroker) dispatchEnv() []string {
	return []string{"DISPATCH_AGENT_SECRETS_URL=" + b.url, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + b.accountFile}
}

// withDaemonIdentity is environ with the machine identity a daemon on dispatch_token_broker trades
// at the broker (daemonBrokerClient), each name replacing one environ already sets: a dev box's own
// AGENT_SECRETS_URL names the production broker.
func (b *scratchBroker) withDaemonIdentity(environ []string) []string {
	identity := []string{"AGENT_SECRETS_URL=" + b.url, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE=" + b.machineTokenFile}
	kept := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		return strings.HasPrefix(entry, "AGENT_SECRETS_")
	})
	return append(kept, identity...)
}

// presented is the broker's answer for the token r presents under the DPoP scheme beside a proof,
// and whether r presents one the broker minted. A Dispatch stand-in checks no proof: the real
// Dispatch of the scratch rigs does.
func (b *scratchBroker) presented(r *http.Request) (ciphertest.Introspection, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
	if !ok || r.Header.Get("DPoP") == "" {
		return ciphertest.Introspection{}, false
	}
	answer := b.answer(token)
	return answer, answer.Active
}

// daemonTransport is next, presenting the token the broker mints for project's daemon,
// legion-daemon:<project>, under DPoP beside a proof a stand-in does not check: what a test that
// opens a workflow over a Dispatch stand-in (dispatchBoard) without a boot hands it, in place of
// the trade boot makes (dispatchCredential).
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

// roundTripFunc is a function as an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// answersWhoami is next behind the answers a Dispatch stand-in gives the calls only a daemon on
// dispatch_token_broker makes (servesBrokerDaemon).
func (b *scratchBroker) answersWhoami(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !b.servesBrokerDaemon(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

// servesBrokerDaemon answers, and reports whether it answered, the two calls only a daemon on
// dispatch_token_broker makes, for a token the broker minted: GET /api/v1/whoami, as Dispatch
// reads such a token (broker_token.go's brokerTokenActor) — the session, the person as its owner,
// and the one project it names — which the boot reads (checkDaemonCaller); and PUT
// /api/v1/projects/{key}/controller, the controller publication the workflow queues under the
// setting (openWorkflow, publishProjectController), answered with the binding the body sends, as
// Dispatch stores it. Every Dispatch stand-in serves them: dispatchBoard and newLiveDispatch
// through answersWhoami, and a board of a test's own through servedBootCall.
func (b *scratchBroker) servesBrokerDaemon(w http.ResponseWriter, r *http.Request) bool {
	answer, minted := b.presented(r)
	switch {
	case minted && r.Method == http.MethodGet && r.URL.Path == "/api/v1/whoami":
		caller := map[string]any{"kind": "agent", "owner": answer.Person, "session": answer.Session, "service": nil, "scopes": []string{}, "project": nil}
		if len(answer.Projects) == 1 {
			caller["project"] = answer.Projects[0]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(caller)
		return true
	case minted && r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/projects/") && strings.HasSuffix(r.URL.Path, "/controller"):
		var binding struct {
			Session  *string `json:"session"`
			Revision int64   `json:"revision"`
		}
		if err := json.NewDecoder(r.Body).Decode(&binding); err != nil {
			http.Error(w, "the controller publication is no JSON body", http.StatusBadRequest)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"session": binding.Session, "revision": binding.Revision, "written_at": time.Now().UTC()})
		return true
	}
	return false
}

// proofThumbprint is the RFC 7638 thumbprint of the key a DPoP proof's header carries, "" for a
// proof that does not parse or carries none. The broker checks no signature: Dispatch checks the
// proof of every request the token is presented on.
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
