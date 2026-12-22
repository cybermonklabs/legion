package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBrokerChecksRelayedDecisionsAfterDispatchLetsThemGo(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"machine-login", "box-approve"} {
		for _, action := range []string{"approve", "deny"} {
			for _, held := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/held=%t", resource, action, held), func(t *testing.T) {
					t.Parallel()
					r := newApprovalCredentialsRig(t)
					a := r.signIn(rigAda)
					r.mintMachineLogin(a) // Warm the broker's cache with the approver not held.
					var code string
					var scopes string
					if resource == "box-approve" {
						form := r.machineSignInForm(a)
						form.Set(oauthwire.FormApprove, "true")
						open, got := r.tokenRequest(ciphertest.NewSigningKey(t), form)
						if got.status != http.StatusOK || open.ApproveRequest.Code == "" {
							t.Fatalf("open box approve request: %s", got)
						}
						code = open.ApproveRequest.Code
						if action == "approve" {
							scopes = `,"scopes":["approve"]`
						}
					} else {
						login := r.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "receipt-race-machine")
						code = login.UserCode
					}
					id := pendingEarlierAccountRequest(t, r, a, code, false)
					path := "/v1/credential-requests/" + id + "/" + action
					entered, release := make(chan struct{}), make(chan struct{})
					var unblock sync.Once
					defer unblock.Do(func() { close(release) })
					hook := func(req *http.Request) {
						if req.Method == http.MethodPost && req.URL.Path == path {
							close(entered)
							select {
							case <-release:
							case <-req.Context().Done():
							}
						}
					}
					r.brokerFront.lookupHook.Store(&hook)
					result := make(chan credentialAnswer, 1)
					go func() {
						result <- r.cookieSend(a, http.MethodPost, "/api"+path, fmt.Sprintf(`{"code":%q%s}`, code, scopes))
					}()
					testwait.Receive(t, "the relayed decision to reach the broker front", entered)
					readBefore := len(r.dispatch.personRouteAsks())
					if held {
						r.google.RefuseRefreshOf(a.email)
						setConfirmationAge(t, r.people.pool, a.email, 2*time.Hour)
						if got := r.cookieGet(a, "/api/v1/whoami"); got.status != http.StatusUnauthorized {
							t.Fatalf("Google refusal did not end the approver's session: %s", got)
						}
						if !anotherAccountMembership(t, r, a.email).Held {
							t.Fatal("the refusal did not record a hold before the relay reached the handler")
						}
					}
					unblock.Do(func() { close(release) })
					got := testwait.Receive(t, "broker decision after release", result)
					if !held {
						if got.status != http.StatusOK {
							t.Fatalf("unheld control for %s: %s, want 200", action, got)
						}
						return
					}
					if got.status != http.StatusUnauthorized || got.code != "MEMBERSHIP_HELD" {
						t.Fatalf("relayed %s after the hold: %s, want 401 MEMBERSHIP_HELD", action, got)
					}
					if now := len(r.dispatch.personRouteAsks()); now <= readBefore {
						t.Fatal("the broker did not ask Dispatch again on receipt")
					}
				})
			}
		}
	}
}
