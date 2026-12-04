// Package cipherfake is the secrets broker as Dispatch's browser harness stands it up: an
// http.Handler serving the broker routes Dispatch's server calls (GET /v1/pending, /v1/grants,
// /v1/launcher-credentials and /v1/person-signins, POST /v1/machine-logins/lookup, the approve,
// deny and dismiss of POST /v1/credential-requests/{id}/<action>, POST
// /v1/person-signins/{id}/revoke, POST /v1/oauth/introspect and the public GET
// /.well-known/oauth-authorization-server), which list nothing until a test seeds them through the
// fixture routes under /__fixture/, and /healthz, the harness's readiness probe.
//
// It replaces packages/dispatch/e2e/fake-broker.ts and keeps that fake's control paths and JSON
// bodies, so the row helpers of e2e/fake-broker-helpers.ts send what they sent: PUT
// /__fixture/pending, /grants, /launcher-credentials, /machine-logins, /signins, /device-grant
// and /reset, and GET /__fixture/decisions. Each control body is decoded with unknown members
// refused, and a body that does not decode answers 400 INVALID_FIXTURE naming the member, so a
// helper that drifts from this fake fails at once. Each answer is written from the broker's own
// wire types (internal/cipher/wire, internal/cipher/oauthwire), so a seeded row with a member the
// broker does not have is refused when it is seeded, and every answer carries the broker's member
// names. TestTheFakeAnswersAsTheBrokerDoes holds each product answer to the real broker's
// handlers, and to the member-shape captures under testdata/answers.
//
// It verifies no caller: the broker's own routes take a listed caller's ServiceAccount token, and
// this fake reads none. Every answer it writes is declared in fakeAnswers (answers.go).
package cipherfake

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// Config is what New builds a fake from. Its zero value is a fake on the wall clock.
type Config struct {
	// Now is the fake's clock: what it compares a machine login's expires_at with, and stamps a
	// decision and a dismissal with. Nil is time.Now.
	Now func() time.Time
}

// Fake is the fake secrets broker. It holds every fixture in memory, one state for every caller,
// as fake-broker.ts did. Each request reads and writes that state under one lock, taken after its
// body is read and given back before its answer is written, so a caller slow to send or to read
// holds no other request, and concurrent requests see each other's writes whole.
type Fake struct {
	now func() time.Time

	mu    sync.Mutex
	state state
}

// state is every piece of fixture state the fake holds; PUT /__fixture/reset replaces it whole.
type state struct {
	decisions []Decision
	// deviceGrant is whether the fake serves RFC 8628's device grant, which its RFC 8414 metadata
	// names and Dispatch reads to decide whether to serve the machine-code page. A real broker
	// serves it while BROKER_MACHINE_LOGIN_URL is set, as the suite's own broker does, so it is
	// the default, and a row that turns it off is undone by a reset.
	deviceGrant bool
	// dismissals are the dismissals of expired pending rows, at most one per record: a dismissed
	// row leaves every list, and a second dismissal answers the first one's values. Seeding the
	// pending rows again clears them, since they named the rows that seeding replaced.
	dismissals          []wire.DismissResponse
	grants              []Grant
	launcherCredentials []LauncherCredential
	machineLogins       []MachineLogin
	pending             []PendingRequest
	signIns             []SignIn
	// tokens are the introspections KnowToken told the fake, by token.
	tokens map[string]oauthwire.Introspection
}

func emptyState() state {
	return state{
		decisions:           []Decision{},
		deviceGrant:         true,
		dismissals:          []wire.DismissResponse{},
		grants:              []Grant{},
		launcherCredentials: []LauncherCredential{},
		machineLogins:       []MachineLogin{},
		pending:             []PendingRequest{},
		signIns:             []SignIn{},
		tokens:              map[string]oauthwire.Introspection{},
	}
}

// New builds a fake broker that lists nothing, serves the device grant and knows no token.
func New(cfg Config) *Fake {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Fake{now: now, state: emptyState()}
}

// Close releases what the fake holds. The broker's fake holds no request open and starts no
// goroutine or subscription, so there is nothing to release, and every Close is the same as the
// first; it is here so the launcher stops each of its fakes the same way.
func (f *Fake) Close() {}

