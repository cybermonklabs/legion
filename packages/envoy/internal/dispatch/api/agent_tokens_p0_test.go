// agent_tokens_p0_test.go holds the personal tokens to G2 of dispatch://INFRA-5637: a personal
// token holds p0 (model.ScopeP0) only where its maker gave it, at the mint or at a later change of
// its scopes, and only a credential that holds p0 gives it. A mint that names no scopes gives every
// scope its maker holds but p0 and issue-create. read and p0 never share a token. The tests need
// DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// agentTokensPath is the route that lists and mints the caller's personal tokens; a token's own
// path, which changes its scopes, is agentTokensPath, a slash and its id.
const agentTokensPath = "/api/v1/me/agent-tokens"

// personalTokenID is the id of the personal token whose plaintext is token, which
// personalTokenHolding wrote straight to agent_tokens.
func personalTokenID(t *testing.T, database *store.Store, token string) string {
	t.Helper()
	hash := sha256.Sum256([]byte(token))
	var id string
	if err := database.Pool.QueryRow(context.Background(), `select id::text from agent_tokens where token_hash = $1`, hash[:]).Scan(&id); err != nil {
		t.Fatalf("read the id of a personal token: %v", err)
	}
	return id
}

// decodeTokenAnswer decodes the answer of a personal-token route. A mint's answer holds the
// token's plaintext, so a failure never prints the body or the decoder's error.
func decodeTokenAnswer[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatal("personal-token API response is not valid JSON for the expected type")
	}
	return value
}

// listedTokenScopes is alice's tokens as GET /api/v1/me/agent-tokens lists them to her browser: the
// scopes each one holds, by its id.
func listedTokenScopes(t *testing.T, handler http.Handler) map[string][]string {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, agentTokensPath, nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list alice's tokens: status %d, want %d", listed.Code, http.StatusOK)
	}
	scopes := map[string][]string{}
	for _, token := range decodeTokenAnswer[[]agentTokenRow](t, listed) {
		scopes[token.ID] = token.Scopes
	}
	return scopes
}

// requireTokensUnchanged fails unless alice's tokens are listed as before, each holding the scopes
// it held, and no token holds a scope it did not hold before.
func requireTokensUnchanged(t *testing.T, handler http.Handler, before map[string][]string) {
	t.Helper()
	after := listedTokenScopes(t, handler)
	if !maps.EqualFunc(after, before, slices.Equal) {
		t.Errorf("alice's tokens after the refused calls: %v, want them as they were: %v", after, before)
	}
	for id, scopes := range after {
		for _, scope := range scopes {
			if !slices.Contains(before[id], scope) {
				t.Errorf("token %s holds %q after the refused calls, and held %q before: a refused call gave it %s", id, scopes, before[id], scope)
			}
		}
	}
}

// tokenSender sends one request from one credential of alice's.
type tokenSender func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder

// browserSender is alice at a browser, and bearerSender a personal token of hers.
func browserSender(handler http.Handler) tokenSender {
	return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, method, path, body, "alice")
	}
}

func bearerSender(handler http.Handler, token string) tokenSender {
	return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		return agentRequest(t, handler, method, path, body, token)
	}
}

func TestSettingsScopeMustBeExplicitAndCannotBeReadOnly(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodPost, agentTokensPath, nil)
	answer := httptest.NewRecorder()
	explicit := []string{"settings"}
	if scopes, ok := tokenScopes(answer, request, &explicit, personCredential, false); !ok || !slices.Equal(scopes, explicit) {
		t.Fatalf("explicit settings: %q, accepted=%t, response=%s", scopes, ok, answer.Body.String())
	}
	for _, credential := range []*model.Credential{
		personCredential,
		{Scopes: []string{"person", "p0", "settings"}},
	} {
		answer := httptest.NewRecorder()
		scopes, ok := tokenScopes(answer, request, nil, credential, false)
		if !ok || slices.Contains(scopes, "settings") || slices.Contains(scopes, "p0") {
			t.Fatalf("implicit scopes=%q accepted=%t, want neither settings nor p0", scopes, ok)
		}
	}
	readOnly := []string{"read", "settings"}
	answer = httptest.NewRecorder()
	if scopes, ok := tokenScopes(answer, request, &readOnly, personCredential, false); ok || answer.Code != http.StatusBadRequest {
		t.Fatalf("read with settings: %q accepted=%t status=%d", scopes, ok, answer.Code)
	}
}

// TestAMintGivesP0OnlyWhereItsMakerNamesIt: a browser's mint that names no scopes holds person and
// approve, and no p0; one naming person, approve and p0 holds the three; one naming p0 alone holds
// p0 alone. A token holding person, approve and p0 that mints naming no scopes gives person and
// approve, and naming person and p0 gives those two. GET /api/v1/me/agent-tokens lists each token
// with the scopes it holds, p0 among them where it is held.
func TestAMintGivesP0OnlyWhereItsMakerNamesIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	holder := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	browser, holding := browserSender(handler), bearerSender(handler, holder)
	for _, mint := range []struct {
		name   string
		by     tokenSender
		scopes []string
		want   []string
	}{
		{"a browser's mint naming no scopes", browser, nil, []string{model.ScopePerson, model.ScopeApprove}},
		{"a browser's mint naming person, approve and p0", browser,
			[]string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}, []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}},
		{"a browser's mint naming p0 alone", browser, []string{model.ScopeP0}, []string{model.ScopeP0}},
		{"a mint naming no scopes by a token holding person, approve and p0", holding, nil, []string{model.ScopePerson, model.ScopeApprove}},
		{"a mint naming person and p0 by a token holding person, approve and p0", holding,
			[]string{model.ScopePerson, model.ScopeP0}, []string{model.ScopePerson, model.ScopeP0}},
	} {
		t.Run(mint.name, func(t *testing.T) {
			body := map[string]any{"name": mint.name}
			if mint.scopes != nil {
				body["scopes"] = mint.scopes
			}
			response := mint.by(t, http.MethodPost, agentTokensPath, body)
			if response.Code != http.StatusCreated {
				t.Fatalf("status=%d, want 201", response.Code)
			}
			minted := decodeTokenAnswer[agentTokenResponse](t, response)
			if !slices.Equal(minted.Scopes, mint.want) {
				t.Errorf("the minted token holds %q, want %q", minted.Scopes, mint.want)
			}
			if listed := listedTokenScopes(t, handler)[minted.ID]; !slices.Equal(listed, mint.want) {
				t.Errorf("the token list shows the minted token %s holding %q, want %q", minted.ID, listed, mint.want)
			}
		})
	}
	want := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}
	if listed := listedTokenScopes(t, handler)[personalTokenID(t, database, holder)]; !slices.Equal(listed, want) {
		t.Errorf("the token list shows the token that minted holding %q, want %q", listed, want)
	}
}

