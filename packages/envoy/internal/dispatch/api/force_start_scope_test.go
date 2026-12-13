package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const forceStartOwner = "owner@example.com"

func requireForceStartRefusal(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusForbidden {
		t.Fatalf("force-start refusal: status=%d, want %d", response.Code, http.StatusForbidden)
	}
	requireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
	if got := response.Header().Get("WWW-Authenticate"); got != insufficientScopeChallenge(model.ScopeForceStart) {
		t.Errorf("force-start refusal challenge = %q, want the force-start challenge", got)
	}
}

// requireForceStartCredential exercises both the resolved credential and the actual route gate.
// Each request is fresh: a broker proof is spent by one resolution, not reusable by the gate.
func requireForceStartCredential(t *testing.T, served *server, request func() *http.Request, want bool) {
	t.Helper()
	actor, _, err := served.callerWithScopes(request())
	if err != nil {
		t.Fatalf("resolve credential: %v", err)
	}
	if got := actor.Credential.Holds(model.ScopeForceStart); got != want {
		t.Errorf("Credential.Holds(force-start) = %v, want %v: scopes=%v", got, want, actor.Credential.Scopes)
	}
	response := httptest.NewRecorder()
	served.gateRouteScopes([]string{model.ScopeForceStart}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})(response, request())
	if want {
		if response.Code != http.StatusNoContent {
			t.Errorf("usable-grant route gate: status=%d body=%s, want 204", response.Code, response.Body.String())
		}
	} else {
		requireForceStartRefusal(t, response)
	}
}