// KnowToken has POST /v1/oauth/introspect answer answer for token, whatever token's shape, until a
// reset: a Go caller holding a token the fake did not mint (Token) tells the fake what it stands
// for. A token told this way is answered before the fake reads a fake-broker-token. one.
func (f *Fake) KnowToken(token string, answer oauthwire.Introspection) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state.tokens[token] = answer
}

// request is one request as the fake's handlers read it: the request itself, its path as the
// client sent it, percent-encoding kept (as fake-broker.ts read url.pathname), and its whole body.
type request struct {
	*http.Request
	path string
	body []byte
}

// reply is a handler's answer: its status and the value its JSON body encodes.
type reply struct {
	status int
	body   any
}

// ServeHTTP answers one request, matching its method and its path as fake-broker.ts did: the
// product routes, then the fixture routes, then /healthz for any method, and 404 NOT_FOUND for
// everything else.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A body cut short is answered as what arrived of it: a control body that does not decode is
	// refused, and a product route reads what it can, as it reads a body that is not JSON.
	body, _ := io.ReadAll(r.Body)
	status, answer := f.respond(request{Request: r, path: r.URL.EscapedPath(), body: body})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// An error here is the connection's, which leaves nobody to answer.
	_, _ = w.Write(answer)
}

// respond is the answer to r, encoded under the lock, so no later request changes what it holds.
func (f *Fake) respond(r request) (int, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer, ok := f.product(r)
	if !ok {
		answer, ok = f.fixture(r)
	}
	switch {
	case ok:
	case r.path == "/healthz":
		answer = reply{http.StatusOK, okBody{OK: true}}
	default:
		answer = refusal(http.StatusNotFound, "NOT_FOUND", "not found")
	}
	// Every body is one of the fake's own types or the broker's wire types, each of which marshals.
	encoded, _ := json.Marshal(answer.body)
	return answer.status, append(encoded, '\n')
}

// product answers a broker route Dispatch's server calls, and reports whether r named one.
func (f *Fake) product(r request) (reply, bool) {
	switch {
	case r.Method == http.MethodGet && r.path == "/v1/pending":
		return f.listPending(r), true
	case r.Method == http.MethodGet && r.path == "/v1/grants":
		return f.listGrants(r), true
	case r.Method == http.MethodGet && r.path == "/v1/launcher-credentials":
		return f.listLauncherCredentials(r), true
	case r.Method == http.MethodGet && r.path == "/.well-known/oauth-authorization-server":
		return f.metadata(r), true
	case r.Method == http.MethodPost && r.path == "/v1/oauth/introspect":
		return f.introspect(r), true
	case r.Method == http.MethodGet && r.path == "/v1/person-signins":
		return f.listPersonSignIns(r), true
	case r.Method == http.MethodPost && r.path == "/v1/machine-logins/lookup":
		return f.lookup(r), true
	case r.Method == http.MethodPost && strings.HasPrefix(r.path, "/v1/person-signins/"):
		escaped, revoke := strings.CutSuffix(strings.TrimPrefix(r.path, "/v1/person-signins/"), "/revoke")
		if !revoke {
			return reply{}, false
		}
		return f.revokeSignIn(r, unescape(escaped)), true
	case r.Method == http.MethodPost && strings.HasPrefix(r.path, "/v1/credential-requests/"):
		rest := strings.TrimPrefix(r.path, "/v1/credential-requests/")
		slash := strings.LastIndex(rest, "/")
		if slash < 0 {
			return reply{}, false
		}
		recordID := unescape(rest[:slash])
		switch rest[slash+1:] {
		case "approve":
			return f.decide(r, recordID, true), true
		case "deny":
			return f.decide(r, recordID, false), true
		case "dismiss":
			return f.dismiss(r, recordID), true
		}
	}
	return reply{}, false
}

// okBody is the body of every fixture write and of /healthz.
type okBody struct {
	OK bool `json:"ok"`
}

// brokerError is the broker's refusal body, {code, error}.
type brokerError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func refusal(status int, code, message string) reply {
	return reply{status, brokerError{Code: code, Error: message}}
}
