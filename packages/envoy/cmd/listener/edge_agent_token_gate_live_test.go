//go:build natslive

package main

// edge_agent_token_gate_live_test.go holds the edge's gate (edgeGate, R1) to Dispatch's answer at
// every request, on the rig of edge_agent_token_rig_test.go: an edge started from its settings,
// forwarding to the recording stand-in of the shared listener, which answers every forward 200.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeAgentTokenAsksDispatchAtEveryRequest holds that the edge keeps no answer about a token:
// each request of an accepted token asks Dispatch once and is forwarded, and the request after
// Dispatch revokes the token, or stops naming any project for it, is refused 401 at once with
// nothing forwarded. Dispatch's answer is the one source: the token answered live again is
// admitted again at its next request. Control: the accepted requests before the change are
// forwarded, each after an ask of its own.
func TestEdgeAgentTokenAsksDispatchAtEveryRequest(t *testing.T) {
	t.Parallel()
	const project = "PASK"
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{noShared: true})
	edge := stack.edges[edgeAgentMachineA]
	credential := newEdgeAgentCredential(t, "ada", "tok-asks", project)
	stack.dispatch.live(t, credential)
	client := newEdgeAgentClient()
	from := time.Now()

	// request sends GET /v1/sessions with the token and fails the test unless Dispatch was asked
	// about it exactly once for it; it answers the status and the body.
	request := func(t *testing.T, what string) (int, string) {
		t.Helper()
		before := stack.dispatch.asked(credential)
		status, _, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(credential.token))
		if asked := stack.dispatch.asked(credential) - before; asked != 1 {
			t.Errorf("%s: the edge asked Dispatch %d times about token %s for one request, want once", what, asked, credential.id)
		}
		return status, body
	}

	for i := range 3 {
		if status, body := request(t, "an accepted request"); status != http.StatusOK {
			t.Fatalf("request %d with the accepted token %s was answered %d %s, want the upstream's 200", i+1, credential.id, status, body)
		}
	}
	if forwarded := stack.upstream.carrying(from, credential.token); len(forwarded) != 3 {
		t.Fatalf("the upstream received %d requests carrying token %s, want the 3 accepted ones", len(forwarded), credential.id)
	}

	for _, change := range []struct {
		name string
		make func()
	}{
		{name: "revoked", make: func() { stack.dispatch.revoke(credential) }},
		{name: "seeing no project", make: func() { stack.dispatch.sees(t, credential) }},
	} {
		changedAt := time.Now()
		change.make()
		status, body := request(t, "the request just after Dispatch answered the token "+change.name)
		requireUnknownCredential(t, status, body, "GET /v1/sessions just after Dispatch answered token "+credential.id+" "+change.name)
		for _, forward := range stack.upstream.carrying(changedAt, credential.token) {
			t.Errorf("the edge forwarded %s %s with token %s after Dispatch answered it %s", forward.method, forward.path, credential.id, change.name)
		}
		stack.dispatch.live(t, credential)
		if status, body := request(t, "the request once Dispatch answers the token live again"); status != http.StatusOK {
			t.Errorf("GET /v1/sessions once Dispatch answers token %s live again, after it was %s, was answered %d %s, want 200: the edge kept the refusal", credential.id, change.name, status, body)
		}
	}
}

// TestEdgeAgentTokenIsUnavailableWhileDispatchIsDown holds that a request whose token Dispatch
// gives no answer about is refused 503 with Retry-After and the code agent_token_unanswered, so
// the client tries again rather than discard a token that may be live, and that nothing is
// forwarded and no connection opened meanwhile: a route and the relay socket's upgrade alike. The
// control: once Dispatch answers again, the same token's request is forwarded and its socket
// opens.
func TestEdgeAgentTokenIsUnavailableWhileDispatchIsDown(t *testing.T) {
	t.Parallel()
	const project, session = "PDOWN", "ses_edge_dispatch_down"
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{noShared: true})
	edge := stack.edges[edgeAgentMachineA]
	credential := newEdgeAgentCredential(t, "ada", "tok-down", project)
	stack.dispatch.live(t, credential)
	client := newEdgeAgentClient()

	down := time.Now()
	stack.dispatch.setDown(true)
	status, header, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(credential.token))
	var answer listenerwire.APIError
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") == "" || json.Unmarshal([]byte(body), &answer) != nil || answer.Code != listenerwire.CodeAgentTokenUnanswered {
		t.Errorf("GET /v1/sessions with token %s while Dispatch does not answer: %d (Retry-After %q) %s, want 503 with a Retry-After and the code %s",
			credential.id, status, header.Get("Retry-After"), strings.TrimSpace(body), listenerwire.CodeAgentTokenUnanswered)
	}
	requireMentionsNone(t, body, "GET /v1/sessions while Dispatch does not answer", session, project)
	if _, response, err := client.dial(t, edge.port, bearer(credential.token), session); err == nil || response == nil ||
		response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" {
		t.Errorf("the relay socket's upgrade with token %s while Dispatch does not answer = %v (%s), want 503 with a Retry-After", credential.id, err, describeUpgrade(response))
	}
	for _, forward := range stack.upstream.carrying(down, credential.token) {
		t.Errorf("the edge forwarded %s %s with token %s while Dispatch did not answer", forward.method, forward.path, credential.id)
	}
	if users := stack.hub.edgeUsersOfAnySession(t, "all"); len(users) > 0 {
		t.Errorf("the hub admitted connections of the edge while Dispatch did not answer: %q", users)
	}

	stack.dispatch.setDown(false)
	if status, _, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(credential.token)); status != http.StatusOK {
		t.Fatalf("control: GET /v1/sessions with token %s once Dispatch answers again was answered %d %s, want the upstream's 200", credential.id, status, body)
	}
	socket := client.open(t, edge.port, credential, session)
	socket.close()
}