func TestForceStartIsGrantedOnlyExplicitly(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	relay := newFakeBrokerRig(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t), agentSecretsURL: relay.server.URL})
	caller := newBrokerCaller(t)
	ctx := t.Context()
	browser := func(person string) func() *http.Request {
		return func() *http.Request { return newDispatchRequest(t, http.MethodPost, "/_force-start-gate", nil, person) }
	}
	bearer := func(token string) func() *http.Request {
		return func() *http.Request {
			request := newDispatchRequest(t, http.MethodPost, "/_force-start-gate", nil, "")
			request.Header.Set("Authorization", "Bearer "+token)
			return request
		}
	}
	broker := func(token string, answer ciphertoken.Introspection) func() *http.Request {
		rig.broker.Says(token, answer)
		return func() *http.Request { return caller.presenting(t, http.MethodPost, "/_force-start-gate", token, nil) }
	}

	t.Run("credentialSignIn browser without a stored grant", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, browser(forceStartOwner), false)
	})
	// Seed the configured identity, not a shared browser credential. A second boot preserves the
	// same row, including its original source and timestamp. No people row is needed to seed it.
	if _, err := rig.database.SeedForceStartOwner(ctx, forceStartOwner); err != nil {
		t.Fatal(err)
	}
	t.Run("credentialSignIn configured owner usable grant", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, browser(forceStartOwner), true)
	})
	var firstGrant string
	if err := rig.database.Pool.QueryRow(ctx, `select granted_at::text from explicit_scope_grants where person = $1`, forceStartOwner).Scan(&firstGrant); err != nil {
		t.Fatalf("configured owner seed is absent: %v", err)
	}
	if _, err := rig.database.SeedForceStartOwner(ctx, forceStartOwner); err != nil {
		t.Fatal(err)
	}
	var source, secondGrant string
	if err := rig.database.Pool.QueryRow(ctx, `select granted_by, granted_at::text from explicit_scope_grants where person = $1`, forceStartOwner).Scan(&source, &secondGrant); err != nil || source != "deployment-configuration" || secondGrant != firstGrant {
		t.Fatalf("configured owner seed is not idempotent: source=%q time=%q first=%q err=%v", source, secondGrant, firstGrant, err)
	}
	mint := func(scopes []string, name string) agentTokenResponse {
		t.Helper()
		body := map[string]any{"name": name}
		if scopes != nil {
			body["scopes"] = scopes
		}
		response := dispatchRequest(t, rig.handler, http.MethodPost, agentTokensPath, body, forceStartOwner)
		if response.Code != http.StatusCreated {
			t.Fatalf("mint %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		return decodeBody[agentTokenResponse](t, response)
	}
	defaults := mint(nil, "new default token")
	existing := personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopePerson, model.ScopeApprove)
	p0 := personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	readOnly := mint([]string{model.ScopeRead, model.ScopePerson}, "read only")
	issueCreator := mint([]string{model.ScopeIssueCreate}, "issue-create without Force start")
	controller := liveNamedToken(caller.jkt)
	controller.Scope = model.ScopeIssueCreate
	for _, row := range []struct {
		name    string
		request func() *http.Request
	}{
		{"credentialSignIn another person's browser", browser("bob")},
		{"credentialPersonalToken new default despite the maker's grant", bearer(defaults.Token)},
		{"credentialPersonalToken existing person approve despite its owner's grant", bearer(existing)},
		{"credentialPersonalToken p0 token", bearer(p0)},
		{"credentialPersonalToken issue-create token", bearer(issueCreator.Token)},
		{"credentialPersonalToken agent_read_tokens reader", bearer(readOnly.Token)},
		{"credentialSharedToken deployment shared bearer", bearer("agent-token")},
		{"credentialServiceToken projected Kubernetes pod bearer", bearer(issuer.mint(t, serviceTokenAudience))},
		{"credentialBrokerToken ordinary broker person", broker("ordinary-person", personScopedTokenAnswer(caller.jkt))},
		{"credentialBrokerToken project broker person", broker("project-person", liveNamedToken(caller.jkt))},
		{"credentialBrokerToken pod job", broker("pod-job", liveJobNamedToken(caller.jkt))},
		{"credentialBrokerToken daemon legion-status", broker("daemon", liveDaemonToken(caller.jkt))},
		{"credentialBrokerToken controller issue-create", broker("issue-controller", controller)},
		{"credentialBrokerToken read-only service", broker("read-service", readOnlyToken(caller.jkt))},
		{"credentialBrokerToken consented person without force-start", broker("ordinary-consent", consentedToken(caller.jkt, "person p0"))},
	} {
		t.Run(row.name, func(t *testing.T) { requireForceStartCredential(t, rig.served, row.request, false) })
	}

	// A person's grant does not widen their unscoped token. Both that token and a non-owner
	// browser must fail before a mint, a scope rewrite or any consent relay changes state.
	for _, giver := range []struct {
		name string
		send tokenSender
	}{
		{"non-owner browser with nil ActorAct", func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, method, path, body, "bob")
		}},
		{"unscoped personal token of the granted person", bearerSender(rig.handler, existing)},
	} {
		for _, operation := range []string{"mint", "widen", "consent"} {
			t.Run("refused-delegation "+giver.name+" "+operation, func(t *testing.T) {
				before := forceStartState(t, rig)
				relays := len(relay.relaysSince(0))
				method, path := http.MethodPost, agentTokensPath
				body := map[string]any{"name": "must not be minted", "scopes": []string{model.ScopePerson, model.ScopeApprove, model.ScopeForceStart}}
				if operation == "widen" {
					owner := forceStartOwner
					if strings.HasPrefix(giver.name, "non-owner") {
						owner = "bob"
					}
					target := personalTokenOwnedBy(t, rig.database, owner, model.ScopePerson, model.ScopeApprove)
					method, path = http.MethodPatch, agentTokensPath+"/"+personalTokenID(t, rig.database, target)
					before = forceStartState(t, rig)
				}
				if operation == "consent" {
					path = "/api/v1/credential-requests/" + strings.Repeat("a", 64) + "/approve"
					body = map[string]any{"code": "ABCD-1234", "scopes": []string{model.ScopeForceStart}}
				}
				requireForceStartRefusal(t, giver.send(t, method, path, body))
				if after := forceStartState(t, rig); after != before {
					t.Errorf("refused-delegation changed stored grants or token scopes: before=%s after=%s", before, after)
				}
				if got := len(relay.relaysSince(0)); got != relays {
					t.Errorf("refused-delegation consent reached the broker: relays=%d before=%d", got, relays)
				}
			})
		}
	}

	granted := mint([]string{model.ScopeForceStart}, "explicit agent grant")
	t.Run("credentialPersonalToken explicitly granted agent usable grant", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, bearer(granted.Token), true)
		if got := actScopes(&model.Credential{Scopes: []string{model.ScopePerson, model.ScopeForceStart, model.ScopeP0}}); !slices.Equal(got, []string{model.ScopePerson, model.ScopeP0}) {
			t.Errorf("recorded act gained force-start: %v", got)
		}
		authenticated, err := rig.served.personalTokenActor(t.Context(), granted.Token)
		if err != nil {
			t.Fatal(err)
		}
		if recorded := deployWriterOf(authenticated); recorded.Act == nil || slices.Contains(recorded.Act.Scopes, model.ScopeForceStart) {
			t.Errorf("deploy attribution recorded force-start or lost the token identity: %+v", recorded.Act)
		}
		for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
			response := agentRequest(t, rig.handler, http.MethodGet, path, nil, granted.Token)
			if response.Code != http.StatusOK || !slices.Contains(decodeBody[struct {
				Scopes []string `json:"scopes"`
			}](t, response).Scopes, model.ScopeForceStart) {
				t.Errorf("holder's %s does not report force-start: %d %s", path, response.Code, response.Body.String())
			}
		}
		listed := dispatchRequest(t, rig.handler, http.MethodGet, agentTokensPath, nil, forceStartOwner)
		var found bool
		for _, token := range decodeBody[[]agentTokenRow](t, listed) {
			if token.ID == granted.ID {
				found = slices.Contains(token.Scopes, model.ScopeForceStart)
			}
		}
		if !found {
			t.Error("token list omitted the explicit force-start grant")
		}
	})
	// The generic consent vocabulary can carry force-start, but verification intersects it with
	// the person's live grant. Revoking that grant must also affect a cached introspection.
	consent := consentedToken(caller.jkt, "force-start person")
	consent.Person = forceStartOwner
	consentRequest := broker("force-consent", consent)
	t.Run("credentialBrokerToken explicitly consented holder usable grant", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, consentRequest, true)
	})
	if _, err := rig.database.Pool.Exec(ctx, `delete from explicit_scope_grants where person = $1`, forceStartOwner); err != nil {
		t.Fatal(err)
	}
	t.Run("credentialSignIn same cookie after person grant revoked", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, browser(forceStartOwner), false)
	})
	t.Run("credentialBrokerToken consent after person grant revoked", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, consentRequest, false)
	})
	t.Run("credentialPersonalToken grant is its own not its person's", func(t *testing.T) {
		requireForceStartCredential(t, rig.served, bearer(granted.Token), true)
	})
}

