package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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
			form := r.machineSignInForm(a)
			form.Set(oauthwire.FormApprove, "true")
			open, got := r.tokenRequest(key, form)
			if got.status != http.StatusOK || open.ApproveRequest.Code == "" {
				t.Fatalf("open box approve request: %s", got)
			}
			code := open.ApproveRequest.Code
			id := pendingEarlierAccountRequest(t, r, a, code, false)
			if got := r.cookieSend(a, http.MethodPost, "/api/v1/credential-requests/"+id+"/approve",
				fmt.Sprintf(`{"code":%q,"scopes":["approve"]}`, code)); got.status != http.StatusOK {
				t.Fatalf("confirm the box's approval permission: %s", got)
			}
			form.Del(oauthwire.FormApprove)
			token, got := r.tokenRequest(key, form)
			if got.status != http.StatusOK || token.AccessToken == "" {
				t.Fatalf("trade for the confirmed box's token: %s", got)
			}
			ctx := testwait.Context(t)

			path, body, relayedPath := "/api/v1/me/agent-tokens", `{"name":"past the action deadline"}`, ""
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
			sign.Header.Set("Authorization", "DPoP "+token.AccessToken)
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
