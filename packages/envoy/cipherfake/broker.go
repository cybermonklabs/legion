// Package cipherfake is a stand-in for the secrets broker (Cipher) for the tests of a program that
// calls it. A Broker is an http.Handler that keeps what a test puts in it in memory, and answers the
// approver routes that ciphercontrol calls, the note of who lost access, token introspection, the
// question whether a service has ended and the token endpoint. It speaks the broker's protocol and holds none of its policy: who may ask for which
// secret, and who a workload is, are what the test put in. TestTheFakeAnswersAsTheBrokerDoes holds
// its answers to the broker's own.
package cipherfake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/fold"
)

// Broker is one stand-in, safe for concurrent use. Its zero value is not ready: call New.
type Broker struct {
	routes *http.ServeMux

	mu sync.Mutex
	state
	tokens     map[string]tokenState
	usedProofs map[string]time.Time
	exchange   func(Trade) (Token, *OAuthError)
	silence    *silence
}

// state is what Reset drops.
type state struct {
	pending             []PendingRow
	grants              []GrantRow
	launcherCredentials []LauncherCredentialRow
	machineLogins       []MachineLogin
	signIns             []SignInRow
	decisions           []Decision
	losses              []cipherwire.AccessLoss
	held                map[string]bool
	projects            map[string][]string
	subjects            map[subject]Token
	refreshTokens       map[string]refreshToken
	serviceEnds         map[serviceEnd]time.Time
	deviceGrantOff      bool
	dispatchSignIn      bool
}

func emptyState() state {
	return state{
		held: map[string]bool{}, projects: map[string][]string{},
		subjects: map[subject]Token{}, refreshTokens: map[string]refreshToken{},
		serviceEnds: map[serviceEnd]time.Time{},
	}
}

// New is a Broker that holds nothing, serves the device grant and offers no Dispatch sign-in.
func New() *Broker {
	b := &Broker{
		routes: http.NewServeMux(), state: emptyState(),
		tokens: map[string]tokenState{}, usedProofs: map[string]time.Time{},
	}
	for pattern, answer := range map[string]func(*http.Request) (any, error){
		"GET /v1/pending":                                       b.listPending,
		"GET /v1/pending/count":                                 b.countPending,
		"POST /v1/credential-requests/{id}/approve":             b.approve,
		"POST /v1/credential-requests/{id}/deny":                b.deny,
		"POST /v1/credential-requests/{id}/dismiss":             b.dismiss,
		"POST /v1/machine-logins/lookup":                        b.lookUp,
		"GET /v1/grants":                                        b.listGrants,
		"POST /v1/grants/{id}/revoke-by-approver":               b.revokeGrant,
		"GET /v1/launcher-credentials":                          b.listLauncherCredentials,
		"POST /v1/launcher-credentials/{id}/revoke-by-approver": b.revokeLauncherCredential,
		"GET /v1/person-signins":                                b.listSignIns,
		"POST /v1/person-signins/{id}/revoke":                   b.revokeSignIn,
		"POST /v1/access-losses":                                b.tellLosses,
		"POST /v1/oauth/introspect":                             b.introspect,
		"GET " + cipherwire.ServiceEndsPath:                     b.readServiceEnd,
	} {
		b.routes.HandleFunc(pattern, b.toAnAccount(answer))
	}
	b.routes.HandleFunc("GET /.well-known/oauth-authorization-server", b.metadata)
	b.routes.HandleFunc("POST /v1/oauth/token", b.token)
	b.routes.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeRefusal(w, refuse(http.StatusNotFound, "NOT_FOUND", "not found"))
	})
	return b
}

func (b *Broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The server notices that a caller left only once the body is read, and a hung request must end
	// when its caller leaves.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	b.waitUntilAnswering(r.Context())
	b.routes.ServeHTTP(w, r)
}

// Reset drops every row, decision, loss, hold, project list, subject, refresh token and end of a service, and turns the
// device grant on and the Dispatch sign-in off. An access token stays what it was, live or revoked,
// as does a broker that stopped answering.
func (b *Broker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = emptyState()
}

// Silence is how a broker that stopped answering fails its callers.
type Silence int

const (
	// Hang holds each request until the broker is released or its caller leaves.
	Hang Silence = iota
	// Drop closes each request's connection with no answer.
	Drop
)

type silence struct {
	how      Silence
	released chan struct{}
}

// StopAnswering makes every route fail as how says until release is called. A request that hangs
// then is answered. A second call replaces the first, whose requests stay with its own release.
func (b *Broker) StopAnswering(how Silence) (release func()) {
	stopped := &silence{how: how, released: make(chan struct{})}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.silence = stopped
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.silence == stopped {
			b.silence = nil
		}
		close(stopped.released)
	})
}

