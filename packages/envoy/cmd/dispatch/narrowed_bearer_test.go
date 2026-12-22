package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACredentialWriteRechecksEveryRequiredScope(t *testing.T) {
	t.Parallel()
	for _, narrow := range []bool{false, true} {
		name := "unchanged"
		if narrow {
			name = "approve_removed"
		}
		t.Run(name, func(t *testing.T) {
			r := newCredentialsRig(t, earlierAccountRigOptions())
			a := r.signIn(rigAda)
			r.mintPersonalToken(a)
			const tokens = "/api/v1/me/agent-tokens"
			const mintBody = `{"name":"narrowed presenter","scopes":["person"]}`
			var listed []struct{ ID string }
			if got := r.cookieGet(a, tokens); got.status != 200 || json.Unmarshal([]byte(got.body), &listed) != nil || len(listed) != 1 {
				t.Fatal("fixture did not list its only token")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			body := &decisionBodyGate{reader: strings.NewReader(mintBody), entered: entered, release: release}
			req := httptest.NewRequest(http.MethodPost, rigOrigin+tokens, body).WithContext(testwait.Context(t))
			req.Header.Set("Authorization", "Bearer "+a.dsp)
			req.Header.Set("Content-Type", "application/json")
			result := make(chan credentialAnswer, 1)
			go func() { result <- r.serve(req) }()
			testwait.Receive(t, "mint to read its body after bearer admission", entered)
			if narrow {
				got := r.cookieSend(a, http.MethodPatch, tokens+"/"+listed[0].ID, `{"scopes":["person"]}`)
				if got.status != 200 {
					t.Fatalf("scope reduction failed: status=%d code=%s", got.status, got.code)
				}
				fresh := httptest.NewRequest(http.MethodPost, rigOrigin+tokens, strings.NewReader(mintBody))
				fresh.Header.Set("Authorization", "Bearer "+a.dsp)
				fresh.Header.Set("Content-Type", "application/json")
				if got := r.serve(fresh); got.status != 403 || got.code != "OAUTH_SCOPE_REQUIRED" {
					t.Fatalf("fresh use not refused: status=%d code=%s", got.status, got.code)
				}
			}
			unblock.Do(func() { close(release) })
			got := testwait.Receive(t, "mint response", result)
			if !narrow {
				if got.status != 201 {
					t.Fatalf("unchanged control did not mint: status=%d code=%s", got.status, got.code)
				}
				return
			}
			if got.status != 403 || got.code != "OAUTH_SCOPE_REQUIRED" {
				t.Fatalf("paused mint after removing required approve scope returned status=%d code=%s, want 403 OAUTH_SCOPE_REQUIRED", got.status, got.code)
			}
		})
	}
}

func TestACredentialRelayRechecksEveryRequiredScope(t *testing.T) {
	t.Parallel()
	for _, narrow := range []bool{false, true} {
		t.Run(fmt.Sprintf("person_removed=%t", narrow), func(t *testing.T) {
			r := newCredentialsRig(t, earlierAccountRigOptions())
			a := r.signIn(rigAda)
			r.mintPersonalToken(a)
			const tokens = "/api/v1/me/agent-tokens"
			var listed []struct{ ID string }
			if got := r.cookieGet(a, tokens); got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &listed) != nil || len(listed) != 1 {
				t.Fatal("fixture did not list its only token")
			}
			login := r.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "narrowed-approver")
			id := pendingEarlierAccountRequest(t, r, a, login.UserCode, false)
			relayPath := "/v1/credential-requests/" + id + "/approve"
			payload := fmt.Sprintf(`{"code":%q}`, login.UserCode)
			request := func(body *decisionBodyGate) *http.Request {
				req := httptest.NewRequest(http.MethodPost, rigOrigin+"/api"+relayPath, body).WithContext(testwait.Context(t))
				req.Header.Set("Authorization", "Bearer "+a.dsp)
				req.Header.Set("Content-Type", "application/json")
				return req
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			result := make(chan credentialAnswer, 1)
			go func() {
				result <- r.serve(request(&decisionBodyGate{reader: strings.NewReader(payload), entered: entered, release: release}))
			}()
			testwait.Receive(t, "relay to read its body after bearer admission", entered)
			if narrow {
				// This test owns its database clone. Relax only its storage check
				// to exercise the guard if a stored token loses person but still
				// holds approve, which the public editor and schema both reject.
				if _, err := r.people.pool.Exec(testwait.Context(t), `alter table agent_tokens drop constraint agent_tokens_scopes_check`); err != nil {
					t.Fatal(err)
				}
				tag, err := r.people.pool.Exec(testwait.Context(t), `update agent_tokens set scopes = '{approve}' where id = $1`, listed[0].ID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove person scope: changed %d rows, error %v", tag.RowsAffected(), err)
				}
				open := make(chan struct{})
				close(open)
				fresh := request(&decisionBodyGate{reader: strings.NewReader(payload), entered: make(chan struct{}), release: open})
				if got := r.serve(fresh); got.status != http.StatusForbidden || got.code != "OAUTH_SCOPE_REQUIRED" {
					t.Fatalf("fresh relay after narrowing: %s, want 403 OAUTH_SCOPE_REQUIRED", got)
				}
			}
			unblock.Do(func() { close(release) })
			got := testwait.Receive(t, "paused relay", result)
			if !narrow {
				if got.status != http.StatusOK {
					t.Fatalf("unchanged control did not relay: %s", got)
				}
				return
			}
			if got.status != http.StatusForbidden || got.code != "OAUTH_SCOPE_REQUIRED" {
				t.Fatalf("paused relay after removing required person scope returned status=%d code=%s, want 403 OAUTH_SCOPE_REQUIRED", got.status, got.code)
			}
			for _, ask := range r.brokerFront.asks() {
				if ask.method == http.MethodPost && ask.path == relayPath {
					t.Fatal("the narrowed personal token's decision reached the broker")
				}
			}
		})
	}
}

