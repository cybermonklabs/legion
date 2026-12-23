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
	"time"
	"unicode"
	"unicode/utf8"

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
//
// It serves a tmux pane's own identity as the broker does (handlers_pane_sessions.go): POST
// /v1/oauth/exchange/pane-sessions and its /release, which the tmux runtime's client writes under
// the box's machine identity (cipher.Client.RegisterPaneSession, ReleasePaneSession), keep a row
// per registrar and session (registerPane, releasePane). It verifies no machine token: any bearer
// presented beside a subject token type is its one machine, scratchPaneRegistrar, so no session
// name is ever held by another registrar. A body outside a route's shape is 400 INVALID_REQUEST,
// as the broker's readJSON refuses any malformed body. A trade under scratchPaneSessionTokenType
// is admitted only on a live, unreleased row of the subject token, the session and the key of the
// proof, and mints that session's token, which names no project and no scope; any other is 400
// invalid_grant. The broker narrows such a trade that asks for read as it narrows every other
// trade, and handles an actor token beside it as beside a pod's token; this broker narrows no
// trade and reads no actor token, so it answers such a trade as any other.
type scratchBroker struct {
	url, accountFile, machineTokenFile string
	tokens                             sync.Map // access token -> ciphertest.Introspection

	panesMu sync.Mutex
	panes   map[scratchPaneKey]scratchPaneRow
}

// scratchPaneSessionTokenType is the subject_token_type of a tmux pane's trade (the broker's
// oauthwire.SubjectTokenTypePaneSession), whose subject_token is the registrar its registration
// answered, no token; scratchPaneRegistrar is the principal of the broker's one machine identity,
// which registers every pane; scratchPaneRetention is how long a registration is honoured past
// its last write, as the broker keeps a pod session (oauthstore.PodSessionRetention); and
// scratchPersonPodPrefix opens a person's pod's session name (oauthwire.PersonPodSessionPrefix),
// which no pane registers.
const (
	scratchPaneSessionTokenType = "urn:envoy:params:oauth:token-type:pane-session"
	scratchPaneRegistrar        = "account:scratch-daemon"
	scratchPaneRetention        = 24 * time.Hour
	scratchPersonPodPrefix      = "pod/"
)

// scratchThumbprintShape is a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters,
// unpadded, the only thumbprint a pane registration takes.
var scratchThumbprintShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// scratchPaneKey keys a pane registration: its registrar and the session it admits.
type scratchPaneKey struct{ registrar, session string }

// scratchPaneRow is a pane registration as the broker holds it after its last write.
type scratchPaneRow struct {
	thumbprint string
	generation int64
	expiresAt  time.Time
	released   bool
}

