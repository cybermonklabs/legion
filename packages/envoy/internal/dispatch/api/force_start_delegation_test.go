package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestForceStartDelegationAndRevocation(t *testing.T) {
	t.Parallel()
	relay := newFakeBrokerRig(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentSecretsURL: relay.server.URL})
	ctx := t.Context()
	if _, err := database.SeedForceStartOwner(ctx, forceStartOwner); err != nil {
		t.Fatal(err)
	}
	withGrant := []string{model.ScopePerson, model.ScopeApprove, model.ScopeForceStart}
	minted := dispatchRequest(t, handler, http.MethodPost, agentTokensPath,
		map[string]any{"name": "delegator", "scopes": withGrant}, forceStartOwner)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint delegator: %d %s", minted.Code, minted.Body.String())
	}
	delegator := decodeBody[agentTokenResponse](t, minted)
	child := agentRequest(t, handler, http.MethodPost, agentTokensPath,
		map[string]any{"name": "delegated agent", "scopes": []string{model.ScopeForceStart}}, delegator.Token)
	if child.Code != http.StatusCreated {
		t.Fatalf("explicit holder delegates: %d %s", child.Code, child.Body.String())
	}
	delegated := decodeBody[agentTokenResponse](t, child)
	defaultChild := agentRequest(t, handler, http.MethodPost, agentTokensPath,
		map[string]any{"name": "default child of holder"}, delegator.Token)
	if defaultChild.Code != http.StatusCreated {
		t.Fatalf("default child: %d %s", defaultChild.Code, defaultChild.Body.String())
	}
	if scopes := decodeBody[agentTokenResponse](t, defaultChild).Scopes; slices.Contains(scopes, model.ScopeForceStart) {
		t.Errorf("a default child inherited force-start: %v", scopes)
	}

	for _, path := range []string{agentTokensPath, "/api/v2/me/agent-tokens"} {
		read := dispatchRequest(t, handler, http.MethodPost, path,
			map[string]any{"name": "invalid reader", "scopes": []string{model.ScopeRead, model.ScopeForceStart}}, forceStartOwner)
		requireRefused(t, read, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
	}
	readerResponse := dispatchRequest(t, handler, http.MethodPost, agentTokensPath,
		map[string]any{"name": "reader", "scopes": []string{model.ScopeRead}}, forceStartOwner)
	reader := decodeBody[agentTokenResponse](t, readerResponse)
	if _, err := database.Pool.Exec(ctx, `insert into explicit_scope_grants (token_id, scope, granted_by) values ($1, 'force-start', $2)`, reader.ID, forceStartOwner); err == nil {
		t.Fatal("a read-only token acquired a grant through the store")
	}
	changeReader := dispatchRequest(t, handler, http.MethodPatch, agentTokensPath+"/"+reader.ID,
		map[string]any{"scopes": []string{model.ScopeForceStart}}, forceStartOwner)
	requireRefused(t, changeReader, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())

	for _, version := range []string{"/api/v1", "/api/v2"} {
		id := personalTokenID(t, database, personalTokenOwnedBy(t, database, forceStartOwner, model.ScopePerson))
		path := version + "/me/agent-tokens/" + id
		added := agentRequest(t, handler, http.MethodPatch, path,
			map[string]any{"scopes": withGrant}, delegator.Token)
		if added.Code != http.StatusOK {
			t.Fatalf("add token grant on %s: %d %s", path, added.Code, added.Body.String())
		}
		if scopes := decodeBody[agentTokenRow](t, added).Scopes; !slices.Equal(scopes, withGrant) {
			t.Errorf("added grant answer scopes = %v", scopes)
		}
		var stored []string
		var giver string
		if err := database.Pool.QueryRow(ctx, `select scopes, (select granted_by from explicit_scope_grants where token_id = agent_tokens.id) from agent_tokens where id = $1`, id).Scan(&stored, &giver); err != nil || slices.Contains(stored, model.ScopeForceStart) || giver != forceStartOwner {
			t.Fatalf("grant storage: scopes=%v giver=%q err=%v", stored, giver, err)
		}
		removed := dispatchRequest(t, handler, http.MethodPatch, path,
			map[string]any{"scopes": []string{model.ScopePerson}}, forceStartOwner)
		if removed.Code != http.StatusOK {
			t.Fatalf("remove grant on %s: %d %s", path, removed.Code, removed.Body.String())
		}
		var grants int
		if err := database.Pool.QueryRow(ctx, `select count(*) from explicit_scope_grants where token_id = $1`, id).Scan(&grants); err != nil || grants != 0 {
			t.Errorf("removed grant still exists: count=%d err=%v", grants, err)
		}
	}

	consented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/credential-requests/"+strings.Repeat("a", 64)+"/approve",
		map[string]any{"code": "ABCD-1234", "scopes": []string{model.ScopeForceStart}}, forceStartOwner)
	if consented.Code != http.StatusOK {
		t.Fatalf("holder consents: %d %s", consented.Code, consented.Body.String())
	}
	if relays := relay.relaysSince(0); len(relays) != 1 || !strings.Contains(relay.lastBody, `"force-start"`) {
		t.Errorf("holder's consent was not relayed: %+v body=%s", relays, relay.lastBody)
	}

	revoked := dispatchRequest(t, handler, http.MethodDelete, agentTokensPath+"/"+delegated.ID, nil, forceStartOwner)
	if revoked.Code != http.StatusNoContent {
		t.Fatalf("revoke granted token: %d %s", revoked.Code, revoked.Body.String())
	}
	var grants int
	if err := database.Pool.QueryRow(ctx, `select count(*) from explicit_scope_grants where token_id = $1`, delegated.ID).Scan(&grants); err != nil || grants != 0 {
		t.Errorf("revoked token retains grants: %d %v", grants, err)
	}
	if _, err := served.personalTokenActor(ctx, delegated.Token); err == nil {
		t.Error("revoked granted token still resolves")
	}
	if _, err := database.Pool.Exec(ctx, `delete from agent_tokens where id = $1`, delegator.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from explicit_scope_grants where token_id = $1`, delegator.ID).Scan(&grants); err != nil || grants != 0 {
		t.Errorf("deleted token retains grants: %d %v", grants, err)
	}
}