func TestV2CredentialDecisionRechecksTheScopesOfItsState(t *testing.T) {
	t.Parallel()
	for _, narrow := range []bool{false, true} {
		t.Run(fmt.Sprintf("approve_removed=%t", narrow), func(t *testing.T) {
			r := newCredentialsRig(t, earlierAccountRigOptions())
			a := r.signIn(rigAda)
			r.mintPersonalToken(a)
			const tokens = "/api/v1/me/agent-tokens"
			var listed []struct{ ID string }
			if got := r.cookieGet(a, tokens); got.status != http.StatusOK ||
				json.Unmarshal([]byte(got.body), &listed) != nil || len(listed) != 1 {
				t.Fatalf("list the presenting token: %s", got)
			}
			login := r.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "narrowed-v2-approver")
			id := pendingEarlierAccountRequest(t, r, a, login.UserCode, false)
			path := "/api/v2/credential-requests/" + id + "/state"
			payload := fmt.Sprintf(`{"state":"approved","code":%q}`, login.UserCode)
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, rigOrigin+path, strings.NewReader(payload)).WithContext(testwait.Context(t))
				req.Header.Set("Authorization", "Bearer "+a.dsp)
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				r.handler.ServeHTTP(w, req)
				return w
			}

			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			var first atomic.Bool
			hook := func(req *http.Request) {
				if req.URL.Path == "/v1/machine-logins/lookup" && first.CompareAndSwap(false, true) {
					close(entered)
					select {
					case <-release:
					case <-req.Context().Done():
					}
				}
			}
			r.brokerFront.lookupHook.Store(&hook)
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() { result <- send() }()
			testwait.Receive(t, "the decision's broker lookup after its early credential check", entered)
			const challenge = `Bearer error="insufficient_scope", scope="approve"`
			if narrow {
				// Keep person, the route's unconditional scope. Only the
				// authority rule for state=approved still requires approve.
				if got := r.cookieSend(a, http.MethodPatch, tokens+"/"+listed[0].ID, `{"scopes":["person"]}`); got.status != http.StatusOK {
					t.Fatalf("remove approve from the presenting token: %s", got)
				}
				fresh := send()
				if got := answerOf(fresh.Code, fresh.Body.Bytes()); got.status != http.StatusForbidden ||
					got.code != "OAUTH_SCOPE_REQUIRED" || fresh.Header().Get("WWW-Authenticate") != challenge {
					t.Fatalf("fresh v2 decision after narrowing: %s; challenge=%q", got, fresh.Header().Get("WWW-Authenticate"))
				}
			}
			unblock.Do(func() { close(release) })
			w := testwait.Receive(t, "the paused v2 credential decision", result)
			got := answerOf(w.Code, w.Body.Bytes())
			relayed := false
			for _, ask := range r.brokerFront.asks() {
				if ask.method == http.MethodPost && ask.path == "/v1/credential-requests/"+id+"/approve" {
					relayed = true
				}
			}
			if !narrow {
				if got.status != http.StatusOK || !relayed {
					t.Fatalf("unchanged v2 decision did not approve: %s; relayed=%t", got, relayed)
				}
				return
			}
			if got.status != http.StatusForbidden || got.code != "OAUTH_SCOPE_REQUIRED" ||
				w.Header().Get("WWW-Authenticate") != challenge || relayed {
				t.Fatalf("paused v2 decision after removing approve: %s; challenge=%q; relayed=%t; want 403 OAUTH_SCOPE_REQUIRED for approve, no relay",
					got, w.Header().Get("WWW-Authenticate"), relayed)
			}
		})
	}
}