// TestACredentialWithoutP0CannotGiveIt: a token holding person and approve, which may mint and
// change its person's tokens, is refused 403 OAUTH_SCOPE_REQUIRED, with the challenge naming p0,
// each time it names p0: a mint, a change of its own scopes, a change of another token, and a
// change of a token that holds p0 already to a set that names p0. After them alice's tokens are
// listed as before, and no token holds p0 that did not.
func TestACredentialWithoutP0CannotGiveIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	without := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	other := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	holding := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	withP0 := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}
	before := listedTokenScopes(t, handler)
	send := bearerSender(handler, without)
	for _, attempt := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"its mint naming p0", http.MethodPost, agentTokensPath, map[string]any{"name": "a token with p0", "scopes": withP0}},
		{"its change of its own scopes adding p0", http.MethodPatch, agentTokensPath + "/" + personalTokenID(t, database, without), map[string]any{"scopes": withP0}},
		{"its change of another token adding p0", http.MethodPatch, agentTokensPath + "/" + personalTokenID(t, database, other), map[string]any{"scopes": withP0}},
		{"its change of a token that holds p0 already to a set that names p0", http.MethodPatch, agentTokensPath + "/" + personalTokenID(t, database, holding), map[string]any{"scopes": withP0}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			requireP0Refusal(t, send(t, attempt.method, attempt.path, attempt.body))
		})
	}
	requireTokensUnchanged(t, handler, before)
}

// TestAChangeOfScopesGivesP0FromACredentialThatHoldsIt: a browser's change of a token holding
// person and approve to a set that adds p0 is taken, and so is the same change of another such
// token by a token holding person, approve and p0. Each answers 200 with the token holding p0, and
// the token list shows p0 on the changed token.
func TestAChangeOfScopesGivesP0FromACredentialThatHoldsIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	holder := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	want := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}
	for _, change := range []struct {
		name string
		by   tokenSender
	}{
		{"a browser's change", browserSender(handler)},
		{"a change by a token holding person, approve and p0", bearerSender(handler, holder)},
	} {
		t.Run(change.name, func(t *testing.T) {
			id := personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove))
			response := change.by(t, http.MethodPatch, agentTokensPath+"/"+id, map[string]any{"scopes": want})
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200", response.Code)
			}
			if changed := decodeTokenAnswer[agentTokenRow](t, response); !slices.Equal(changed.Scopes, want) {
				t.Errorf("the changed token holds %q, want %q", changed.Scopes, want)
			}
			if listed := listedTokenScopes(t, handler)[id]; !slices.Equal(listed, want) {
				t.Errorf("the token list shows the changed token %s holding %q, want %q", id, listed, want)
			}
		})
	}
}

// TestReadAndP0NeverShareAToken: a browser's mint naming read and p0, and one naming read, person
// and p0, are 400 TOKEN_SCOPES_INPUT, and so are a change of a read-only token to person and p0 and
// a change of a token that writes to read and p0. No answer is a 500, and alice's tokens are listed
// as before.
func TestReadAndP0NeverShareAToken(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	browser := browserSender(handler)
	writer := personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove))
	minted := browser(t, http.MethodPost, agentTokensPath, map[string]any{"name": "a reader", "scopes": []string{model.ScopeRead, model.ScopePerson}})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a read-only token as a person: status=%d, want 201", minted.Code)
	}
	reader := decodeTokenAnswer[agentTokenResponse](t, minted).ID
	before := listedTokenScopes(t, handler)
	for _, attempt := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"a mint naming read and p0", http.MethodPost, agentTokensPath,
			map[string]any{"name": "read and p0", "scopes": []string{model.ScopeRead, model.ScopeP0}}},
		{"a mint naming read, person and p0", http.MethodPost, agentTokensPath,
			map[string]any{"name": "read, person and p0", "scopes": []string{model.ScopeRead, model.ScopePerson, model.ScopeP0}}},
		{"a change of a read-only token to person and p0", http.MethodPatch, agentTokensPath + "/" + reader,
			map[string]any{"scopes": []string{model.ScopePerson, model.ScopeP0}}},
		{"a change of a token that writes to read and p0", http.MethodPatch, agentTokensPath + "/" + writer,
			map[string]any{"scopes": []string{model.ScopeRead, model.ScopeP0}}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			response := browser(t, attempt.method, attempt.path, attempt.body)
			if response.Code >= http.StatusInternalServerError {
				t.Fatalf("status=%d, want 400 and never a 5xx", response.Code)
			}
			requireRefused(t, response, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
		})
	}
	requireTokensUnchanged(t, handler, before)
}
