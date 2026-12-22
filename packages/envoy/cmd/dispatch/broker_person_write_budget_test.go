package main

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBrokerAuthenticatedPersonWritesTimeOutBeforeActing(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"mint", "relay"} {
		t.Run(action, func(t *testing.T) {
			r := newApprovalCredentialsRig(t)
			a := r.signIn(rigAda)
			key := ciphertest.NewSigningKey(t)
			var token string
			if action == "mint" {
				token = consentedPersonTokenForBudget(t, r, a, key)
			} else {
				form := r.machineSignInForm(a)
				form.Set("requested_token_type", oauthwire.TokenTypeProxyPlaceholder)
				grant, got := r.tokenRequest(key, form)
				if got.status != http.StatusOK || grant.GrantID == "" {
					t.Fatalf("open a broker approve grant: %s", got)
				}
				thumbprint, err := proof.Thumbprint(&key.PublicKey)
				if err != nil {
					t.Fatal(err)
				}
				token = r.broker.MintApproveGrantForTest(t, grant.GrantID, thumbprint)
			}
			ctx := testwait.Context(t)

			path, body, relayedPath := "/api/v1/me/agent-tokens", `{"name":"past the action deadline","scopes":["person"]}`, ""
			if action == "relay" {
				login := r.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "bounded-relay")
				id := pendingEarlierAccountRequest(t, r, a, login.UserCode, false)
				relayedPath = "/v1/credential-requests/" + id + "/approve"
				path, body = "/api"+relayedPath, fmt.Sprintf(`{"code":%q}`, login.UserCode)
			}
			capture := &proofCapture{}
			sign, err := http.NewRequestWithContext(ctx, http.MethodPost, rigOrigin+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			sign.Header.Set("Authorization", "DPoP "+token)
			resp, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, capture)}).Do(sign)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			req := httptest.NewRequest(http.MethodPost, rigOrigin+path, strings.NewReader(body)).WithContext(ctx)
			req.Header = capture.last.Header.Clone()
			req.Header.Set("Content-Type", "application/json")

			lock, err := r.people.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(ctx)
			if _, err := lock.Exec(ctx, `select 1 from people where email = $1 for update`, a.email); err != nil {
				t.Fatal(err)
			}
			result := make(chan credentialAnswer, 1)
			go func() { result <- r.serve(req) }()
			_, early, answered := earlierAccountLockWait(t, r.people.pool, lock.Conn().PgConn().PID(), "select %from people where email = $1 for share", result)
			if answered {
				t.Fatalf("the broker-authenticated %s did not wait on the people lock: %s", action, early)
			}
			select {
			case got := <-result:
				if got.status != http.StatusInternalServerError || got.code != "INTERNAL" {
					t.Fatalf("broker-authenticated %s past the deadline: %s, want 500 INTERNAL", action, got)
				}
			case <-time.After(6 * time.Second):
				if err := lock.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				got := testwait.Receive(t, "the action after releasing the lock past the deadline", result)
				if action == "mint" {
					var count int
					if err := r.people.pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1`, a.email).Scan(&count); err != nil {
						t.Fatal(err)
					}
					t.Fatalf("broker-authenticated mint outlived its budget and returned %d after unlock, local tokens=%d", got.status, count)
				}
				t.Fatalf("broker-authenticated %s outlived its budget and returned %d after unlock", action, got.status)
			}
			if err := lock.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := r.people.pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1`, a.email).Scan(&count); err != nil || count != 0 {
				t.Fatalf("after the expired %s, local tokens=%d, err=%v", action, count, err)
			}
			for _, ask := range r.brokerFront.asks() {
				if ask.method == http.MethodPost && ask.path == relayedPath {
					t.Fatal("the expired approval reached the broker")
				}
			}
		})
	}
}

func consentedPersonTokenForBudget(t *testing.T, r *credentialsRig, person *rigPerson, key *ecdsa.PrivateKey) string {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	object, err := record.Sign(key, r.broker.URL, []record.AuthorizationDetail{{
		Type: "launcher_credential", Identifier: "bounded-writer", Actions: []string{oauthwire.ScopePerson},
	}}, "Dispatch sign-in", person.email, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	config := &oauth2.Config{ClientID: oauthwire.ClientID, Scopes: []string{oauthwire.ScopeDispatch},
		Endpoint: oauth2.Endpoint{DeviceAuthURL: r.broker.URL + "/v1/oauth/device_authorization", TokenURL: r.broker.URL + "/v1/oauth/token", AuthStyle: oauth2.AuthStyleInParams}}
	ctx := context.WithValue(testwait.Context(t), oauth2.HTTPClient, &http.Client{Transport: cipherclient.NewDPoPTransport(key, r.transport), Timeout: 10 * time.Second})
	grant, err := config.DeviceAuth(ctx, oauth2.SetAuthURLParam("request", object), oauth2.SetAuthURLParam("dpop_jkt", thumbprint))
	if err != nil {
		t.Fatal(err)
	}
	id := pendingEarlierAccountRequest(t, r, person, grant.UserCode, true)
	if got := r.cookieSend(person, http.MethodPost, "/api/v1/credential-requests/"+id+"/approve",
		fmt.Sprintf(`{"code":%q,"scopes":["person"]}`, grant.UserCode)); got.status != http.StatusOK {
		t.Fatalf("approve consent for the broker token: %s", got)
	}
	token, err := ciphertest.RedeemDeviceCode(ctx, config, grant)
	if err != nil {
		t.Fatal(err)
	}
	minted, got := r.tokenRequest(key, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {token.AccessToken}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
		oauthwire.FormSession: {"deadline-person"},
	})
	if got.status != http.StatusOK || minted.AccessToken == "" {
		t.Fatalf("trade the consented sign-in for a session token: %s", got)
	}
	return minted.AccessToken
}

func newApprovalCredentialsRig(t *testing.T) *credentialsRig {
	t.Helper()
	options := earlierAccountRigOptions(ciphertest.WithPersonSignInApproval(&oauth.ApproveSettings{
		EntryDigest: strings.Repeat("ab", 32), ProxyURL: "http://proxy.test:3128",
		ProxyRoots: func() string { return "-----BEGIN CERTIFICATE-----\ntest\n-----END CERTIFICATE-----\n" },
		Host:       "dispatch.test",
	}))
	options.machineSignIn = true
	return newCredentialsRig(t, options)
}