// live reports whether the row admits a trade at now: written within its retention and not
// released.
func (row scratchPaneRow) live(now time.Time) bool {
	return !row.released && now.Before(row.expiresAt)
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

// trade answers a token exchange as cipherclient reads the answer: an access token of the DPoP
// type and a positive expires_in. A trade with no proof of a key, or naming no session, is refused
// 400, as the broker refuses it, and so is a pane's trade (scratchPaneSessionTokenType) that no
// live registration of its subject token, its session and its key admits (paneAdmits).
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

// registerPane is POST /v1/oauth/exchange/pane-sessions as the broker answers it: the body exactly
// {"session", "thumbprint", "generation"}, refused 400 INVALID_REQUEST otherwise (readPaneBody),
// and 400 INVALID_REQUEST too for any body outside the route's shape: a session no trade could
// carry (scratchPaneSessionShaped), a thumbprint that is no key's RFC 7638 thumbprint, or a
// negative generation. Only a session that is another caller's own (scratchPaneSessionReserved)
// is 400 SESSION_INVALID. A write of a lower generation than the live row's changes nothing; any
// other sets the row whole, unreleased, honoured scratchPaneRetention from now. The answer is the
// row as stored, under the registrar as its machine.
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

// releasePane is POST /v1/oauth/exchange/pane-sessions/release as the broker answers it: the body
// exactly {"session", "generation"}, and a negative generation, like any other body outside that
// shape, 400 INVALID_REQUEST. It marks the registrar's row of the session released when the row's
// generation is at most the body's and its retention has not passed, and answers {"session",
// "released"}: 1 for such a row, released by this call or an earlier one, and 0 otherwise, a later
// launch's row staying live.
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

// paneAdmits reports whether registrar's registration of session is live and bound to the key
// whose thumbprint is jkt: the one pane trade the broker admits.
func (b *scratchBroker) paneAdmits(registrar, session, jkt string) bool {
	b.panesMu.Lock()
	defer b.panesMu.Unlock()
	row, found := b.panes[scratchPaneKey{registrar: registrar, session: session}]
	return found && row.live(time.Now()) && row.thumbprint == jkt
}

// paneRegistrar is the registrar of a pane-session call: scratchPaneRegistrar for a call that
// presents a bearer beside its subject token type (X-Subject-Token-Type), as the box's machine
// identity is presented, and otherwise a 401 MACHINE_TOKEN_INVALID it answers itself.
func paneRegistrar(w http.ResponseWriter, r *http.Request) (string, bool) {
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || token == "" || r.Header.Get("X-Subject-Token-Type") == "" {
		refusePane(w, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", "a pane-session call presents the box's machine subject token as its bearer beside X-Subject-Token-Type")
		return "", false
	}
	return scratchPaneRegistrar, true
}

// readPaneBody decodes r's body as exactly one JSON value into v, no field v does not declare and
// nothing after it, and otherwise answers 400 INVALID_REQUEST itself (refusePaneBody).
func readPaneBody(w http.ResponseWriter, r *http.Request, v any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil || decoder.More() {
		refusePaneBody(w, "the body is not the route's exact shape")
		return false
	}
	return true
}

// refusePaneBody answers a body outside a pane-session route's shape as the broker's readJSON
// answers any malformed body: 400 INVALID_REQUEST, in its words, why after them.
func refusePaneBody(w http.ResponseWriter, why string) {
	refusePane(w, http.StatusBadRequest, "INVALID_REQUEST", "body must be one valid JSON object: "+why)
}

// refusePane answers a pane-session call's refusal as the broker does: status and
// {"code", "error"}.
func refusePane(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
}

// scratchPaneSessionShaped reports whether name has the shape of a session name a trade could
// carry, which the broker holds a registration's body to (paneSessionNamed, exchange.SessionRule):
// at most 200 bytes of printable UTF-8 with no space, '*' or '>', and not a person's pod's prefix
// with no pod after it. A person's pod's name and a Legion daemon's have that shape too: the
// registration refuses them after the body (scratchPaneSessionReserved).
func scratchPaneSessionShaped(name string) bool {
	if name == "" || name == scratchPersonPodPrefix || len(name) > 200 || !utf8.ValidString(name) || strings.ContainsAny(name, "*>") {
		return false
	}
	return !strings.ContainsFunc(name, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) })
}

// scratchPaneSessionReserved reports whether name is another caller's own session, which the
// broker registers no pane under (exchange.PersonPodNamed and DaemonNamed): a person's pod's or a
// Legion daemon's. This broker holds no exchange entry, so no session a machine's own entry fixes
// is among them.
func scratchPaneSessionReserved(name string) bool {
	return strings.HasPrefix(name, scratchPersonPodPrefix) || strings.HasPrefix(name, dispatch.DaemonSessionPrefix)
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
		var binding dispatch.ProjectControllerPublication
		if err := json.NewDecoder(r.Body).Decode(&binding); err != nil {
			http.Error(w, "the controller publication is no JSON body", http.StatusBadRequest)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dispatch.ProjectControllerRecord{Session: binding.Session,
			StatusSession: binding.StatusSession, Revision: &binding.Revision, WrittenAt: new(time.Now().UTC())})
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
