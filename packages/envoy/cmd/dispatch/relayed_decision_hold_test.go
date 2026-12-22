package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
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
					want := "pending"
					if !held {
						if action == "approve" {
							want = "approved"
						} else {
							want = "denied"
						}
					}
					// Read the persisted broker record even if the relay
					// returned a refusal. A refusal and a write are not
					// mutually exclusive unless the broker stops in time.
					requireRelayedRecordState(t, r, code, id, want)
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

func requireRelayedRecordState(t *testing.T, r *credentialsRig, code, id, want string) {
	t.Helper()
	status, body := r.client.Req(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]string{
		"Authorization":            "Bearer " + r.client.UIToken,
		wire.HeaderApproverBrowser: "true",
	}, map[string]string{"code": code})
	var record wire.RecordResponse
	if status != http.StatusOK || json.Unmarshal(body, &record) != nil || record.RecordID != id {
		t.Fatalf("read the broker's decision record %s: %d %s", id, status, body)
	}
	if record.State != want || (record.Decided != nil) != (want != "pending") {
		t.Fatalf("broker record after relay: state=%q decided=%t; want state=%q decided=%t",
			record.State, record.Decided != nil, want, want != "pending")
	}
}
