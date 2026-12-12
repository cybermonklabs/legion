// broker_token_approve_test.go holds that a broker token without approve cannot use approve
// routes, whatever its project scope, while the browser session of the person it names is
// answered as before. A confirmed box sign-in holds approve, but Dispatch refuses its token on
// the routes and states that create or approve credentials. The broker proxy's approve-only
// token is covered by approve_only_token_test.go, and the grant set its review records by
// TestAnApproveOnlyTokensReviewRecordsItsGrantSet here.
// The answer to an approval request checks approve inside its handler, and its tests are the broker
// rows of TestAnsweringAnApprovalAskNeedsTheApproveScope, on /api/v1 and on /api/v2, and of
// TestTheV2NoOpAnswerOfAnApprovalAskNeedsTheApproveScope, for the same approval sent again. A
// job's token holds none of the resource scopes or approve, since its kind acts as no person,
// so every scoped route refuses it at the same gate.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// approveTestToken is one kind of broker-issued token, as the broker answers its introspection,
// and the refusal every route that needs approve answers it: its code, and the scope its message
// and its WWW-Authenticate challenge name, empty for a refusal that carries no challenge.
type approveTestToken struct {
	name   string
	token  string
	answer ciphertoken.Introspection
	code   string
	scope  string
}

// approveTestTokens is every kind of token the broker mints for a session: one acting as its
// person, one an operator's entry mapped to one project, one of a machine nobody signed in on,
// and a job's two, named and public. Each lacks approve, the only scope an approve row needs.
// A read-only token is refused by its class before any scope is read.
func approveTestTokens(jkt string) []approveTestToken {
	return []approveTestToken{
		{"a person-scoped broker token", "a-person-scoped-token", personScopedTokenAnswer(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a consented broker token", "a-consented-token", consentedToken(jkt, model.PersonWord), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a named broker token", "a-named-token", liveNamedToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a service-only broker token", "a-service-only-token", serviceOnlyToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a job's named broker token", "a-job-named-token", liveJobNamedToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a job's public broker token", "a-job-public-token", liveJobPublicToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a read-only broker token", "a-read-only-token", readOnlyToken(jkt), contracts.DispatchReadOnlyToken, ""},
	}
}

// approveRows is every row of the server's own route table that needs approve: its OAuth scopes
// name it, or, on /api/v2, a rule of its Authorities does, which one value of the request needs
// (authorities_v2.go). The rows are read from the table, never listed here, so a row added later
// is held to the rule too.
func approveRows(served *server) []apiRoute {
	var rows []apiRoute
	for _, route := range served.routes() {
		if slices.Contains(route.OAuthScopes, model.ScopeApprove) || slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool {
			return slices.Contains(rule.Scopes, model.ScopeApprove)
		}) {
			rows = append(rows, route)
		}
	}
	return rows
}

// approveProbeBody is the body a probe of route sends. A row whose own scopes name approve refuses
// before its body is read, so routeProbeBody's serves it. A /api/v2 row where one value needs
// approve refuses only once its decoder has read that value (gateV2Authorities), so its probe is
// the arm of its union the first such rule names, as that arm's type writes its zero value. A rule
// of any other kind fails t rather than leave the row probed with a body that never meets it.
func approveProbeBody(t *testing.T, route apiRoute) json.RawMessage {
	t.Helper()
	if slices.Contains(route.OAuthScopes, model.ScopeApprove) {
		return json.RawMessage(routeProbeBody(route))
	}
	for _, rule := range route.Authorities {
		if !slices.Contains(rule.Scopes, model.ScopeApprove) {
			continue
		}
		member := unionMember(route.Body)
		if _, named := route.Body.Arms[rule.Value]; rule.Where.In != partBody || member == "" || rule.Where.Name != member || !named {
			t.Fatalf("%s %s: its rule %s needs %s, and the walk probes only a rule on an arm of a union",
				route.Method, route.Pattern, rule, model.ScopeApprove)
		}
		return unionArmBody(t, route, rule.Value)
	}
	t.Fatalf("%s %s names %s on no scope and no rule", route.Method, route.Pattern, model.ScopeApprove)
	return nil
}

// unionArmBody is the body the decoder of route's union reads as the arm named arm: that arm's type
// written as its zero value, so every member the arm declares, its required ones among them, is
// there, with the member the union is picked by naming the arm.
func unionArmBody(t *testing.T, route apiRoute, arm string) json.RawMessage {
	t.Helper()
	members := map[string]any{}
	written, err := json.Marshal(route.Body.Arms[arm])
	if err == nil {
		err = json.Unmarshal(written, &members)
	}
	if err != nil {
		t.Fatalf("%s %s: the arm %s writes no JSON object: %v", route.Method, route.Pattern, arm, err)
	}
	members[unionMember(route.Body)] = arm
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("%s %s: encode the arm %s: %v", route.Method, route.Pattern, arm, err)
	}
	return encoded
}