func TestForceStartAndIssueCreateRemainIndependentWhenMinting(t *testing.T) {
	t.Parallel()
	for _, path := range []string{agentTokensPath, "/api/v2/me/agent-tokens"} {
		t.Run(path, func(t *testing.T) {
			rig := newBrokerTokenRig(t)
			if _, err := rig.database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
				t.Fatal(err)
			}
			scopes := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate, model.ScopeForceStart}
			parent := dispatchRequest(t, rig.handler, http.MethodPost, path,
				map[string]any{"name": "holder of both explicit scopes", "scopes": scopes}, forceStartOwner)
			requireTaken(t, "mint the explicit holder", parent, http.StatusCreated)
			holder := decodeBody[agentTokenResponse](t, parent)
			if !slices.Equal(holder.Scopes, scopes) {
				t.Fatalf("explicit mint holds %v, want %v", holder.Scopes, scopes)
			}
			recorded := actScopes(&model.Credential{Scopes: holder.Scopes})
			if !slices.Equal(recorded, []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate}) {
				t.Errorf("historical act holds %v, want ordinary scopes including issue-create but not force-start", recorded)
			}
			defaultChild := agentRequest(t, rig.handler, http.MethodPost, path,
				map[string]any{"name": "ordinary child of the holder"}, holder.Token)
			requireTaken(t, "mint ordinary defaults", defaultChild, http.StatusCreated)
			if got := decodeBody[agentTokenResponse](t, defaultChild).Scopes; !slices.Equal(got, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Errorf("default child holds %v, want person and approve only", got)
			}
			explicitChild := agentRequest(t, rig.handler, http.MethodPost, path,
				map[string]any{"name": "explicit child", "scopes": []string{model.ScopeIssueCreate, model.ScopeForceStart}}, holder.Token)
			requireTaken(t, "delegate both scopes explicitly", explicitChild, http.StatusCreated)
			if got := decodeBody[agentTokenResponse](t, explicitChild).Scopes; !slices.Equal(got, []string{model.ScopeIssueCreate, model.ScopeForceStart}) {
				t.Errorf("explicit child holds %v, want issue-create and force-start only", got)
			}
			before := forceStartState(t, rig)
			reader := dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{
				"name": "invalid combined reader", "scopes": []string{model.ScopeRead, model.ScopeIssueCreate, model.ScopeForceStart},
			}, forceStartOwner)
			requireRefused(t, reader, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
			if after := forceStartState(t, rig); after != before {
				t.Error("the refused reader changed token scopes or explicit grants")
			}
		})
	}
}

func TestCookieForceStartGrantIsReadOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	recorder := &statementRecorder{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: recorder})
	if _, err := database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, method, path string
		body               any
		status, grants     int
	}{
		{name: "ordinary read", method: http.MethodGet, path: "/api/v1/users", status: http.StatusOK},
		{name: "ordinary scope gate", method: http.MethodGet, path: agentTokensPath, status: http.StatusOK},
		{name: "whoami", method: http.MethodGet, path: "/api/v1/whoami", status: http.StatusOK, grants: 1},
		{name: "me", method: http.MethodGet, path: "/api/v2/me", status: http.StatusOK, grants: 1},
		{name: "default mint", method: http.MethodPost, path: agentTokensPath,
			body: map[string]any{"name": "ordinary defaults"}, status: http.StatusCreated},
		{name: "explicit delegation", method: http.MethodPost, path: agentTokensPath,
			body: map[string]any{"name": "explicit grant", "scopes": []string{model.ScopeForceStart}}, status: http.StatusCreated, grants: 1},
		{name: "force-start scope gate", method: http.MethodPost, path: "/api/v2/issues/NOPE-404/force-start-requests",
			status: http.StatusNotFound, grants: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := newDispatchRequest(t, row.method, row.path, row.body, forceStartOwner)
			request = request.WithContext(context.WithValue(request.Context(), recordingKey{}, true))
			response := httptest.NewRecorder()
			statements := recorder.record(func() { handler.ServeHTTP(response, request) })
			if response.Code != row.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), row.status)
			}
			grants := 0
			for _, statement := range statements {
				if strings.Contains(statement.SQL, "select exists (select 1 from explicit_scope_grants where person") {
					grants++
				}
			}
			if grants != row.grants {
				t.Errorf("sent %d cookie grant lookups, want %d: %+v", grants, row.grants, statements)
			}
		})
	}
}

func TestCookieForceStartGrantIsConsistentWithinARequestAndFreshOnTheNext(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	if _, err := database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
		t.Fatal(err)
	}
	// Revoke between the route's authentication and its real me response. This
	// request keeps its authorization snapshot; the next one must see revocation.
	mux := http.NewServeMux()
	found := false
	for _, route := range served.routes() {
		if route.Method != http.MethodGet || route.Pattern != "/api/v2/me" {
			continue
		}
		found = true
		me := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			if !served.requireAuthenticated(w, r) {
				return
			}
			if _, err := database.Pool.Exec(r.Context(), `delete from explicit_scope_grants where person = $1`, forceStartOwner); err != nil {
				t.Fatal(err)
			}
			me(w, r)
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}
	if !found {
		t.Fatal("GET /api/v2/me is not mounted")
	}
	first := dispatchRequest(t, mux, http.MethodGet, "/api/v2/me", nil, forceStartOwner)
	requireTaken(t, "read the already-authenticated request", first, http.StatusOK)
	snapshot := decodeBody[meV2](t, first)
	if snapshot.Kind != "user" || snapshot.Person == nil || *snapshot.Person != forceStartOwner ||
		!slices.Contains(snapshot.Scopes, model.ScopeForceStart) {
		t.Fatalf("the request lost its authenticated person or grant after revocation: %+v", snapshot)
	}
	next := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me", nil, forceStartOwner)
	requireTaken(t, "read a fresh request after revocation", next, http.StatusOK)
	current := decodeBody[meV2](t, next)
	if current.Kind != "user" || current.Person == nil || *current.Person != forceStartOwner ||
		slices.Contains(current.Scopes, model.ScopeForceStart) {
		t.Fatalf("the next request lost its person or retained the revoked grant: %+v", current)
	}
}

