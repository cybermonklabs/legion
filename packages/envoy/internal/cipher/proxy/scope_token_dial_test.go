package proxy

import (
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestScopeTokenConfirmSendsNothingOnceTheRecipientEndsDuringItsDial: GitHub answers 401 to a call
// whose handoff the proxy checks, and the broker asks GitHub whether the scope's token still works.
// The confirm's dial of GitHub is held, and while it is held the recipient's authority ends: the
// managed Pod is replaced, the grant is revoked, or the legacy owner's hard end passes. Once the
// dial goes on, GitHub must never be sent the token, and the broker drops nothing.
func TestScopeTokenConfirmSendsNothingOnceTheRecipientEndsDuringItsDial(t *testing.T) {
	for _, row := range []struct {
		name                     string
		managed, revoked, legacy bool
	}{
		{"the managed Pod replaced", true, false, false},
		{"the grant revoked", true, true, false},
		{"the legacy owner's hard end passed", false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now()
			proxyClock, scopeClock := clocktest.New(start), clocktest.New(start)
			grants := &scopeHandoffGrants{managed: row.managed, done: make(chan []string, 1)}
			if row.legacy {
				grants.until = start.Add(time.Second)
			}
			pr := newProfileRigWithGrants(t, readProfile(githubname.ValueToken, readOnly, scopeAllow), readWorld(),
				Options{Clock: proxyClock, GitHubAPIHost: boundHost}, func(source *rolledGrants) GrantSource {
					grants.rolledGrants = source
					return grants
				})
			dialing, release := make(chan struct{}), make(chan struct{})
			var dialed sync.Once
			released := sync.OnceFunc(func() { close(release) })
			t.Cleanup(released)
			var dials atomic.Int32
			toGitHub := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				dials.Add(1)
				dialed.Do(func() {
					close(dialing)
					<-release
				})
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}}
			t.Cleanup(toGitHub.CloseIdleConnections)
			machine := pr.grants.machine.Load()
			machine.Clock = scopeClock
			machine.ScopeTokenCheck = secrets.GitHubApp{Base: pr.minting.URL(), HTTP: &http.Client{Transport: toGitHub}}.TokenLive
			grantID, grant := pr.grant(t, profileName, profileTarget)
			client := pr.client(grant.ProxyPassword)
			if row.managed {
				client = clientWithProxyProof(t, pr.rig, listenForProxyProof(t, pr.rig), grant.ProxyPassword, fixturePodProof)
			}
			t.Cleanup(client.CloseIdleConnections)
			target := "https://" + boundHost + profileRepository
			auth := "Bearer " + placeholderOf(t, grant, profileName, requests.SlotValue)
			warm, _ := pr.get(client, target, "Authorization", auth)
			if warm.StatusCode != http.StatusOK || len(pr.requests()) != 1 {
				t.Fatalf("the warm-up answered %d with %d upstream requests; want a forwarded 200", warm.StatusCode, len(pr.requests()))
			}
			token := carriedToken(t, pr.requests()[0])
			before := len(pr.minting.Requests())
			scopeClock.Set(start.Add(requests.MintedGrace))
			pr.stand.EndTokens()
			if answer, _ := pr.get(client, target, "Authorization", auth); answer.StatusCode != http.StatusUnauthorized || answer.Header.Get(forwardedHeader) != "true" {
				t.Fatalf("the call after the tokens ended answered %d, forwarded %q; want GitHub's 401, forwarded", answer.StatusCode, answer.Header.Get(forwardedHeader))
			}
			var dropped []string
			if reached := testwait.Until(t, "the confirm to dial GitHub, or the proxy's 401 handler to finish", func() (bool, bool) {
				select {
				case <-dialing:
					return true, true
				case dropped = <-grants.done:
					return false, true
				default:
					return false, false
				}
			}); !reached {
				t.Fatalf("the proxy's 401 handler finished, dropping %q, before the confirm dialed GitHub; want the confirm to reach its dial", dropped)
			}
			switch {
			case row.revoked:
				if err := machine.RevokeGrant(t.Context(), grantID, pr.enrollmentID, nil); err != nil {
					t.Fatalf("revoke the grant while the confirm dials: %v", err)
				}
			case row.managed:
				grants.replaced.Store(true)
			case row.legacy:
				proxyClock.Set(grants.until)
			}
			released()
			dropped = testwait.Receive(t, "the proxy's 401 handler to finish", grants.done)
			sent := 0
			for _, seen := range pr.minting.Requests()[before:] {
				if seen.Header.Get("Authorization") == "Bearer "+token {
					sent++
				}
			}
			if sent != 0 || len(dropped) != 0 {
				t.Fatalf("GitHub was sent the refused token %d time(s), and the broker dropped %q, once %s while the confirm dialed GitHub; want the token never sent", sent, dropped, row.name)
			}
			if n := dials.Load(); n != 1 {
				t.Fatalf("the confirm dialed GitHub %d times; want once", n)
			}
		})
	}
}