// newCredentialRelayRig is newBrokerTokenRig with the credential routes relaying to a fake secrets
// broker, which records every call Dispatch relays to it.
func newCredentialRelayRig(t *testing.T) (*fakeBrokerRig, *brokerTokenRig) {
	t.Helper()
	credentials := newFakeBrokerRig(t)
	return credentials, newBrokerTokenRigOn(t, testServerOptions{agentSecretsURL: credentials.server.URL})
}

// TestNoBrokerTokenGetsApprove: each row of the route table that needs approve, by its own scopes
// or, on /api/v2, by the one value of its body that needs it, refuses each test token that lacks
// approve with 403 before its handler runs. A token that acts for its person is refused for
// missing approve itself. Nothing reaches the secrets broker's decision routes. The same person's browser session is not
// refused for its credential on any row. The rows are the table's own; a walk that found none, or
// missed a row a stolen machine file would use (a credential approve, a machine login's revoke, a
// personal token's mint, a decision's Keep, each at /api/v1 and at the /api/v2 route that answers
// it), fails rather than passes.
func TestNoBrokerTokenGetsApprove(t *testing.T) {
	t.Parallel()
	credentials, rig := newCredentialRelayRig(t)
	caller := newBrokerCaller(t)
	tokens := approveTestTokens(caller.jkt)
	for _, token := range tokens {
		rig.broker.Says(token.token, token.answer)
	}

	rows := approveRows(rig.served)
	names := make([]string, 0, len(rows))
	for _, route := range rows {
		names = append(names, route.Method+" "+route.Pattern)
	}
	for _, want := range []string{
		"POST /api/v1/credential-requests/{id}/approve",
		"PUT /api/v2/credential-requests/{id}/state",
		"POST /api/v1/machine-logins/{id}/revoke",
		"DELETE /api/v2/machine-logins/{id}",
		"POST /api/v1/me/agent-tokens",
		"POST /api/v2/me/agent-tokens",
		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
	} {
		if !slices.Contains(names, want) {
			t.Fatalf("the route table's approve rows %v do not hold %s: the walk below cannot hold it to the rule", names, want)
		}
	}
	t.Logf("the route table names approve on %d rows: %v", len(rows), names)

	for _, route := range rows {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			path := routeProbePath(route.Pattern)
			body := approveProbeBody(t, route)
			before := credentials.calls
			for _, token := range tokens {
				response := rig.serve(caller.presenting(t, route.Method, path, token.token, body))
				refusal := decodeBody[refusalAnswer](t, response)
				if response.Code != http.StatusForbidden || refusal.Code != token.code {
					t.Fatalf("%s %s under %s = %d %s, want 403 %s", route.Method, route.Pattern, token.name,
						response.Code, response.Body.String(), token.code)
				}
				if token.scope == "" {
					continue
				}
				if challenge := response.Header().Get("WWW-Authenticate"); !strings.Contains(refusal.Error, token.scope) ||
					challenge != insufficientScopeChallenge(token.scope) {
					t.Fatalf("%s %s under %s refused %q with challenge %q, want the %s scope named in both",
						route.Method, route.Pattern, token.name, refusal.Error, challenge, token.scope)
				}
			}
			if reached := credentials.calls - before; reached != 0 {
				t.Fatalf("%s %s: the broker tokens' requests reached the secrets broker %d times, want none", route.Method, route.Pattern, reached)
			}
			browser := rig.serve(withPerson(brokerRequest(t, route.Method, path, body, "", ""), brokerTestPerson))
			if refused, why := authRefusal(browser); refused {
				t.Fatalf("%s %s refuses %s's browser session with %s: %s", route.Method, route.Pattern, brokerTestPerson, why, browser.Body.String())
			}
		})
	}
}

