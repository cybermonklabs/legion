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

type approveTestToken struct {
	name   string
	token  string
	answer ciphertoken.Introspection
	code   string
	scope  string
}

func approveTestTokens(jkt string) []approveTestToken {
	return []approveTestToken{
		{"a person-scoped broker token", "a-person-scoped-token", personScopedTokenAnswer(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a consented broker token", "a-consented-token", consentedToken(jkt, model.ScopePerson), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a named broker token", "a-named-token", liveNamedToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a service-only broker token", "a-service-only-token", serviceOnlyToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a job's named broker token", "a-job-named-token", liveJobNamedToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a job's public broker token", "a-job-public-token", liveJobPublicToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a read-only broker token", "a-read-only-token", readOnlyToken(jkt), contracts.DispatchReadOnlyToken, ""},
	}
}

func approveRows(served *server) []apiRoute {
	var rows []apiRoute
	for _, route := range served.routes() {
		if slices.Contains(route.Caller.scopes(), model.ScopeApprove) || slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool {
			return slices.Contains(rule.Scopes, model.ScopeApprove)
		}) {
			rows = append(rows, route)
		}
	}
	return rows
}

func approveProbeBody(t *testing.T, route apiRoute) json.RawMessage {
	t.Helper()
	if slices.Contains(route.Caller.scopes(), model.ScopeApprove) {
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

func newCredentialRelayRig(t *testing.T) (*fakeBrokerRig, *brokerTokenRig) {
	t.Helper()
	credentials := newFakeBrokerRig(t)
	return credentials, newBrokerTokenRigOn(t, testServerOptions{agentSecretsURL: credentials.server.URL, admins: []string{brokerTestPerson}})
}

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
			if refused, why := authRefusal(browser, route.Caller); refused {
				t.Fatalf("%s %s refuses %s's browser session with %s: %s", route.Method, route.Pattern, brokerTestPerson, why, browser.Body.String())
			}
		})
	}
}

func signInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := personScopedTokenAnswer(jkt)
	answer.Scope = model.ScopePerson + " " + ciphertoken.ScopeApprove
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
			slices.Sort(got)
			if response.Code != http.StatusOK || !slices.Equal(got, []string{model.ScopeApprove, model.ScopePerson}) {
				t.Fatalf("%s under a confirmed box sign-in = %d %s, want 200 with person and approve alone", path, response.Code, response.Body.String())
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

var credentialCreationRows = map[string][]string{
	"POST /api/v1/me/agent-tokens":                    nil,
	"PATCH /api/v1/me/agent-tokens/{id}":              nil,
	"POST /api/v2/me/agent-tokens":                    nil,
	"PATCH /api/v2/me/agent-tokens/{id}":              nil,
	"POST /api/v1/credential-requests/machine-lookup": nil,
	"POST /api/v1/credential-requests/{id}/approve":   nil,
	"POST /api/v1/credential-requests/{id}/deny":      nil,
	"POST /api/v2/machine-login-lookups":              nil,
	"POST /api/v2/members/{email}/passkey-links":      nil,
	"PUT /api/v2/credential-requests/{id}/state":      {"approved", "denied"},
}

func TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T) {
	t.Parallel()
	broker, rig := newCredentialRelayRig(t)
	caller := newBrokerCaller(t)
	const token = "confirmed-box-with-approve"
	rig.broker.Says(token, signInApproveAnswer(caller.jkt))
	existing := mintPersonalToken(t, rig.handler, brokerTestPerson, "existing", []string{model.ScopePerson})
	routes := rig.served.routes()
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
					target = strings.ReplaceAll(target, "{email}", "listed@example.com")
					body := map[string]any{"code": kind.code}
					if state != "" {
						body["state"] = state
					}
					if strings.Contains(target, "agent-tokens") {
						target = strings.ReplaceAll(route.Pattern, "{id}", existing.ID)
						body = map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}
						if route.Method == http.MethodPost {
							body["name"] = "a token"
						}
					}
					var payload any = body
					if strings.HasSuffix(target, "/passkey-links") {
						payload = nil
					}
					kind.record.RecordID, kind.record.State = kind.id, "pending"
					broker.bodyByRoute["POST /v1/machine-logins/lookup"] = asJSON(t, kind.record)
					before, beforeTokens := broker.calls, tokens(t)
					request := caller.presenting(t, route.Method, target, token, payload)
					request.Header.Set(contracts.IdempotencyKeyHeader, "refused-credential-write")
					response := rig.serve(request)
					if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != apicode.BrowserSignInRequired.Name() {
						t.Errorf("box sign-in: %d %s, want 403 BROWSER_SIGN_IN_REQUIRED", response.Code, response.Body.String())
					}
					if broker.calls != before || tokens(t) != beforeTokens {
						t.Error("the refused request reached the broker or wrote a personal token")
					}
					browser := rig.serve(withPerson(brokerRequest(t, route.Method, target, payload, "", ""), brokerTestPerson))
					assertPastBoxApproveGate(t, route, browser)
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
		const stateRow = "PUT /api/v2/credential-requests/{id}/state"
		at := slices.IndexFunc(routes, func(route apiRoute) bool { return route.Method+" "+route.Pattern == stateRow })
		if at < 0 {
			t.Fatalf("the table mounts no %s", stateRow)
		}
		before := broker.calls
		response := rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/credential-requests/"+kinds[0].id+"/state", token,
			map[string]string{"state": "dismissed"}))
		assertPastBoxApproveGate(t, routes[at], response)
		if broker.calls != before+1 {
			t.Errorf("dismissed reached the broker %d times, want 1", broker.calls-before)
		}
	})
	const member = "member@example.com"
	seedMember(t, rig.database, rig.deps, member, "full", "")
	for _, route := range approveRows(rig.served) {
		name := route.Method + " " + route.Pattern
		if _, listed := credentialCreationRows[name]; listed {
			continue
		}
		if route.Caller.auth() == "sign-in" {
			t.Run("sign-in only "+name, func(t *testing.T) {
				response := rig.serve(caller.presenting(t, route.Method, routeProbePath(route.Pattern), token, approveProbeBody(t, route)))
				if refused, code := authRefusal(response, route.Caller); !refused || code != "403 "+apicode.OAuthScopeRequired.V1Name() {
					t.Errorf("box sign-in: %d %s, want 403 %s", response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
				}
			})
			continue
		}
		if route.Caller.Kind != callerAdminApprove {
			t.Run("allowed "+name, func(t *testing.T) {
				response := rig.serve(caller.presenting(t, route.Method, routeProbePath(route.Pattern), token, approveProbeBody(t, route)))
				assertPastBoxApproveGate(t, route, response)
			})
			continue
		}
		t.Run("refused "+name, func(t *testing.T) {
			target := strings.ReplaceAll(routeProbePath(route.Pattern), "{email}", member)
			var body any = map[string]string{"member_kind": "full"}
			want := http.StatusOK
			if route.Method == http.MethodDelete {
				body = nil
				want = http.StatusNoContent
			}
			response := rig.serve(caller.presenting(t, route.Method, target, token, body))
			if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != apicode.AdminRequired.Name() {
				t.Fatalf("%s under the confirmed box token answered %d %s, want 403 ADMIN_REQUIRED", name, response.Code, response.Body.String())
			}
			browser := rig.serve(withPerson(brokerRequest(t, route.Method, target, body, "", ""), brokerTestPerson))
			if browser.Code != want {
				t.Fatalf("%s from %s's browser answered %d %s, want %d", name, brokerTestPerson, browser.Code, browser.Body.String(), want)
			}
		})
	}
}

func assertPastBoxApproveGate(t *testing.T, route apiRoute, response *httptest.ResponseRecorder) {
	t.Helper()
	refused, _ := authRefusal(response, route.Caller)
	if refused || (response.Code == http.StatusForbidden &&
		decodeBody[refusalAnswer](t, response).Code == apicode.BrowserSignInRequired.Name()) {
		t.Errorf("request did not pass the gate: %d %s", response.Code, response.Body.String())
	}
}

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
		if !slices.Contains(route.Caller.scopes(), model.ScopePerson) {
			continue
		}
		name := route.Method + " " + route.Pattern
		probed++
		t.Run(name, func(t *testing.T) {
			path := routeProbePath(route.Pattern)
			var body any
			if route.Method != http.MethodGet {
				body = routeProbePayload(route)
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
		t.Fatal("no route's caller rule implies person: the walk held nothing to the rule")
	}
	t.Logf("%d routes' caller rules imply person", probed)
}
