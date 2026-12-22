package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARevokedBearerCannotMintAfterAddressReplacement(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "unreplaced"
		if replace {
			name = "revoked and replaced"
		}
		t.Run(name, func(t *testing.T) {
			r := newCredentialsRig(t, earlierAccountRigOptions())
			a := r.signIn(rigAda)
			r.mintPersonalToken(a)
			const tokens = "/api/v1/me/agent-tokens"
			var listed []struct{ ID string }
			if got := r.cookieGet(a, tokens); got.status != 200 || json.Unmarshal([]byte(got.body), &listed) != nil || len(listed) != 1 {
				t.Fatal("fixture did not list its only token")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			body := &decisionBodyGate{reader: strings.NewReader(`{"name":"mint after replacement"}`), entered: entered, release: release}
			req := httptest.NewRequest(http.MethodPost, rigOrigin+tokens, body).WithContext(testwait.Context(t))
			req.Header.Set("Authorization", "Bearer "+a.dsp)
			req.Header.Set("Content-Type", "application/json")
			result := make(chan credentialAnswer, 1)
			go func() { result <- r.serve(req) }()
			testwait.Receive(t, "mint to read its body after bearer admission", entered)
			if replace {
				if got := r.cookieSend(a, http.MethodDelete, tokens+"/"+listed[0].ID, ""); got.status != 204 {
					t.Fatalf("old credential revoke failed: status=%d code=%s", got.status, got.code)
				}
				b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
				r.signInAs(b, b.subject)
				if row := anotherAccountMembership(t, r, a.email); row.Held || row.Subject != b.subject {
					t.Fatalf("replacement must leave no hold and set B as current: held=%t subject=%s", row.Held, row.Subject)
				}
				if got := r.personalTokenGet(a, "/api/v1/whoami"); got.status != 401 || got.code != "TOKEN_REVOKED" {
					t.Fatalf("new use of prior bearer was not refused: status=%d code=%s", got.status, got.code)
				}
			}
			unblock.Do(func() { close(release) })
			got := testwait.Receive(t, "mint response", result)
			if !replace {
				if got.status != 201 {
					t.Fatalf("unreplaced control did not mint: status=%d code=%s", got.status, got.code)
				}
				return
			}
			if got.status == 201 {
				var minted struct{ Token string }
				if json.Unmarshal([]byte(got.body), &minted) != nil || minted.Token == "" {
					t.Fatal("mint returned 201 without a credential")
				}
				newBearer := &rigPerson{email: a.email, dsp: minted.Token}
				read := r.personalTokenGet(newBearer, "/api/v1/whoami")
				t.Fatalf("paused request used the revoked earlier bearer to mint after replacement: mint=201 new bearer=%d", read.status)
			}
			if got.status != 401 || got.code != "TOKEN_REVOKED" {
				t.Fatalf("paused revoked bearer mint returned status=%d code=%s, want 401 TOKEN_REVOKED", got.status, got.code)
			}
		})
	}
}