// signInApproveAnswer is the introspection answer of a box sign-in its person confirmed.
func signInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := personScopedTokenAnswer(jkt)
	answer.Scope = model.PersonWord + " " + ciphertoken.ScopeApprove
	return answer
}

func TestABoxSignInsApproveTokenActsWithPersonAndApproveAndNeverP0(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "confirmed-box-sign-in"
	rig.broker.Says(token, signInApproveAnswer(caller.jkt))
	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		t.Run(path, func(t *testing.T) {
			response := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
			got := decodeBody[whoamiAnswer](t, response).Scopes
			if response.Code != http.StatusOK || !slices.Equal(got, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)) {
				t.Fatalf("%s under a confirmed box sign-in = %d %s, want 200 with all ten resource scopes, approve and issue-create, never p0", path, response.Code, response.Body.String())
			}
		})
	}
	t.Run("credential", func(t *testing.T) {
		actor, _, err := rig.served.brokerTokenActor(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if err != nil || actor.Credential == nil || !actor.Credential.SignInApprove || actor.Credential.ApproveOnly {
			t.Fatalf("actor's credential = %+v, %v; want SignInApprove and not ApproveOnly", actor.Credential, err)
		}
	})
	t.Run("review", func(t *testing.T) {
		issue := createInteractionIssue(t, rig.handler, "APR", "Review from a confirmed box", "A spec")
		path := versionReviewPath(issue.PrimaryArtifactID, "1")
		response := rig.serve(caller.presenting(t, http.MethodPost, path, token, map[string]any{"state": "approved"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("review under a confirmed box sign-in = %d %s, want 201", response.Code, response.Body.String())
		}
		if reviews := listReviews(t, rig.handler, issue.PrimaryArtifactID); len(reviews) != 1 ||
			reviews[0].State != "approved" || reviews[0].Version != 1 || reviews[0].Actor.ID != brokerTestPerson {
			t.Fatalf("stored reviews = %+v, want one approval of version 1 by the sign-in's person", reviews)
		}
	})
	t.Run("p0 write", func(t *testing.T) {
		issue := createInteractionIssue(t, rig.handler, "APW", "Priority from a confirmed box", "A spec")
		assertScopeRefused(t, "a priority change by the confirmed box sign-in",
			rig.serve(caller.presenting(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, token, map[string]any{"priority": 0})),
			model.ScopeP0)
	})
}

// TestAnApproveOnlyTokensReviewRecordsItsGrantSet: the approve-only token reaches its real review
// route, and the act recorded beside the review holds the token's whole grant set, the ten
// resource scopes, approve and issue-create, never p0: not the broker's one-word approve scope or
// the legacy person word.
func TestAnApproveOnlyTokensReviewRecordsItsGrantSet(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	const token = "an-approve-only-token-recording-its-scopes"
	rig.broker.Says(token, approveOnlyAnswer(caller.jkt))
	issue := createInteractionIssue(t, rig.handler, "ASB", "Record the approval's scopes", "A document to approve.\n")

	response := rig.serve(caller.presenting(t, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", token, map[string]any{"state": "approved"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("the approve-only token's review = %d %s; want 201", response.Code, response.Body.String())
	}
	review := decodeBody[model.ArtifactReview](t, response)
	if review.State != "approved" || review.ArtifactID != issue.PrimaryArtifactID {
		t.Fatalf("review = %+v, want an approval of %s", review, issue.PrimaryArtifactID)
	}
	requirePersonActor(t, "the approve-only review's", review.Actor, brokerTestPerson)
	if !review.Actor.Proven {
		t.Fatalf("the review's actor = %+v, want its person proven", review.Actor)
	}
	act := review.Actor.Act
	if act == nil || act.Session != brokerTestSession || !act.SessionProven || act.TokenID != "" || act.TokenName != "" {
		t.Fatalf("the review's act = %+v, want the broker's proven session %s and no personal token row", act, brokerTestSession)
	}
	want := []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "issue-create",
	}
	if !slices.Equal(act.Scopes, want) {
		t.Fatalf("the review's act scopes = %v, want %v and no other scope", act.Scopes, want)
	}
}

// credentialCreationRows is the fixed inventory. A nil state list marks a whole row.
var credentialCreationRows = map[string][]string{
	"POST /api/v1/me/agent-tokens":                    nil,
	"PATCH /api/v1/me/agent-tokens/{id}":              nil,
	"POST /api/v2/me/agent-tokens":                    nil,
	"PATCH /api/v2/me/agent-tokens/{id}":              nil,
	"POST /api/v1/credential-requests/machine-lookup": nil,
	"POST /api/v1/credential-requests/{id}/approve":   nil,
	"POST /api/v1/credential-requests/{id}/deny":      nil,
	"POST /api/v2/machine-login-lookups":              nil,
	"PUT /api/v2/credential-requests/{id}/state":      {"approved", "denied"},
}

func TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T) {
	t.Parallel()
	broker, rig := newCredentialRelayRig(t)
	caller := newBrokerCaller(t)
	const token = "confirmed-box-with-approve"
	rig.broker.Says(token, signInApproveAnswer(caller.jkt))
	existing := mintPersonalToken(t, rig.handler, brokerTestPerson, "existing", credentialResourceScopes())
	routes := rig.served.routes()
	t.Run("declarations", func(t *testing.T) {
		seen := 0
		for _, route := range routes {
			name := route.Method + " " + route.Pattern
			states, listed := credentialCreationRows[name]
			if route.CreatesCredential != (listed && states == nil) || !slices.Equal(route.CreatesCredentialStates, states) {
				t.Errorf("%s: declared whole=%v, states=%v; inventory lists it=%v with states=%v",
					name, route.CreatesCredential, route.CreatesCredentialStates, listed, states)
			}
			if listed {
				seen++
			}
		}
		if seen != len(credentialCreationRows) {
			t.Fatalf("mounted %d inventory rows, want %d", seen, len(credentialCreationRows))
		}
	})
	tokens := func(t *testing.T) string {
		t.Helper()
		var snapshot string
		err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
			(select jsonb_agg(to_jsonb(t) order by id) from agent_tokens t),
			(select jsonb_agg(to_jsonb(t) order by id) from agent_read_tokens t)
		)::text`).Scan(&snapshot)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	// Each fixture stands for a different broker record and code. The gate has to refuse
	// before Dispatch learns which kind the code names.
	kinds := []struct {
		name, id, code string
		record         wire.RecordResponse
	}{
		{"machine login", strings.Repeat("a", 64), "ABCD-2345", wire.RecordResponse{Kind: "launcher_credential"}},
		{"Dispatch sign-in", strings.Repeat("b", 64), "BCDF-2345", wire.RecordResponse{Kind: "launcher_credential", DispatchScopes: new([]string{"person"})}},
		{wire.KindPersonSignInApprove, strings.Repeat("c", 64), "CDEF-2345", wire.RecordResponse{Kind: wire.KindPersonSignInApprove}},
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		states, listed := credentialCreationRows[name]
		if !listed {
			continue
		}
		if states == nil {
			states = []string{""}
		}
		for _, state := range states {
			for _, kind := range kinds {
				t.Run(strings.TrimSpace(name+" "+state)+" "+kind.name, func(t *testing.T) {
					target := strings.ReplaceAll(route.Pattern, "{id}", kind.id)
					body := map[string]any{"code": kind.code}
					if state != "" {
						body["state"] = state
					}
					if strings.Contains(target, "agent-tokens") {
						target = strings.ReplaceAll(route.Pattern, "{id}", existing.ID)
						body = map[string]any{"scopes": credentialResourceScopes(model.ScopeApprove)}
						if route.Method == http.MethodPost {
							body["name"] = "a token"
						}
					}
					kind.record.RecordID, kind.record.State = kind.id, "pending"
					broker.bodyByRoute["POST /v1/machine-logins/lookup"] = asJSON(t, kind.record)
					before, beforeTokens := broker.calls, tokens(t)
					request := caller.presenting(t, route.Method, target, token, body)
					request.Header.Set(contracts.IdempotencyKeyHeader, "refused-credential-write")
					response := rig.serve(request)
					if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != apicode.BrowserSignInRequired.Name() {
						t.Errorf("box sign-in: %d %s, want 403 BROWSER_SIGN_IN_REQUIRED", response.Code, response.Body.String())
					}
					if broker.calls != before || tokens(t) != beforeTokens {
						t.Error("the refused request reached the broker or wrote a personal token")
					}
					browser := rig.serve(withPerson(brokerRequest(t, route.Method, target, body, "", ""), brokerTestPerson))
					assertPastBoxApproveGate(t, browser)
				})
			}
		}
	}
	var claimed int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = 'refused-credential-write'`).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Errorf("refused credential writes claimed %d idempotency keys, want none", claimed)
	}
	t.Run("dismissed", func(t *testing.T) {
		before := broker.calls
		response := rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/credential-requests/"+kinds[0].id+"/state", token,
			map[string]string{"state": "dismissed"}))
		assertPastBoxApproveGate(t, response)
		if broker.calls != before+1 {
			t.Errorf("dismissed reached the broker %d times, want 1", broker.calls-before)
		}
	})
	for _, route := range approveRows(rig.served) {
		name := route.Method + " " + route.Pattern
		if _, listed := credentialCreationRows[name]; listed {
			continue
		}
		t.Run("allowed "+name, func(t *testing.T) {
			response := rig.serve(caller.presenting(t, route.Method, routeProbePath(route.Pattern), token, approveProbeBody(t, route)))
			assertPastBoxApproveGate(t, response)
		})
	}
}

