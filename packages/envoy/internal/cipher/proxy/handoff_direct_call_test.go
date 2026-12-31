package proxy

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReplacedPodSendsNoCredentialOnACallTheProxyMakesWhileItsConnectionOpens holds the proxy's
// dial of the service for each call the proxy makes itself with a grant's credential - the Azure
// token exchange, the GitHub repository lookup and the Slack channel lookup - replaces the Pod
// while the dial is held, and then lets the connection open: the service receives no request, and
// the command gets the handoff refusal.
func TestAReplacedPodSendsNoCredentialOnACallTheProxyMakesWhileItsConnectionOpens(t *testing.T) {
	for _, row := range []struct {
		name  string
		start func(t *testing.T) (grantedCall, *http.Client, []string)
	}{
		{"the Azure token exchange", func(t *testing.T) (grantedCall, *http.Client, []string) {
			watched, options, registry := carriedOptions()
			watched.setRules(azureRules())
			options.Grants = managedBodyGrants{watched}
			options.AzureAuthority = boundHost
			r := newRuledRig(t, azureRules(), options)
			r.grants = watched.fakeGrants
			grantAzure(r)
			headers := []string{"Content-Type", "application/x-www-form-urlencoded"}
			call := newGrantedCall(t, r, watched, registry, azureFederatedPlaceholder, http.MethodPost,
				"https://"+boundHost+azureTokenPath, tokenForm(azureFederatedPlaceholder).Encode(), headers...)
			return call, call.managedClient(t), headers
		}},
		{"the GitHub repository lookup", func(t *testing.T) (grantedCall, *http.Client, []string) {
			watched, options, registry := carriedOptions()
			options.Grants = managedBodyGrants{watched}
			rr := newRoutedRigWith(t, watched.fakeGrants, options, routedStand(), appGrant(routedApp, "acme", "upstream"))
			headers := []string{"Authorization", "token " + rr.holder(routedApp, "acme"), "Content-Type", "application/json"}
			payload := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("I", 303, 5)+`"}`)
			call := newGrantedCall(t, rr.rig, watched, registry, rr.password, http.MethodPost, "https://"+boundHost+githubGraphQLPath, payload, headers...)
			return call, call.managedClient(t), headers
		}},
		{"the Slack channel lookup", func(t *testing.T) (grantedCall, *http.Client, []string) {
			call := managedSlackPost(t, requests.AirlockSecret{Slots: map[string]string{"value": slackValue}, ChannelsOnly: true})
			return call, call.managedClient(t), []string{"Authorization", "Bearer " + call.password, "Content-Type", slackJSON}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			call, client, headers := row.start(t)
			dialing, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			call.r.holdDial = func(ctx context.Context) context.Context {
				once.Do(func() {
					close(dialing)
					<-release
				})
				return ctx
			}
			done := call.r.callInBackground(client, call.request.Method, call.request.URL.String(), call.body, headers...)
			testwait.Receive(t, "the proxy to dial the service", (<-chan struct{})(dialing))
			call.watched.mu.Lock()
			call.watched.refusals[call.password] = podperson.ErrManagedPodUnverified
			call.watched.mu.Unlock()
			close(release)

			outcome := testwait.Receive(t, "the call whose Pod was replaced during the dial", done)
			if outcome.err != nil {
				t.Fatal(outcome.err)
			}
			if seen := call.r.requests(); len(seen) != 0 {
				t.Fatalf("the service received %d request(s), the first for %s; want none once the Pod was replaced during the dial", len(seen), seen[0].Path)
			}
			if outcome.answer.StatusCode != http.StatusForbidden || outcome.answer.Header.Get(codeHeader) != "MANAGED_POD_UNVERIFIED" || outcome.answer.Header.Get(forwardedHeader) != "false" {
				t.Fatalf("the call answered %d %q with %s %q; want 403 MANAGED_POD_UNVERIFIED with %s false",
					outcome.answer.StatusCode, outcome.answer.Header.Get(codeHeader), forwardedHeader, outcome.answer.Header.Get(forwardedHeader), forwardedHeader)
			}
		})
	}
}
