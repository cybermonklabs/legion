// introspect_test.go drives POST /v1/oauth/introspect against the real broker (ciphertest's rig,
// which runs the OAuth provider): a token the broker just issued reads back live, with what the
// broker knows about it, a string it never issued and a token it revoked read back as simply not
// live, and a token it cannot read for a storage outage is refused 503 rather than answered.
package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

// wireIntrospection is the canonical answer, including optional validity metadata.
type wireIntrospection = oauthwire.Introspection

// introspect posts token to the introspection route as the listed caller does, answering the
// status and the decoded body.
func introspect(t *testing.T, rig *ciphertest.Rig, token, bearer string) (int, wireIntrospection) {
	t.Helper()
	form := url.Values{"token": {token}}
	request, err := http.NewRequest(http.MethodPost, rig.URL+"/v1/oauth/introspect", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	sent := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /v1/oauth/introspect: %v", err)
	}
	defer response.Body.Close()
	var answer wireIntrospection
	if response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Fatalf("decode introspection: %v", err)
		}
		ciphertest.RequireValidFor(t, answer, sent, time.Now())
	}
	return response.StatusCode, answer
}

// TestIntrospectionAnswersALiveTokenAndAnUnknownOne drives a whole machine login over the device
// grant, introspects the access token it was issued — which must read back live, bound to the
// machine's own key and naming the OAuth client — and then introspects a string the broker never
// issued, which must read back as not live and disclose nothing else.
func TestIntrospectionAnswersALiveTokenAndAnUnknownOne(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	_, tok, _ := approvedLogin(t, rig)

	status, answer := introspect(t, rig, tok.AccessToken, rig.UIToken)
	if status != http.StatusOK || !answer.Active {
		t.Fatalf("introspecting a live token = %d %+v, want 200 and active", status, answer)
	}
	if answer.ClientID == "" || answer.Thumbprint == "" || answer.ExpiresAt == 0 {
		t.Fatalf("a live token's answer = %+v, want its client, its key thumbprint and its expiry", answer)
	}

	status, answer = introspect(t, rig, "not-a-token-the-broker-ever-issued", rig.UIToken)
	if status != http.StatusOK || answer.Active {
		t.Fatalf("introspecting an unknown token = %d %+v, want 200 and not active", status, answer)
	}
	if !reflect.DeepEqual(answer, wireIntrospection{}) {
		t.Fatalf("an unknown token's answer = %+v, want nothing but active false", answer)
	}
}

// TestIntrospectionAnswersARevokedTokenAsNotLive: once a person revokes the machine, its access
// token reads back as simply not live, a 200 like an unknown token's, not as the broker's failure.
func TestIntrospectionAnswersARevokedTokenAsNotLive(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	_, tok, credentialID := approvedLogin(t, rig)
	if status, body := rig.UI(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver", map[string]any{"approver": rig.Operator}); status != http.StatusOK {
		t.Fatalf("revoke = %d: %s", status, body)
	}
	status, answer := introspect(t, rig, tok.AccessToken, rig.UIToken)
	if status != http.StatusOK || !reflect.DeepEqual(answer, wireIntrospection{}) {
		t.Fatalf("introspecting a revoked token = %d %+v, want 200 and nothing but active false", status, answer)
	}
}

// TestIntrospectionAnswersAStorageOutage503: a live token the broker cannot read back, because
// its storage is gone, is refused 503 DATABASE_UNAVAILABLE. The library wraps a failed read in a
// 401-coded error, the same it answers a revoked token with, so answering by that status would
// tell a resource server a sound token is not valid when the truth is the broker could not tell.
func TestIntrospectionAnswersAStorageOutage503(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	_, tok, _ := approvedLogin(t, rig)
	if status, answer := introspect(t, rig, tok.AccessToken, rig.UIToken); status != http.StatusOK || !answer.Active {
		t.Fatalf("introspecting a live token = %d %+v, want 200 and active", status, answer)
	}

	rig.Store.Close()
	form := url.Values{"token": {tok.AccessToken}}
	request, err := http.NewRequest(http.MethodPost, rig.URL+"/v1/oauth/introspect", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+rig.UIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /v1/oauth/introspect: %v", err)
	}
	defer response.Body.Close()
	var refusal wireError
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	if response.StatusCode != http.StatusServiceUnavailable || refusal.Code != "DATABASE_UNAVAILABLE" {
		t.Fatalf("introspecting a live token with the store closed = %d %+v, want 503 DATABASE_UNAVAILABLE, not a confident negative", response.StatusCode, refusal)
	}
}

// TestIntrospectionAnswersAMalformedStoredClaimAsSuch: a token row whose stored projects claim is
// not its string is no outage, so it is not answered 503 DATABASE_UNAVAILABLE, which would point
// an operator at the database: it is answered 500 STORED_CLAIM_MALFORMED, naming the launcher
// credential whose token it is.
func TestIntrospectionAnswersAMalformedStoredClaimAsSuch(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	_, tok, credentialID := approvedLogin(t, rig)
	tag, err := rig.Store.Pool.Exec(context.Background(), `update oauth_access_tokens
		set request = jsonb_set(request, '{session,extra,projects}', '["ACME"]') where credential_id = $1`, credentialID)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("rewrite the token's row: %v, %d rows", err, tag.RowsAffected())
	}
	form := url.Values{"token": {tok.AccessToken}}
	request, err := http.NewRequest(http.MethodPost, rig.URL+"/v1/oauth/introspect", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+rig.UIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /v1/oauth/introspect: %v", err)
	}
	defer response.Body.Close()
	var refusal wireError
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	if response.StatusCode != http.StatusInternalServerError || refusal.Code != "STORED_CLAIM_MALFORMED" || !strings.Contains(refusal.Error, credentialID) {
		t.Fatalf("introspecting a token whose stored projects claim is a list = %d %+v, want 500 STORED_CLAIM_MALFORMED naming the credential %s", response.StatusCode, refusal, credentialID)
	}
}