// assertPastBoxApproveGate checks admission, not the outcome of the handler's own input checks.
func assertPastBoxApproveGate(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	refused, _ := authRefusal(response)
	if refused || (response.Code == http.StatusForbidden &&
		decodeBody[refusalAnswer](t, response).Code == apicode.BrowserSignInRequired.Name()) {
		t.Errorf("request did not pass the gate: %d %s", response.Code, response.Body.String())
	}
}

// TestNoJobTokenReachesARowThatNeedsAPerson: a job's token names its identity and no person, so it
// holds no OAuth scope, and each route whose declaration's OAuthScopes name person refuses both of
// a job's tokens 403 OAUTH_SCOPE_REQUIRED naming person before its handler runs; a route that needs
// approve as well names person, the first scope of its set. The walk is over every route the
// server mounts, on a server that mounts the test hooks, so every declaration is probed.
func TestNoJobTokenReachesARowThatNeedsAPerson(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	caller := newBrokerCaller(t)
	tokens := []struct {
		name, token string
		answer      ciphertoken.Introspection
	}{
		{"a job's named token", "a-job-named-token", liveJobNamedToken(caller.jkt)},
		{"a job's public token", "a-job-public-token", liveJobPublicToken(caller.jkt, "PRIV")},
	}
	for _, token := range tokens {
		rig.broker.Says(token.token, token.answer)
	}
	probed := 0
	for _, route := range rig.served.routes() {
		if !slices.Contains(route.OAuthScopes, model.ScopePerson) {
			continue
		}
		name := route.Method + " " + route.Pattern
		probed++
		t.Run(name, func(t *testing.T) {
			path := routeProbePath(route.Pattern)
			var body any
			if route.Method != http.MethodGet {
				body = json.RawMessage(routeProbeBody(route))
			}
			for _, token := range tokens {
				response := rig.serve(caller.presenting(t, route.Method, path, token.token, body))
				refusal := decodeBody[refusalAnswer](t, response)
				if response.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
					t.Fatalf("%s under %s = %d %s, want 403 %s", name, token.name, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
				}
				if challenge := response.Header().Get("WWW-Authenticate"); !strings.Contains(refusal.Error, model.ScopePerson) ||
					challenge != insufficientScopeChallenge(model.ScopePerson) {
					t.Fatalf("%s under %s refused %q with challenge %q, want the %s scope named in both",
						name, token.name, refusal.Error, challenge, model.ScopePerson)
				}
			}
		})
	}
	if probed == 0 {
		t.Fatal("no route's OAuthScopes name person: the walk held nothing to the rule")
	}
	t.Logf("%d routes' OAuthScopes name person", probed)
}
