package main

// edge_agent_dispatch_test.go is the stand-in Dispatch an edge's rows ask about agent tokens
// (dispatch://INFRA-8301): the live rows' rig (edge_agent_token_rig_test.go) and the relay
// socket's in-process rig (relay_socket_fixture_test.go) both start it.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
)

// edgeAgentCredential is one personal agent token of Dispatch: the token itself, which only its
// holder and Dispatch know, the id Dispatch answers for it (token_id), its person and the
// projects it sees.
type edgeAgentCredential struct {
	token, id, owner string
	projects         []string
}

// newEdgeAgentCredential is a fresh token of a personal agent token's form, dsp_ and 43 base64url
// characters, whose id names it for every failure: the token itself is never printed.
func newEdgeAgentCredential(t *testing.T, owner, id string, projects ...string) edgeAgentCredential {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("make an agent token: %v", err)
	}
	return edgeAgentCredential{token: "dsp_" + base64.RawURLEncoding.EncodeToString(raw), id: id, owner: owner, projects: projects}
}

// caller is the answer Dispatch gives credential at askedAt, as agenttoken.Admit reads it.
func (credential edgeAgentCredential) caller(askedAt time.Time) agenttoken.Caller {
	return agenttoken.Caller{TokenID: credential.id, Owner: credential.owner, Projects: credential.projects, AskedAt: askedAt}
}

// edgeAgentDispatch is a stand-in Dispatch: GET /api/v1/whoami answers each token the test made
// live with the body Dispatch writes for a person's agent token (whoamiAgent with task
// a-dispatch's token_id and projects), a revoked one 401 TOKEN_REVOKED, a token it stops
// answering, and every token while it is down, 503 with Retry-After, and every other bearer 401.
// It counts the asks of each token.
type edgeAgentDispatch struct {
	server *httptest.Server

	mu      sync.Mutex
	answers map[string]edgeAgentAnswer
	ids     map[string]string
	stopped map[string]bool
	asks    map[string]int
	down    bool
}

// edgeAgentAnswer is what the stand-in answers one token: a status and a body.
type edgeAgentAnswer struct {
	status int
	body   []byte
}

func newEdgeAgentDispatch(t *testing.T) *edgeAgentDispatch {
	t.Helper()
	d := &edgeAgentDispatch{answers: map[string]edgeAgentAnswer{}, ids: map[string]string{}, stopped: map[string]bool{}, asks: map[string]int{}}
	d.server = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.server.Close)
	return d
}

func (d *edgeAgentDispatch) serve(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	d.mu.Lock()
	answer, known := d.answers[token]
	unavailable := d.down || d.stopped[token]
	d.asks[token]++
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method != http.MethodGet || r.URL.Path != "/api/v1/whoami":
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such route"}`))
	case unavailable:
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":"UNAVAILABLE","error":"Dispatch is not answering"}`))
	case !known:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","error":"unknown credential"}`))
	default:
		w.WriteHeader(answer.status)
		_, _ = w.Write(answer.body)
	}
}

// URL is the stand-in's base URL, ENVOY_AGENT_TOKEN_DISPATCH_URL.
func (d *edgeAgentDispatch) URL() string { return d.server.URL }

// whoamiBody is Dispatch's body for a person's agent token: scopes is the scopes it holds, read
// among them for a read-only token.
func whoamiBody(t *testing.T, credential edgeAgentCredential, scopes []string, projects []string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"cut": nil, "kind": "agent", "owner": credential.owner, "project": nil, "scopes": scopes,
		"service": nil, "session": nil, "sign_in_required": false,
		"token_id": credential.id, "projects": append([]string{}, projects...),
	})
	if err != nil {
		t.Fatalf("encode the whoami body of token %s: %v", credential.id, err)
	}
	return body
}

// live makes Dispatch accept credential, seeing its projects.
func (d *edgeAgentDispatch) live(t *testing.T, credential edgeAgentCredential) {
	t.Helper()
	d.set(credential, edgeAgentAnswer{status: http.StatusOK, body: whoamiBody(t, credential, []string{"person"}, credential.projects)})
}

// sees makes Dispatch answer that credential sees projects now, from this moment: a project taken
// off the token, or the person's loss of access to one, as Dispatch's answer shows either.
func (d *edgeAgentDispatch) sees(t *testing.T, credential edgeAgentCredential, projects ...string) time.Time {
	t.Helper()
	d.set(credential, edgeAgentAnswer{status: http.StatusOK, body: whoamiBody(t, credential, []string{"person"}, projects)})
	return time.Now()
}

// readOnly makes Dispatch answer credential as a read-only token.
func (d *edgeAgentDispatch) readOnly(t *testing.T, credential edgeAgentCredential) {
	t.Helper()
	d.set(credential, edgeAgentAnswer{status: http.StatusOK, body: whoamiBody(t, credential, []string{"person", "read"}, credential.projects)})
}

// revoke makes Dispatch answer credential as a revoked token, from this moment, which it answers.
func (d *edgeAgentDispatch) revoke(credential edgeAgentCredential) time.Time {
	d.set(credential, edgeAgentAnswer{status: http.StatusUnauthorized, body: []byte(`{"code":"TOKEN_REVOKED","error":"this agent token was revoked"}`)})
	return time.Now()
}

// stopAnswering makes Dispatch answer every ask about credential 503 from this moment, which it
// answers; answerAgain ends that.
func (d *edgeAgentDispatch) stopAnswering(credential edgeAgentCredential) time.Time {
	d.mu.Lock()
	d.stopped[credential.token] = true
	d.mu.Unlock()
	return time.Now()
}

func (d *edgeAgentDispatch) answerAgain(credential edgeAgentCredential) {
	d.mu.Lock()
	delete(d.stopped, credential.token)
	d.mu.Unlock()
}

// setDown makes Dispatch answer every ask 503 while down is true.
func (d *edgeAgentDispatch) setDown(down bool) {
	d.mu.Lock()
	d.down = down
	d.mu.Unlock()
}

func (d *edgeAgentDispatch) set(credential edgeAgentCredential, answer edgeAgentAnswer) {
	d.mu.Lock()
	d.answers[credential.token] = answer
	d.ids[credential.token] = credential.id
	d.mu.Unlock()
}

// nameOf names token, a value a request carried, for a failure: by the id of the credential the
// test made it for, else by what it is, never by the token itself.
func (d *edgeAgentDispatch) nameOf(token string) string {
	if token == "" {
		return "none"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if id, known := d.ids[token]; known {
		return "token " + id
	}
	return "a token the test made no answer for"
}

// asked is how many times Dispatch was asked about credential's token so far.
func (d *edgeAgentDispatch) asked(credential edgeAgentCredential) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asks[credential.token]
}
