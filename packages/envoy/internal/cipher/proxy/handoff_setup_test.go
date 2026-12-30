package proxy

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRecipientAuthorityThatEndsWhileTheOriginConnectionOpensSendsNoCredential holds the proxy's
// dial of the origin, ends the recipient's authority while the dial is held, and then lets the
// connection open: the origin receives no request, and the command gets the handoff refusal.
func TestRecipientAuthorityThatEndsWhileTheOriginConnectionOpensSendsNoCredential(t *testing.T) {
	for _, row := range []struct {
		name    string
		managed bool
		status  int
		code    string
	}{
		{"a replaced Pod", true, http.StatusForbidden, "MANAGED_POD_UNVERIFIED"},
		{"the legacy owner's hard end", false, http.StatusProxyAuthRequired, codeGrantNotLive},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			target := "https://" + boundHost + "/v1/setup"
			call := newGrantedCall(t, r, watched, registry, workerPlaceholder, http.MethodGet, target, "")
			fake := r.fake(t)
			hardEnd := fake.Now().Add(time.Second)
			var client *http.Client
			if row.managed {
				client = call.managedClient(t)
			} else {
				grant := watchedConnection(t, watched, workerPlaceholder)
				grant.LegacyOwnerUntil = hardEnd
				watched.setConnection(workerPlaceholder, grant)
				client = r.client(workerPlaceholder)
				t.Cleanup(client.CloseIdleConnections)
			}
			dialing, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.holdDial = func(ctx context.Context) context.Context {
				once.Do(func() {
					close(dialing)
					<-release
				})
				return ctx
			}
			done := r.callInBackground(client, http.MethodGet, target, "", "Authorization", "Bearer "+workerPlaceholder)
			testwait.Receive(t, "the proxy to dial the origin", (<-chan struct{})(dialing))
			if row.managed {
				watched.mu.Lock()
				watched.refusals[workerPlaceholder] = podperson.ErrManagedPodUnverified
				watched.mu.Unlock()
			} else {
				fake.Advance(hardEnd.Sub(fake.Now()))
			}
			close(release)

			outcome := testwait.Receive(t, "the call whose recipient authority ended during the dial", done)
			if outcome.err != nil {
				t.Fatal(outcome.err)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("the origin received %d request(s), the first carrying the released credential: %t; want none once the recipient's authority ended during the dial",
					len(seen), seen[0].Header.Get("Authorization") == "Bearer "+workerValue)
			}
			if outcome.answer.StatusCode != row.status || outcome.answer.Header.Get(codeHeader) != row.code || outcome.answer.Header.Get(forwardedHeader) != "false" {
				t.Fatalf("the call answered %d %q with %s %q; want %d %s with %s false",
					outcome.answer.StatusCode, outcome.answer.Header.Get(codeHeader), forwardedHeader, outcome.answer.Header.Get(forwardedHeader), row.status, row.code, forwardedHeader)
			}
		})
	}
}