// TestEdgeAgentTokenJunkSpendsTheCallersBucket holds the edge's per-address bucket in front of
// Dispatch: each refused request spends one of its caller's address's requests
// (ciphertoken.DefaultAddressLimit, which the edge keys on the caller's address), so a caller that
// sends tokens Dispatch does not accept is refused 429 with Retry-After once its bucket is spent,
// with Dispatch not asked; another address's caller is not; and an accepted request gives back
// what it took, so a caller's accepted requests spend nothing of its address's bucket (its token's
// own bucket bounds them, TestEdgeAgentTokenBucketBoundsAnAdmittedToken). Control: more accepted
// requests than the address's bucket holds, and fewer than the token's, from one address, are
// each forwarded.
func TestEdgeAgentTokenJunkSpendsTheCallersBucket(t *testing.T) {
	t.Parallel()
	const project = "PJUNK"
	burst := ciphertoken.DefaultAddressLimit.Burst
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{noShared: true})
	edge := stack.edges[edgeAgentMachineA]
	accepted := newEdgeAgentCredential(t, "ada", "tok-junk-live", project)
	stack.dispatch.live(t, accepted)
	// junk has an agent token's form, which the edge asks Dispatch about; Dispatch knows it not.
	junk := newEdgeAgentCredential(t, "ada", "tok-junk-unknown", project)

	client := newEdgeAgentClient()
	for i := range 2 * burst {
		if status, _, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(accepted.token)); status != http.StatusOK {
			t.Fatalf("control: accepted request %d of %d from %s was answered %d %s, want 200: an accepted request spent the bucket", i+1, 2*burst, client.source, status, body)
		}
	}

	from := time.Now()
	limited := false
	for i := range 10 * burst {
		before := stack.dispatch.asked(junk)
		status, header, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(junk.token))
		if status == http.StatusTooManyRequests {
			if header.Get("Retry-After") == "" {
				t.Errorf("the 429 of request %d with a token Dispatch does not accept carries no Retry-After", i+1)
			}
			if asked := stack.dispatch.asked(junk) - before; asked != 0 {
				t.Errorf("the edge asked Dispatch %d times about the token of a request its address's bucket refused 429, want none", asked)
			}
			requireMentionsNone(t, body, "the 429 of a spent bucket", project)
			limited = true
			t.Logf("the address's bucket refused request %d of the token Dispatch does not accept (burst %d)", i+1, burst)
			break
		}
		requireUnknownCredential(t, status, body, "a request with a token Dispatch does not accept, before the bucket was spent")
	}
	if !limited {
		t.Fatalf("%d requests from %s with a token Dispatch does not accept were never refused 429, past a burst of %d", 10*burst, client.source, burst)
	}
	if status, _, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(accepted.token)); status != http.StatusTooManyRequests {
		t.Errorf("the accepted token's request from the spent address %s was answered %d %s, want 429: the bucket is spent before Dispatch is asked", client.source, status, body)
	}
	for _, forward := range stack.upstream.carrying(from, junk.token) {
		t.Errorf("the edge forwarded %s %s with the token Dispatch does not accept", forward.method, forward.path)
	}

	other := newEdgeAgentClient()
	if status, _, body := other.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(accepted.token)); status != http.StatusOK {
		t.Errorf("the accepted token's request from another address %s was answered %d %s, want 200: one address's junk spent another's bucket", other.source, status, body)
	}
}