func (b *Broker) waitUntilAnswering(ctx context.Context) {
	b.mu.Lock()
	stopped := b.silence
	b.mu.Unlock()
	if stopped == nil {
		return
	}
	if stopped.how == Hang {
		select {
		case <-stopped.released:
			return
		case <-ctx.Done():
		}
	}
	panic(http.ErrAbortHandler)
}

// ServeDeviceGrant says whether the metadata offers the device grant, which it does until told not
// to.
func (b *Broker) ServeDeviceGrant(served bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deviceGrantOff = !served
}

// ServeDispatchSignIn says whether the metadata offers a Dispatch sign-in under the device grant,
// which it does not until told to.
func (b *Broker) ServeDispatchSignIn(served bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dispatchSignIn = served
}

const grantTypeDeviceCode = "urn:ietf:params:oauth:grant-type:device_code"

func (b *Broker) metadata(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	deviceGrant, dispatchSignIn := !b.deviceGrantOff, b.dispatchSignIn
	b.mu.Unlock()
	issuer := origin(r)
	grantTypes := []string{grantTypeRefresh, grantTypeExchange}
	document := map[string]any{
		"issuer":                                issuer,
		"token_endpoint":                        issuer + "/v1/oauth/token",
		"introspection_endpoint":                issuer + "/v1/oauth/introspect",
		"revocation_endpoint":                   issuer + "/v1/oauth/revoke",
		"response_types_supported":              []string{},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"dpop_signing_alg_values_supported":     []string{"ES256"},
		"subject_token_types_supported": []string{
			cipheroauth.SubjectTokenTypeKubernetes, "urn:envoy:params:oauth:token-type:pane-session",
			SubjectTokenTypeRegisteredSession, tokenTypeAccess,
		},
	}
	if deviceGrant {
		grantTypes = append([]string{grantTypeDeviceCode}, grantTypes...)
		scopes := []string{cipheroauth.Scope}
		if dispatchSignIn {
			scopes = append(scopes, cipheroauth.ScopeDispatch)
		}
		document["device_authorization_endpoint"] = issuer + "/v1/oauth/device_authorization"
		document["scopes_supported"] = scopes
	}
	document["grant_types_supported"] = grantTypes
	writeJSON(w, http.StatusOK, document)
}

func origin(r *http.Request) string {
	if r.TLS != nil {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

// toAnAccount serves a route that only a listed service account may call. It takes any bearer: which
// accounts a broker lists is its configuration. A nil answer with no error is a 204.
func (b *Broker) toAnAccount(answer func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !bearer || token == "" {
			writeRefusal(w, refuse(http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", "the ServiceAccount token does not verify"))
			return
		}
		b.mu.Lock()
		body, err := answer(r)
		b.mu.Unlock()
		var refused *refusal
		if errors.As(err, &refused) {
			writeRefusal(w, refused)
			return
		}
		if body == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, body)
	}
}

type refusal struct {
	status int
	body   cipherwire.Refusal
}

func (r *refusal) Error() string { return r.body.Code }

func refuse(status int, code, message string) *refusal {
	return &refusal{status: status, body: cipherwire.Refusal{Code: code, Error: message}}
}

func writeRefusal(w http.ResponseWriter, refused *refusal) {
	body := refused.body
	body.AnswerID = uuid.NewString()
	w.Header().Set("X-Broker-Answer-Id", body.AnswerID)
	writeJSON(w, refused.status, body)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic("cipherfake: encode an answer: " + err.Error())
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(encoded, '\n'))
}

// maxBody is the most bytes that the broker reads of a JSON body.
const maxBody = 1 << 20

func readBody[T any](r *http.Request, invalidCode string) (T, error) {
	var body T
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBody))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&body)
	if err == nil {
		if _, err = decoder.Token(); err == nil {
			err = errors.New("it is followed by more text")
		} else if errors.Is(err, io.EOF) {
			return body, nil
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return body, refuse(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("the body exceeds %d bytes", maxBody))
	}
	return body, refuse(http.StatusBadRequest, invalidCode, "body must be one valid JSON object: "+err.Error())
}

// set points *p at a new value and returns it, for a wire type that no public package names.
func set[T any](p **T) *T {
	*p = new(T)
	return *p
}

func sameLogin(one, other string) bool { return fold.Login(one) == fold.Login(other) }

// Hold says whether the person is held. A held person's token stays active and its introspection
// says held; a trade for them is refused.
func (b *Broker) Hold(person string, held bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held[fold.Login(person)] = held
}

// SetProjects makes projects the ones that the person sees. A token issued before keeps the list it
// was issued with; an introspection that asks for the current list narrows that list to these.
func (b *Broker) SetProjects(person string, projects ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.projects[fold.Login(person)] = slices.Sorted(slices.Values(projects))
}