func forceStartState(t *testing.T, rig *brokerTokenRig) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select jsonb_agg(to_jsonb(g) order by person, token_id) from explicit_scope_grants g),
		(select jsonb_agg(jsonb_build_array(id, scopes) order by id) from agent_tokens),
		(select jsonb_agg(jsonb_build_array(id, scopes) order by id) from agent_read_tokens)
	)::text`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestTokenScopeEditsPreserveExistingForceStartGrants(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, credential := range []string{"browser", "personal token"} {
			t.Run(version+" "+credential, func(t *testing.T) {
				rig := newBrokerTokenRig(t)
				ctx := t.Context()
				if _, err := rig.database.SeedForceStartOwner(ctx, forceStartOwner); err != nil {
					t.Fatal(err)
				}
				withGrant := []string{model.ScopePerson, model.ScopeApprove, model.ScopeForceStart}
				target := mintPersonalToken(t, rig.handler, forceStartOwner, "keep its grant", withGrant)
				ordinary := personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopePerson, model.ScopeApprove)
				caller := personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopePerson, model.ScopeApprove)
				path := version + "/me/agent-tokens"
				send := tokenSender(func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
					return dispatchRequest(t, rig.handler, method, path, body, forceStartOwner)
				})
				if credential == "personal token" {
					send = bearerSender(rig.handler, caller)
				}
				if _, err := rig.database.Pool.Exec(ctx, `delete from explicit_scope_grants where person = $1`, forceStartOwner); err != nil {
					t.Fatal(err)
				}
				grantState := func() string {
					t.Helper()
					var state string
					if err := rig.database.Pool.QueryRow(ctx, `
						select jsonb_build_array(granted_by, granted_at)::text
						from explicit_scope_grants where token_id = $1 and scope = $2
					`, target.ID, model.ScopeForceStart).Scan(&state); err != nil {
						t.Fatalf("read the retained grant: %v", err)
					}
					return state
				}
				originalGrant := grantState()
				for _, scopes := range [][]string{
					{model.ScopePerson, model.ScopeForceStart},
					{model.ScopeForceStart},
				} {
					response := send(t, http.MethodPatch, path+"/"+target.ID, map[string]any{"scopes": scopes})
					if response.Code != http.StatusOK {
						t.Fatalf("preserve the existing grant: status=%d, want 200", response.Code)
					}
					if got := decodeBody[agentTokenRow](t, response).Scopes; !slices.Equal(got, scopes) {
						t.Errorf("scope edit answered %v, want %v", got, scopes)
					}
					current := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/whoami", nil, target.Token)
					if current.Code != http.StatusOK {
						t.Fatalf("read the changed token's scopes: status=%d, want 200", current.Code)
					}
					if got := decodeBody[struct {
						Scopes []string `json:"scopes"`
					}](t, current).Scopes; !slices.Equal(got, scopes) {
						t.Errorf("changed token holds %v, want %v", got, scopes)
					}
					if got := grantState(); got != originalGrant {
						t.Errorf("preserving scopes replaced the grant's giver or time: got %s, want %s", got, originalGrant)
					}
				}
				before := forceStartState(t, rig)
				requireForceStartRefusal(t, send(t, http.MethodPost, path,
					map[string]any{"name": "cannot delegate", "scopes": withGrant}))
				requireForceStartRefusal(t, send(t, http.MethodPatch, path+"/"+personalTokenID(t, rig.database, ordinary),
					map[string]any{"scopes": withGrant}))
				if got := forceStartState(t, rig); got != before {
					t.Error("refused mint or widening changed token scopes or grants")
				}
				removed := send(t, http.MethodPatch, path+"/"+target.ID, map[string]any{"scopes": []string{}})
				if removed.Code != http.StatusOK {
					t.Fatalf("remove the retained grant: status=%d, want 200", removed.Code)
				}
				before = forceStartState(t, rig)
				requireForceStartRefusal(t, send(t, http.MethodPatch, path+"/"+target.ID,
					map[string]any{"scopes": []string{model.ScopeForceStart}}))
				if got := forceStartState(t, rig); got != before {
					t.Error("an unscoped edit recreated a removed grant or changed token scopes")
				}
			})
		}
	}
}

func TestAConcurrentForceStartRevocationCannotBeUndoneByScopePreservation(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, revokeToken := range []bool{false, true} {
			name := "grant revoked"
			if revokeToken {
				name = "token revoked"
			}
			t.Run(version+" "+name, func(t *testing.T) {
				rig := newBrokerTokenRig(t)
				ctx := t.Context()
				if _, err := rig.database.SeedForceStartOwner(ctx, forceStartOwner); err != nil {
					t.Fatal(err)
				}
				target := mintPersonalToken(t, rig.handler, forceStartOwner, "concurrent revoke",
					[]string{model.ScopePerson, model.ScopeApprove, model.ScopeForceStart})
				if _, err := rig.database.Pool.Exec(ctx, `delete from explicit_scope_grants where person = $1`, forceStartOwner); err != nil {
					t.Fatal(err)
				}
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if revokeToken {
					if _, err := tx.Exec(ctx, `update agent_tokens set revoked_at = now() where id = $1`, target.ID); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := tx.Exec(ctx, `delete from explicit_scope_grants where token_id = $1`, target.ID); err != nil {
					t.Fatal(err)
				}
				var revoker int64
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&revoker); err != nil {
					t.Fatal(err)
				}
				request := newDispatchRequest(t, http.MethodPatch, version+"/me/agent-tokens/"+target.ID,
					map[string]any{"scopes": []string{model.ScopePerson, model.ScopeForceStart}}, forceStartOwner)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					answered <- response
				}()
				var response *httptest.ResponseRecorder
				testwait.UntilPolling(t, 5*time.Millisecond, "the scope edit to wait on the revocation or answer", func() (bool, bool) {
					select {
					case response = <-answered:
						return false, true
					default:
					}
					var waiting bool
					if err := rig.database.Pool.QueryRow(ctx, `
						select exists (select 1 from pg_stat_activity
						where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))
					`, revoker).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting
				})
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if response == nil {
					response = testwait.Receive(t, "the scope edit after the revocation committed", answered)
				}
				wantScopes := []string{model.ScopePerson, model.ScopeApprove}
				switch response.Code {
				case http.StatusOK:
					wantScopes = []string{model.ScopePerson}
					if got := decodeBody[agentTokenRow](t, response).ID; got != target.ID {
						t.Errorf("scope edit answered token %q, want %q", got, target.ID)
					}
				case http.StatusForbidden:
					requireForceStartRefusal(t, response)
				default:
					t.Fatalf("concurrent scope edit: status=%d, want 200 or 403", response.Code)
				}
				var grants int
				var scopes []string
				var revoked bool
				if err := rig.database.Pool.QueryRow(ctx, `
					select scopes, (select count(*) from explicit_scope_grants where token_id = agent_tokens.id), revoked_at is not null
					from agent_tokens where id = $1
				`, target.ID).Scan(&scopes, &grants, &revoked); err != nil {
					t.Fatal(err)
				}
				if grants != 0 || slices.Contains(scopes, model.ScopeForceStart) {
					t.Errorf("revocation lost to scope preservation: grants=%d ordinary scopes=%v", grants, scopes)
				}
				if !slices.Equal(scopes, wantScopes) {
					t.Errorf("ordinary scopes after status %d = %v, want %v", response.Code, scopes, wantScopes)
				}
				if revoked != revokeToken {
					t.Errorf("token revoked = %v, want %v", revoked, revokeToken)
				}
				current := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/whoami", nil, target.Token)
				if revokeToken {
					if current.Code != http.StatusUnauthorized {
						t.Errorf("revoked token whoami: status=%d, want 401", current.Code)
					}
				} else {
					if current.Code != http.StatusOK {
						t.Fatalf("remaining token whoami: status=%d, want 200", current.Code)
					}
					if got := decodeBody[struct {
						Scopes []string `json:"scopes"`
					}](t, current).Scopes; !slices.Equal(got, wantScopes) {
						t.Errorf("remaining token holds %v, want %v", got, wantScopes)
					}
				}
			})
		}
	}
}

// The pinned previous release reads arrays without grants and rewrites the complete scopes set.
// Run its exact statements over this schema, as the two-build token test does on its shared DB.
func TestAForceStartScopeSurvivesAMixedBuild(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	if _, err := database.SeedForceStartOwner(ctx, forceStartOwner); err != nil {
		t.Fatal(err)
	}
	minted := dispatchRequest(t, handler, http.MethodPost, agentTokensPath,
		map[string]any{"name": "mixed build", "scopes": []string{model.ScopeForceStart}}, forceStartOwner)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint explicit grant: %d %s", minted.Code, minted.Body.String())
	}
	token := decodeBody[agentTokenResponse](t, minted)
	other := personalTokenOwnedBy(t, database, forceStartOwner, model.ScopePerson, model.ScopeApprove)
	otherID := personalTokenID(t, database, other)
	hash := sha256.Sum256([]byte(token.Token))
	// 60bb598af71ecac915c7eefcfc01cb997814a031, api/agent_tokens.go personalTokenActor.
	var id, name, owner string
	var oldScopes []string
	var revoked any
	var readOnly bool
	if err := database.Pool.QueryRow(ctx, `
		select id::text, name, owner, scopes, revoked_at, false
		from agent_tokens
		where token_hash = $1
		union all
		select id::text, name, owner, scopes, revoked_at, true
		from agent_read_tokens
		where token_hash = $1
	`, hash[:]).Scan(&id, &name, &owner, &oldScopes, &revoked, &readOnly); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(oldScopes, model.ScopePerson) || readOnly {
		t.Fatalf("previous build read person in place of force-start: %v readOnly=%v", oldScopes, readOnly)
	}
	// The same release's agentTokensOf read. The grant is intentionally invisible to it.
	rows, err := database.Pool.Query(ctx, `
		select id::text, name, prefix, scopes, created_at, last_used_at, revoked_at
		from agent_tokens
		where owner = $1
		union all
		select id::text, name, prefix, scopes, created_at, last_used_at, revoked_at
		from agent_read_tokens
		where owner = $1
		order by created_at desc
	`, owner)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		listed, err := scanAgentToken(rows)
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if listed.ID == token.ID && slices.Contains(listed.Scopes, model.ScopePerson) {
			t.Errorf("previous token list replaced the explicit grant with person: %v", listed.Scopes)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	// The pinned build's updateAgentTokenScopesFrom, byte-for-byte SQL and whole-array rewrite.
	var rewritten model.AgentToken
	rewritten, err = scanAgentToken(database.Pool.QueryRow(ctx, `
		update agent_tokens
		set scopes = $3
		where id = $1 and owner = $2
		returning id::text, name, prefix, scopes, created_at, last_used_at, revoked_at`, id, owner, []string{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(rewritten.Scopes) != 0 {
		t.Errorf("older rewrite substituted person for the grant: %v", rewritten.Scopes)
	}
	if _, err := database.Pool.Exec(ctx, `
		update agent_tokens
		set scopes = $3
		where id = $1 and owner = $2
		returning id::text, name, prefix, scopes, created_at, last_used_at, revoked_at`, otherID, owner, []string{model.ScopePerson}); err != nil {
		t.Fatal(err)
	}
	var grants, otherGrants int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where token_id = $1), count(*) filter (where token_id = $2) from explicit_scope_grants`, id, otherID).Scan(&grants, &otherGrants); err != nil {
		t.Fatal(err)
	}
	if grants != 1 || otherGrants != 0 {
		t.Errorf("older rewrite lost or copied the explicit grant: holder=%d another=%d", grants, otherGrants)
	}
	for _, row := range []struct {
		token string
		want  bool
	}{{token.Token, true}, {other, false}} {
		requireForceStartCredential(t, served, func() *http.Request {
			r := newDispatchRequest(t, http.MethodPost, "/_force-start-gate", nil, "")
			r.Header.Set("Authorization", "Bearer "+row.token)
			return r
		}, row.want)
	}
	current := agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token.Token)
	var answer struct {
		Scopes []string `json:"scopes"`
	}
	if err := json.Unmarshal(current.Body.Bytes(), &answer); err != nil || current.Code != http.StatusOK || !slices.Equal(answer.Scopes, []string{model.ScopeForceStart}) {
		t.Errorf("new reader after older rewrite: status=%d scopes=%v err=%v, want force-start alone", current.Code, answer.Scopes, err)
	}
}