// TestIntrospectionTakesOnlyAListedCallersToken pins that the route is behind the same credential
// the routes Dispatch's server calls are: no bearer at all, and a sound ServiceAccount token of an
// account BROKER_API_ACCOUNTS does not name, are both refused.
func TestIntrospectionTakesOnlyAListedCallersToken(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	if status, _ := introspect(t, rig, "anything", ""); status != http.StatusUnauthorized {
		t.Fatalf("introspecting with no caller token = %d, want 401", status)
	}
	stranger := rig.MintAccountToken(t, "system:serviceaccount:example-ns:example-stranger", time.Hour)
	if status, _ := introspect(t, rig, "anything", stranger); status != http.StatusForbidden {
		t.Fatalf("introspecting as an unlisted account = %d, want 403", status)
	}
}

func TestIntrospectionKeepsTheStartOfAProvedSessionBinding(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	const session, legacy = "binding-start", "binding-start-legacy"
	scopes := []string{oauthwire.ScopePerson}
	firstMachine, firstLogin, firstCredential := approvedDispatchSignIn(t, rig, scopes, scopes)

	trade := func(phase string, machine *deviceMachine, login, name, credential string) (string, *time.Time, *time.Time) {
		t.Helper()
		result := tradeAt(t, rig.URL, cipherclient.NewDPoPTransport(machine.key, http.DefaultTransport), login, name, "", nil)
		if result.status != http.StatusOK {
			t.Fatalf("%s: token exchange status = %d, want 200", phase, result.status)
		}
		token := decode[struct {
			AccessToken string `json:"access_token"`
		}](t, result.body).AccessToken
		if token == "" {
			t.Fatalf("%s: token exchange returned no access token", phase)
		}
		status, answer := introspect(t, rig, token, rig.UIToken)
		if status != http.StatusOK {
			t.Fatalf("%s: introspection status = %d, want 200", phase, status)
		}
		requireConsented(t, phase, rig, answer, oauthwire.ScopePerson)
		if answer.Session != name || answer.SignIn != credential {
			t.Fatalf("%s: introspection named session %q and sign-in %q, want %q and %q", phase, answer.Session, answer.SignIn, name, credential)
		}

		var stored *time.Time
		if err := rig.Store.Pool.QueryRow(t.Context(), `
			select bound_at from oauth_session_bindings where session = $1`, name).Scan(&stored); err != nil {
			t.Fatalf("%s: read binding for %q: %v", phase, name, err)
		}
		return token, answer.SessionBoundAt, stored
	}
	inWindow := func(phase string, got *time.Time, from, through time.Time) {
		t.Helper()
		if got == nil || got.Before(from) || got.After(through) {
			t.Errorf("%s: session binding start = %v, want a time in [%v, %v]", phase, got, from, through)
		}
	}
	matchesStored := func(phase string, proof, stored *time.Time) {
		t.Helper()
		if proof != nil && (stored == nil || !proof.Equal(*stored)) {
			t.Errorf("%s: introspected session binding start = %v, stored = %v", phase, proof, stored)
		}
	}

	firstStarted := time.Now().Truncate(time.Microsecond)
	firstToken, first, stored := trade("first claim", firstMachine, firstLogin.AccessToken, session, firstCredential)
	firstDone := time.Now()
	inWindow("first claim", first, firstStarted, firstDone)
	matchesStored("first claim", first, stored)

	// The two successful exchanges must mint in different Unix seconds, even if
	// the implementation that substitutes mint time only records whole seconds.
	time.Sleep(time.Until(firstDone.Truncate(time.Second).Add(time.Second)))
	renewedToken, renewed, stored := trade("renewal", firstMachine, firstLogin.AccessToken, session, firstCredential)
	if renewedToken == firstToken {
		t.Fatal("renewal did not mint a different access token")
	}
	inWindow("renewal", renewed, firstStarted, firstDone)
	matchesStored("renewal", renewed, stored)
	if first != nil && renewed != nil && !renewed.Equal(*first) {
		t.Errorf("renewal: session binding start = %v, want original %v", renewed, first)
	}

	tag, err := rig.Store.Pool.Exec(t.Context(), `
		insert into oauth_session_bindings (session, principal, expires_at)
		select $1, principal, now() + interval '1 minute'
		from oauth_session_bindings where session = $2`, legacy, session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed one legacy binding: %v, %v", tag, err)
	}
	_, unknown, stored := trade("legacy renewal", firstMachine, firstLogin.AccessToken, legacy, firstCredential)
	if unknown != nil || stored != nil {
		t.Errorf("legacy renewal: introspected binding start = %v, stored = %v; want both unknown", unknown, stored)
	}

	replacement, replacementLogin, replacementCredential := approvedDispatchSignIn(t, rig, scopes, scopes)
	if replacementCredential == firstCredential {
		t.Fatal("replacement sign-in did not get a different credential")
	}
	tag, err = rig.Store.Pool.Exec(t.Context(), `
		update oauth_session_bindings set expires_at = now() - interval '1 minute'
		where session = $1 and expires_at > now()`, session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire exactly one live binding: %v, %v", tag, err)
	}
	reclaimStarted := time.Now().Truncate(time.Microsecond)
	_, reclaimed, stored := trade("reclaimed name", replacement, replacementLogin.AccessToken, session, replacementCredential)
	inWindow("reclaimed name", reclaimed, reclaimStarted, time.Now())
	matchesStored("reclaimed name", reclaimed, stored)
}
