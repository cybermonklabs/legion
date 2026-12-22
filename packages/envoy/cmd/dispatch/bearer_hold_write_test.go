package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStandingHoldThatCommitsDuringABearerMint(t *testing.T) {
	for _, hold := range []bool{false, true} {
		name := "not held"
		if hold {
			name = "Google refusal holds the owner"
		}
		t.Run(name, func(t *testing.T) {
			r := newCredentialsRig(t, earlierAccountRigOptions())
			a := r.signIn(rigAda)
			r.mintPersonalToken(a)
			before := r.personalTokenGet(a, "/api/v1/whoami")
			if before.status != 200 {
				t.Fatalf("bearer not initially accepted: %s", before)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			body := &decisionBodyGate{reader: strings.NewReader(`{"name":"mint after standing changes"}`), entered: entered, release: release}
			req := httptest.NewRequest(http.MethodPost, rigOrigin+"/api/v1/me/agent-tokens", body).WithContext(testwait.Context(t))
			req.Header.Set("Authorization", "Bearer "+a.dsp)
			req.Header.Set("Content-Type", "application/json")
			result := make(chan credentialAnswer, 1)
			go func() { result <- r.serve(req) }()
			testwait.Receive(t, "mint to read its body after bearer admission", entered)
			if hold {
				r.google.RefuseRefreshOf(a.email)
				setConfirmationAge(t, r.people.pool, a.email, 2*time.Hour)
				if got := r.cookieGet(a, "/api/v1/whoami"); got.status != 401 {
					t.Fatalf("Google refusal did not end the browser: %s", got)
				}
				row := anotherAccountMembership(t, r, a.email)
				if !row.Held || row.HeldEarlierSub != "" {
					t.Fatalf("expected a recorded ordinary hold: held=%t earlier=%q", row.Held, row.HeldEarlierSub)
				}
				if got := r.personalTokenGet(a, "/api/v1/whoami"); got.status != 401 || got.code != "MEMBERSHIP_HELD" {
					t.Fatalf("new request did not see the hold: %s", got)
				}
			}
			unblock.Do(func() { close(release) })
			got := testwait.Receive(t, "mint response", result)
			if !hold {
				if got.status != 201 {
					t.Fatalf("unheld control did not mint: status=%d code=%s", got.status, got.code)
				}
				return
			}
			if got.status != 401 || got.code != "MEMBERSHIP_HELD" {
				t.Fatalf("paused bearer mint after recorded hold returned status=%d code=%s, want 401 MEMBERSHIP_HELD", got.status, got.code)
			}
		})
	}
}
