package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// grantedCall is one call a row makes on a rig of carriedOptions: the request and the body it sends,
// on a connection whose password is password, a placeholder of the grant grantID.
type grantedCall struct {
	r                 *rig
	watched           *watchedGrants
	registry          *metrics.Registry
	password, grantID string
	request           *http.Request
	body              string
}

// start makes the call on a goroutine of its own, its body read from body.
func (c grantedCall) start(t *testing.T, body io.ReadCloser) *heldCall {
	t.Helper()
	return c.startWith(t, c.r.client(c.password), body)
}

func (c grantedCall) startWith(t *testing.T, client *http.Client, body io.ReadCloser) *heldCall {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	request := c.request.WithContext(ctx)
	request.Body, request.GetBody, request.ContentLength = body, nil, int64(len(c.body))
	return &heldCall{cancel: cancel, done: sendInBackground(client, request)}
}

// startAllButLast is start with all of the body sent but its last byte, and the function that sends
// that byte.
func (c grantedCall) startAllButLast(t *testing.T) (*heldCall, func()) {
	t.Helper()
	return c.startAllButLastWith(t, c.r.client(c.password))
}

func (c grantedCall) startAllButLastWith(t *testing.T, client *http.Client) (*heldCall, func()) {
	t.Helper()
	body, rest := io.Pipe()
	t.Cleanup(func() { rest.Close() })
	call := c.startWith(t, client, body)
	send := func(part string) {
		t.Helper()
		if _, err := io.Copy(rest, strings.NewReader(part)); err != nil {
			t.Fatalf("send %d bytes of the body: %v", len(part), err)
		}
	}
	last := len(c.body) - 1
	send(c.body[:last])
	return call, func() {
		t.Helper()
		send(c.body[last:])
		rest.Close()
	}
}

// endedByTheWatch fails t unless call, the one call the rig carries, is answered status with code
// and reason, is ended once and leaves the watch, and the service got sent requests in all.
func (c grantedCall) endedByTheWatch(t *testing.T, what string, call *heldCall, status int, code, reason string, sent int) {
	t.Helper()
	ended := endedWith(t, what, []*heldCall{call}, status, code, reason)
	if c.r.protocol == protocolHTTP1 && !ended[0].answer.Close {
		t.Errorf("%s: the answer keeps its HTTP/1.1 connection open; want Connection: close, since the end of the call ended that connection's reads", what)
	}
	if seen := c.r.requests(); len(seen) != sent {
		t.Errorf("%s: the service got %+v; want %d request(s)", what, seen, sent)
	}
	if cuts, refusals := c.r.logs.cuts(), c.r.logs.refusals(); len(cuts) != 1 || len(refusals) != 1 || refusals[0].fields["code"] != code {
		t.Errorf("%s: the proxy logged the ends %v and the refusals %v; want one of each, the refusal coded %s", what, cuts, refusals, code)
	}
	awaitCalls(t, c.registry, 0)
}

// revoke ends the grant of call, which the proxy still holds, and fails t unless the watch's next
// read ends the call for it.
func (c grantedCall) revoke(t *testing.T, what string, call *heldCall, sent int) {
	t.Helper()
	awaitCalls(t, c.registry, 1)
	c.watched.endGrant(c.password, c.grantID)
	c.r.watchTick(t)
	c.endedByTheWatch(t, what, call, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error(), sent)
}

// newGrantedCall is a request of method to target with the headers given as name/value pairs, whose
// body the row sends itself.
func newGrantedCall(t *testing.T, r *rig, watched *watchedGrants, registry *metrics.Registry, password, method, target, body string, headers ...string) grantedCall {
	t.Helper()
	request, err := newRequest(t.Context(), method, target, "", headers...)
	if err != nil {
		t.Fatal(err)
	}
	return grantedCall{r, watched, registry, password, testGrantID, request, body}
}

// graphQLCallOf is body posted to GitHub's GraphQL with the placeholder of acme's installation, by a
// grant of an App that holds acme's and beta's.
func graphQLCallOf(t *testing.T, body string) grantedCall {
	t.Helper()
	watched, options, registry := carriedOptions()
	rr := newRoutedRigWith(t, watched.fakeGrants, options, routedStand(), appGrant(routedApp, "acme", "beta"))
	return newGrantedCall(t, rr.rig, watched, registry, rr.password, http.MethodPost, "https://"+boundHost+githubGraphQLPath, body,
		"Authorization", "token "+rr.holder(routedApp, "acme"), "Content-Type", "application/json")
}

// newCarriedAzureRig is newCarriedRig with newAzureRig's rules and grant.
func newCarriedAzureRig(t *testing.T) (*rig, *watchedGrants, *metrics.Registry) {
	t.Helper()
	r, watched, registry := newCarriedRig(t, azureRules())
	r.proxy.azureAuthority = boundHost
	grantAzure(r)
	return r, watched, registry
}

// tokenRequestCall is one token request with the grant's placeholder as its assertion.
func tokenRequestCall(t *testing.T) grantedCall {
	t.Helper()
	r, watched, registry := newCarriedAzureRig(t)
	return newGrantedCall(t, r, watched, registry, azureFederatedPlaceholder, http.MethodPost, "https://"+boundHost+azureTokenPath,
		tokenForm(azureFederatedPlaceholder).Encode(), "Content-Type", "application/x-www-form-urlencoded")
}

type managedBodyGrants struct {
	*watchedGrants
}

const fixturePodProof = "current-fixture-proof"

func (g managedBodyGrants) AirlockConnection(ctx context.Context, password string) (requests.AirlockConnection, error) {
	grant, err := g.watchedGrants.AirlockConnection(ctx, password)
	if err == nil && grant.RequirePodProof && requests.AirlockPodToken(ctx) != fixturePodProof {
		return requests.AirlockConnection{}, podperson.ErrManagedPodProofRequired
	}
	return grant, err
}

func listenForProxyProof(t *testing.T, r *rig) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	cert, err := r.authority.leaf("localhost")
	if err != nil {
		t.Fatal(err)
	}
	ingress := tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12})
	go func() {
		if err := r.proxy.ServeBoundOnly(ingress); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve the TLS Airlock: %v", err)
		}
	}()
	return net.JoinHostPort("localhost", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
}

func clientWithProxyProof(t *testing.T, r *rig, address, password, proof string) *http.Client {
	t.Helper()
	client := r.clientAt(address, password)
	transport := client.Transport.(*http.Transport)
	transport.Proxy = http.ProxyURL(&url.URL{Scheme: "https", Host: address, User: url.UserPassword("agent", password)})
	transport.ProxyConnectHeader = http.Header{"Cipher-Managed-Pod-Token": []string{proof}}
	t.Cleanup(transport.CloseIdleConnections)
	return client
}

func (c grantedCall) managedClient(t *testing.T) *http.Client {
	t.Helper()
	grant := watchedConnection(t, c.watched, c.password)
	grant.RequirePodProof = true
	c.watched.setConnection(c.password, grant)
	return clientWithProxyProof(t, c.r, listenForProxyProof(t, c.r), c.password, fixturePodProof)
}

func (c grantedCall) refuseReplacedRecipient(t *testing.T, client *http.Client) {
	t.Helper()
	awaitCalls(t, c.registry, 0)
	seen := len(c.r.requests())
	call, finish := c.startAllButLastWith(t, client)
	c.refuseAfterAdmission(t, call.done, finish, seen)
}

func (c grantedCall) refuseAfterAdmission(t *testing.T, done <-chan called, finish func(), seen int) {
	t.Helper()
	awaitCalls(t, c.registry, 1)
	c.watched.mu.Lock()
	c.watched.refusals[c.password] = podperson.ErrManagedPodUnverified
	c.watched.mu.Unlock()
	defer func() {
		c.watched.mu.Lock()
		delete(c.watched.refusals, c.password)
		c.watched.mu.Unlock()
	}()
	finish()

	refused := testwait.Receive(t, "the request from the replaced Pod to finish", done)
	if refused.err != nil {
		t.Fatal(refused.err)
	}
	if refused.answer.StatusCode != http.StatusForbidden || refused.answer.Header.Get(codeHeader) != "MANAGED_POD_UNVERIFIED" ||
		refused.answer.Header.Get(forwardedHeader) != "false" || len(c.r.requests()) != seen {
		t.Fatalf("the replaced Pod's call answered %d %q and added %d upstream requests, want 403 MANAGED_POD_UNVERIFIED and zero upstream requests",
			refused.answer.StatusCode, refused.answer.Header.Get(codeHeader), len(c.r.requests())-seen)
	}
	if reads := c.watched.valueReads(c.grantID); reads != 1 {
		t.Fatalf("the grant had %d value reads, want the original read that warmed the cache", reads)
	}
}

func managedSlackPost(t *testing.T, secret requests.AirlockSecret) grantedCall {
	t.Helper()
	watched, options, registry := carriedOptions()
	watched.setRules(slackRules())
	options.Grants = managedBodyGrants{watched}
	r := newServedRig(t, []string{slackAPIHost}, slackRules(), options)
	r.grants = watched.fakeGrants
	answerLookups(r)
	grantSlack(r, channelsOnlyPlaceholder, testGrantID, secret)
	return newGrantedCall(t, r, watched, registry, channelsOnlyPlaceholder, http.MethodPost, "https://"+slackAPIHost+slackPostPath, postTo(channelA),
		"Authorization", "Bearer "+channelsOnlyPlaceholder, "Content-Type", slackJSON)
}

func TestAReplacedPodCannotUseAWarmAirlockValueAfterReadingTheBody(t *testing.T) {
	call := managedSlackPost(t, requests.AirlockSecret{
		Slots: map[string]string{"value": slackValue}, Limited: true, Channels: []string{channelA},
	})
	client := call.managedClient(t)
	response, _ := call.r.do(client, http.MethodPost, call.request.URL.String(), call.body,
		"Authorization", "Bearer "+call.password, "Content-Type", slackJSON)
	seen := call.r.requests()
	if response.StatusCode != http.StatusOK || response.Header.Get(forwardedHeader) != "true" || len(seen) != 1 {
		t.Fatalf("the live Pod's call answered %d with %d origin requests, want a forwarded 200", response.StatusCode, len(seen))
	}
	if seen[0].Header.Get("Authorization") != "Bearer "+slackValue || seen[0].Header.Get("Cipher-Managed-Pod-Token") != "" {
		t.Fatal("the origin did not receive only the released credential")
	}
	call.refuseReplacedRecipient(t, client)
}

func TestAReplacedPodCannotUseASlackTokenForTheChannelLookup(t *testing.T) {
	call := managedSlackPost(t, requests.AirlockSecret{Slots: map[string]string{"value": slackValue}, ChannelsOnly: true})
	client := call.managedClient(t)
	response, _ := call.r.do(client, http.MethodPost, call.request.URL.String(), call.body,
		"Authorization", "Bearer "+call.password, "Content-Type", slackJSON)
	seen := call.r.requests()
	if response.StatusCode != http.StatusOK || response.Header.Get(forwardedHeader) != "true" ||
		len(seen) != 2 || seen[0].Path != slackLookupPath || seen[1].Path != slackPostPath {
		t.Fatalf("the live Pod's Slack post answered %d with %d upstream requests, want a channel lookup and a forwarded post", response.StatusCode, len(seen))
	}
	if seen[0].Header.Get("Authorization") != "Bearer "+slackValue || seen[1].Header.Get("Authorization") != "Bearer "+slackValue {
		t.Fatal("the live channel lookup and post did not use the granted Slack token")
	}
	call.body = postTo(channelB)
	call.refuseReplacedRecipient(t, client)
	live, _ := call.r.do(client, http.MethodPost, call.request.URL.String(), call.body,
		"Authorization", "Bearer "+call.password, "Content-Type", slackJSON)
	seen = call.r.requests()
	if live.StatusCode != http.StatusOK || len(seen) != 4 || seen[2].Path != slackLookupPath || seen[3].Path != slackPostPath {
		t.Fatalf("the same request from a live recipient answered %d with %d total upstream requests, want a new channel lookup and post",
			live.StatusCode, len(seen))
	}
}

func TestLegacyOwnerAirlockStopsSpendingAtTheHardEnd(t *testing.T) {
	for _, row := range []struct {
		name       string
		timeBefore time.Duration
		status     int
	}{
		{"one nanosecond before the end", time.Nanosecond, http.StatusOK},
		{"at the exact end", 0, http.StatusProxyAuthRequired},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := managedSlackPost(t, requests.AirlockSecret{Slots: map[string]string{"value": slackValue}, ChannelsOnly: true})
			fake := c.r.fake(t)
			hardEnd := fake.Now().Add(time.Second)
			grant := watchedConnection(t, c.watched, c.password)
			grant.LegacyOwnerUntil, grant.Expires = hardEnd, &hardEnd
			c.watched.setConnection(c.password, grant)
			client := c.r.client(c.password)
			t.Cleanup(client.CloseIdleConnections)
			warm, _ := c.r.do(client, http.MethodPost, c.request.URL.String(), c.body,
				"Authorization", "Bearer "+c.password, "Content-Type", slackJSON)
			seen := c.r.requests()
			if warm.StatusCode != http.StatusOK || len(seen) != 2 || seen[0].Path != slackLookupPath || seen[1].Path != slackPostPath {
				t.Fatalf("warm-up answered %d with %d upstream requests, want the channel lookup and post", warm.StatusCode, len(seen))
			}
			awaitCalls(t, c.registry, 0)
			c.body = postTo(channelB)
			call, finish := c.startAllButLastWith(t, client)
			awaitCalls(t, c.registry, 1)
			fake.Advance(hardEnd.Sub(fake.Now()) - row.timeBefore)
			finish()

			outcome := testwait.Receive(t, "the held Slack post to finish", call.done)
			if outcome.err != nil {
				t.Fatal(outcome.err)
			}
			if outcome.answer.StatusCode != row.status {
				t.Fatalf("the held post answered %d, want %d", outcome.answer.StatusCode, row.status)
			}
			calls := c.r.requests()[len(seen):]
			if row.timeBefore == 0 {
				if outcome.answer.Header.Get(codeHeader) != "GRANT_NOT_LIVE" ||
					outcome.answer.Header.Get(forwardedHeader) != "false" || len(calls) != 0 {
					t.Fatalf("at the hard end the proxy answered %q with %d new upstream requests, want GRANT_NOT_LIVE and zero requests",
						outcome.answer.Header.Get(codeHeader), len(calls))
				}
			} else if len(calls) != 2 || calls[0].Path != slackLookupPath || calls[1].Path != slackPostPath ||
				calls[0].Header.Get("Authorization") != "Bearer "+slackValue || outcome.answer.Header.Get(forwardedHeader) != "true" {
				t.Fatalf("before the hard end the held post sent %d requests, want the authorized channel lookup and a forwarded post", len(calls))
			}
			if reads := c.watched.valueReads(c.grantID); reads != 1 {
				t.Fatalf("the warm grant had %d credential reads, want the original read", reads)
			}
		})
	}
}

func TestAReplacedPodCannotExchangeAWarmAzureFederatedToken(t *testing.T) {
	watched, options, registry := carriedOptions()
	watched.setRules(azureRules())
	options.Grants = managedBodyGrants{watched}
	options.AzureAuthority = boundHost
	r := newRuledRig(t, azureRules(), options)
	r.grants = watched.fakeGrants
	stand := grantAzure(r)
	form := tokenForm(azureFederatedPlaceholder)
	call := newGrantedCall(t, r, watched, registry, azureFederatedPlaceholder, http.MethodPost,
		"https://"+boundHost+azureTokenPath, form.Encode(), "Content-Type", "application/x-www-form-urlencoded")
	client := call.managedClient(t)
	response, body := tokenRequestAt(t, r, client, azureTokenPath, form)
	exchanges := stand.Exchanges()
	if response.StatusCode != http.StatusOK || len(exchanges) != 1 || exchanges[0].Get("client_assertion") != azureRealFederated {
		t.Fatalf("the live Pod's token exchange answered %d with %d exchanges, want one exchange with the federated token", response.StatusCode, len(exchanges))
	}
	accessPlaceholder := placeholderTokenOf(t, body)
	call.refuseReplacedRecipient(t, client)
	if len(stand.Exchanges()) != 1 || watched.accessMints() != 1 {
		t.Fatal("the replaced Pod initiated an exchange or received a minted access placeholder")
	}

	t.Run("automatic exchange for an access slot", func(t *testing.T) {
		awaitCalls(t, registry, 0)
		grant := watchedConnection(t, watched, call.password)
		var access *accessHeld
		for slot, value := range grant.Names[azureName].Slots {
			if value == accessPlaceholder {
				access = r.proxy.values.accessFor(call.grantID, azureName, slot)
				break
			}
		}
		if access == nil {
			t.Fatal("the grant lost the access slot minted by its token exchange")
		}
		defer r.proxy.values.releaseAccess(access)
		access.exchange.Lock()
		resume := sync.OnceFunc(access.exchange.Unlock)
		defer resume()
		access.mu.Lock()
		access.value = ""
		access.mu.Unlock()

		target, auth := "https://"+boundHost+"/v1/subscriptions", "Bearer "+accessPlaceholder
		seen := len(r.requests())
		done := r.callInBackground(client, http.MethodGet, target, "", "Authorization", auth)
		call.refuseAfterAdmission(t, done, resume, seen)

		live, _ := r.get(client, target, "Authorization", auth)
		calls := r.requests()[seen:]
		if live.StatusCode != http.StatusOK || len(stand.Exchanges()) != 2 || len(calls) != 2 ||
			calls[0].Path != azureTokenPath || calls[1].Header.Get("Authorization") != "Bearer "+azureRealAccess {
			t.Fatalf("the same access request from a live recipient answered %d with %d new upstream requests, want one exchange and the forwarded API call",
				live.StatusCode, len(calls))
		}
	})
}

func TestAReplacedPodCannotUseAnInstallationTokenForTheRepositoryLookup(t *testing.T) {
	watched, options, registry := carriedOptions()
	options.Grants = managedBodyGrants{watched}
	rr := newRoutedRigWith(t, watched.fakeGrants, options, routedStand(), appGrant(routedApp, "acme", "upstream"))
	target := "https://" + boundHost + githubGraphQLPath
	headers := []string{"Authorization", "token " + rr.holder(routedApp, "acme"), "Content-Type", "application/json"}
	payload := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("I", 303, 5)+`"}`)
	call := newGrantedCall(t, rr.rig, watched, registry, rr.password, http.MethodPost, target, payload, headers...)
	client := call.managedClient(t)
	warm, _ := rr.get(client, "https://"+boundHost+"/repos/acme/a/commits", headers[:2]...)
	if warm.StatusCode != http.StatusOK || len(rr.requests()) != 1 {
		t.Fatalf("the warm-up answered %d with %d upstream requests, want one direct GitHub call", warm.StatusCode, len(rr.requests()))
	}
	call.refuseReplacedRecipient(t, client)
	live, _ := rr.do(client, http.MethodPost, target, payload, headers...)
	calls := rr.standCalls(0)
	if live.StatusCode != http.StatusOK || len(calls) != 3 ||
		calls[1].Path != "/repositories/303" || calls[1].Installation != 7001 ||
		calls[2].Path != "/graphql" || calls[2].Installation != 7003 {
		t.Fatalf("the same request from a live recipient answered %d with %d total upstream requests, want a new repository lookup and GraphQL call",
			live.StatusCode, len(calls))
	}
}

func TestOrdinaryGrantSharesOneWatchDespiteUnverifiedProofs(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	holdCalls(r)
	address := listenForProxyProof(t, r)
	for i, proof := range []string{"first-unverified-proof", "second-unverified-proof"} {
		client := clientWithProxyProof(t, r, address, workerPlaceholder, proof)
		call := startHeld(r, client, heldPath(i), "Authorization", "Bearer "+workerPlaceholder)
		t.Cleanup(call.cancel)
	}
	testwait.Until(t, "both ordinary calls to reach the origin", func() (int, bool) {
		count := len(r.requests())
		return count, count == 2
	})
	awaitCalls(t, registry, 2)
	wantGrants(t, r, registry, testGrantID)
	before := len(watched.readsOf(workerPlaceholder))
	r.watchTick(t)
	awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
	if reads := len(watched.readsOf(workerPlaceholder)) - before; reads != 1 {
		t.Fatalf("two ordinary calls cost %d connection reads in one watch interval, want one", reads)
	}
}

// TestARevokedGrantEndsACallWhoseBodyIsStillComing: the proxy reads the body of some calls before
// it hands them to their service, and the form of a token request before it makes the exchange. Such
// a call is under the watch while the command still sends its body, so a revocation in that time
// ends it at the watch's next read, as it ends every carried call, and nothing of it reaches the
// service.
func TestARevokedGrantEndsACallWhoseBodyIsStillComing(t *testing.T) {
	slack := func(secret requests.AirlockSecret) func(t *testing.T) grantedCall {
		return func(t *testing.T) grantedCall {
			r, watched, registry := newCarriedRig(t, slackRules(), slackAPIHost)
			answerLookups(r)
			grantSlack(r, channelsOnlyPlaceholder, testGrantID, secret)
			return newGrantedCall(t, r, watched, registry, channelsOnlyPlaceholder, http.MethodPost, "https://"+slackAPIHost+slackPostPath, postTo(channelA),
				"Authorization", "Bearer "+channelsOnlyPlaceholder, "Content-Type", slackJSON)
		}
	}
	value := map[string]string{requests.SlotValue: slackValue}
	for _, row := range []struct {
		name string
		call func(t *testing.T) grantedCall
	}{
		{"a post with the Legion Slack bot token", slack(requests.AirlockSecret{Slots: value, ChannelsOnly: true})},
		{"a private project's Slack post", slack(requests.AirlockSecret{Slots: value, Limited: true, Channels: []string{channelA}})},
		{"a call signed for AWS", func(t *testing.T) grantedCall {
			r, watched, registry := newCarriedRig(t, awsRules())
			awsGrant(r, false)
			const body = `{"TableName":"notes"}`
			request := awsRequest(t, http.MethodPost, "https://"+boundHost+"/", body, "dynamodb", false)
			return grantedCall{r, watched, registry, awsKeyPlaceholder, testGrantID, request, body}
		}},
		{"a GraphQL call that names its account in its body", func(t *testing.T) grantedCall {
			return graphQLCallOf(t, graphQL(`{repository(owner:"acme",name:"a"){id}}`, `{}`))
		}},
		{"an Azure token request", tokenRequestCall},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := row.call(t)
			call, _ := c.startAllButLast(t)
			c.revoke(t, "the call whose body is still coming", call, 0)
		})
	}
}

// TestARevokedGrantEndsWhatTheProxyAsksForACall: before it hands a call on, the proxy can have to
// ask for it: GitHub whose repository an id names, the token endpoint for the access token the call
// carries or asks for, and the broker's store for that token's placeholder and for the grant a
// leftover placeholder is of. What is asked ends with the call at the watch's next read after the
// revocation, so the command is answered then, however long the asked takes, and for the grant's end
// rather than for the question.
func TestARevokedGrantEndsWhatTheProxyAsksForACall(t *testing.T) {
	other := placeholder.Prefix + "otherotherotherotherotherother03"
	// unanswered has c's service hold each request until it ends, and answers c with the wait for the
	// first.
	unanswered := func(c grantedCall) (grantedCall, func(*testing.T)) {
		c.r.answerWith(func(_ http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
			<-request.Context().Done()
			return true
		})
		return c, func(t *testing.T) { c.r.awaitSent(t, "the proxy to ask the service") }
	}
	// unread has the store hold its read of key until it ends, and answers c with the wait for it to
	// begin.
	unread := func(t *testing.T, c grantedCall, key string) (grantedCall, func(*testing.T)) {
		gate := c.watched.shut(t, key)
		return c, func(t *testing.T) { testwait.Receive(t, "the store's read of "+key+" to begin", gate.arrived) }
	}
	for _, row := range []struct {
		name string
		// call answers the call and the wait for what the proxy asks for it to begin, and sent is how
		// many requests the service gets.
		call func(t *testing.T) (grantedCall, func(*testing.T))
		sent int
	}{
		{"GitHub, for the owner of a repository", func(t *testing.T) (grantedCall, func(*testing.T)) {
			return unanswered(graphQLCallOf(t, enqueueByID("PR_kwDOcT-zys4AAAAB")))
		}, 1},
		{"the token endpoint, for the access token a call carries", func(t *testing.T) (grantedCall, func(*testing.T)) {
			r, watched, registry := newCarriedAzureRig(t)
			slot := azureAccessSlot(azureExchange{Endpoint: "https://" + boundHost + azureTokenPath, Scope: azureScope, ClientID: azureClientID})
			access, err := watched.AirlockAccessPlaceholder(t.Context(), testGrantID, azureName, slot)
			if err != nil {
				t.Fatal(err)
			}
			return unanswered(newGrantedCall(t, r, watched, registry, azureFederatedPlaceholder, http.MethodGet, "https://"+boundHost+"/v1/subscriptions", "",
				"Authorization", "Bearer "+access))
		}, 1},
		{"the token endpoint, for a token request", func(t *testing.T) (grantedCall, func(*testing.T)) {
			return unanswered(tokenRequestCall(t))
		}, 1},
		{"the token endpoint, for a token request that asks for an upgrade", func(t *testing.T) (grantedCall, func(*testing.T)) {
			c := tokenRequestCall(t)
			c.r.protocol = protocolHTTP1
			c.request.Header.Set("Connection", "Upgrade")
			c.request.Header.Set("Upgrade", "websocket")
			return unanswered(c)
		}, 1},
		{"the store, for the placeholder of the token an exchange got", func(t *testing.T) (grantedCall, func(*testing.T)) {
			return unread(t, tokenRequestCall(t), "access "+azureName)
		}, 1},
		{"the store, for the grant of a leftover placeholder", func(t *testing.T) (grantedCall, func(*testing.T)) {
			r, watched, registry := newCarriedRig(t, testRules())
			return unread(t, newGrantedCall(t, r, watched, registry, workerPlaceholder, http.MethodGet, "https://"+boundHost+"/v1/left", "",
				"Authorization", "Bearer "+workerPlaceholder, "X-Other", other), "placeholder "+other)
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, asked := row.call(t)
			body := io.ReadCloser(http.NoBody)
			if c.body != "" {
				body = io.NopCloser(strings.NewReader(c.body))
			}
			call := c.start(t, body)
			asked(t)
			c.revoke(t, "the call the proxy asks for", call, row.sent)
		})
	}
}

// TestACallIsCarriedPastAWatchReadBeforeItsBodyNamesItsSlot: a watch read that finds the grant live
// while the body of a GitHub App's call is still coming leaves the call, which has no slot to check
// yet. Once its body is whole, GitHub gets the call as the command sent it, with the token of the
// account its body names.
//
// The control: proxy-carry-ends-unnamed-slot, a slot checked before the body names it.
func TestACallIsCarriedPastAWatchReadBeforeItsBodyNamesItsSlot(t *testing.T) {
	c := graphQLCallOf(t, graphQL(`{repository(owner:"acme",name:"a"){id}}`, `{}`))
	call, sendLast := c.startAllButLast(t)
	awaitCalls(t, c.registry, 1)
	stillCarried(t, c.r, c.registry, "while its body names no slot", testGrantID, []*heldCall{call})

	sendLast()
	got := testwait.Receive(t, "the call to be answered once its body is whole", call.done)
	if got.err != nil || got.answer.StatusCode != http.StatusOK {
		t.Fatalf("the call was answered %+v %q (%v); want GitHub's 200", got.answer, got.body, got.err)
	}
	values, _, err := c.watched.fakeGrants.AirlockValues(t.Context(), testGrantID)
	if err != nil {
		t.Fatal(err)
	}
	want := "token " + values[routedApp].Slots[requests.GitHubSlot("acme")]
	if seen := c.r.requests(); len(seen) != 1 || seen[0].Body != c.body || seen[0].Header.Get("Authorization") != want {
		t.Fatalf("GitHub got %+v; want the command's one call, with acme's token", seen)
	}
}

// TestASlotWithdrawnBeforeTheBodyNamesItEndsTheCallWhenItDoes: a GitHub App's call whose body names
// its account has no slot until the proxy has read that body, so a watch read that no longer finds
// the slot of that account leaves the call. Once the body has come, the proxy reads the values again
// before anything of the call leaves (valuesAfterBody), and that read no longer releases the slot
// the body names: the call is refused then, once, for the slot, with no wait for the next watch read
// and with no end of the call by the watch, and nothing of it reaches GitHub.
//
// The named revert: proxy-held-body-not-read-again, which sends the values the call started with,
// so that only the watch's reading, which the call joined before its body came, ends it.
func TestASlotWithdrawnBeforeTheBodyNamesItEndsTheCallWhenItDoes(t *testing.T) {
	c := graphQLCallOf(t, graphQL(`{repository(owner:"acme",name:"a"){id}}`, `{}`))
	call, sendLast := c.startAllButLast(t)
	awaitCalls(t, c.registry, 1)

	acme := requests.GitHubSlot("acme")
	values, _, err := c.watched.fakeGrants.AirlockValues(t.Context(), testGrantID)
	if err != nil {
		t.Fatal(err)
	}
	withdrawn := values[routedApp]
	withdrawn.Slots = maps.Clone(withdrawn.Slots)
	delete(withdrawn.Slots, acme)
	c.watched.setValues(testGrantID, map[string]requests.AirlockSecret{routedApp: withdrawn})
	c.r.proxy.DropName(routedApp)
	c.r.watchTick(t)
	awaitWatchesArmed(t, c.r, c.r.fake(t).Now().Add(watchInterval))
	stillOpen(t, "while its body names no slot", []*heldCall{call})

	sendLast()
	const what = "the call once its body named the withdrawn slot"
	endedWith(t, what, []*heldCall{call}, http.StatusForbidden, codeNoValue, noSlotValue(pair{name: routedApp, slot: acme}))
	awaitCalls(t, c.registry, 0)
	if seen := c.r.requests(); len(seen) != 0 {
		t.Errorf("%s: GitHub got %+v; want nothing", what, seen)
	}
	if cuts, refusals := c.r.logs.cuts(), c.r.logs.refusals(); len(cuts) != 0 || len(refusals) != 1 || refusals[0].fields["code"] != codeNoValue {
		t.Errorf("%s: the proxy logged the ends %v and the refusals %v; want no end and one refusal, coded %s", what, cuts, refusals, codeNoValue)
	}
}

// TestATokenRequestThatOutlivesItsCommandAndItsGrantIsRefused: the command leaves while the store
// answers for its token request, the grant ends, and the store's answer comes last. The context of
// the call then ended for the command's leaving, and the refusal still says that the grant ended.
func TestATokenRequestThatOutlivesItsCommandAndItsGrantIsRefused(t *testing.T) {
	c := tokenRequestCall(t)
	gate := c.watched.shutPastItsEnd(t, "access "+azureName)
	call := c.start(t, io.NopCloser(strings.NewReader(c.body)))
	testwait.Receive(t, "the store's read of the placeholder to begin", gate.arrived)
	call.cancel()
	testwait.Receive(t, "the command's leaving to end the read's context", gate.outlasts)

	ended := make(chan struct{})
	watch := c.r.proxy.carried
	watch.mu.Lock()
	for member := range watch.watches[testGrantID].members {
		end := member.end
		member.end = func(why *cutCall) { end(why); close(ended) }
	}
	watch.mu.Unlock()
	c.watched.endGrant(c.password, c.grantID)
	c.r.watchTick(t)
	testwait.Receive(t, "the watch to end the call", ended)

	gate.open()
	awaitCalls(t, c.registry, 0)
	if refusals := c.r.logs.refusals(); len(refusals) != 1 || refusals[0].fields["code"] != codeGrantNotLive {
		t.Errorf("the proxy logged the refusals %v; want one, coded %s", refusals, codeGrantNotLive)
	}
}

// The values the broker releases for the calls of TestABufferedCallSendsOnlyTheValuesReadAfterItsBody
// once their bodies have come, in place of the ones it released as the calls started. The AWS key
// differs from the first in its key id and in its secret key, so the stand-in that verifies a call
// with this key alone verifies that both are the refreshed key's.
const (
	awsRefreshedKeyID       = "AKI" + "AREFRESHEDKEY0002"
	awsRefreshedSecret      = "the-refreshed-aws-secret-access-key"
	slackRefreshedValue     = "the-refreshed-slack-bot-value"
	workerRefreshedValue    = "the-refreshed-worker-value"
	azureRefreshedFederated = "the.refreshed.federated-token"
	// credentialChangedWords is what the 503 of a call says whose values, read again after its
	// body, are no longer of the shape it was decided on or are refused by its rules.
	credentialChangedWords = "the credential changed while the proxy prepared the request"
)

// bufferedCall is one call that TestABufferedCallSendsOnlyTheValuesReadAfterItsBody holds open in
// the middle of its body: the rig it is made on and the rig's fake clock, the client, the request
// and its body, the grant the proxy reads the values of for it and the placeholder that opens that
// grant, the values the grant releases after the body in the row that serves the call, and the
// check of what the command and the service got in that row.
type bufferedCall struct {
	r                 *rig
	fake              *clocktest.Fake
	client            *http.Client
	request           *http.Request
	body              string
	grantID, password string
	refreshed         map[string]requests.AirlockSecret
	served            func(t *testing.T, got heldBodyAnswer, seen []seenRequest)
}

// send sends c with the second half of its body held until the proxy has read the grant's values
// for it, then has the grant release refreshed, moves the clock on by moved and sends the rest of
// the body. It answers what the call got.
func (c bufferedCall) send(t *testing.T, refreshed map[string]requests.AirlockSecret, moved time.Duration) heldBodyAnswer {
	t.Helper()
	reads, read := c.r.grants.valueReads(c.grantID), c.fake.Now()
	half := len(c.body) / 2
	finish, done := sendHeldOpen(t, c.client, c.request, c.body[:half], c.body[half:])
	awaitValueReads(t, c.r, c.grantID, reads+1)
	c.r.grants.setValues(c.grantID, refreshed)
	c.fake.Set(read.Add(moved))
	finish()
	return testwait.Receive(t, "the held call to be answered", done)
}

// endsIn has c's grant end in after from now, a time the values the call starts with are still
// held at, so no read of them would see the end.
func (c bufferedCall) endsIn(after time.Duration) {
	ends := c.fake.Now().Add(after)
	connection := c.r.grants.connections[c.password]
	connection.Expires = &ends
	c.r.grants.setConnection(c.password, connection)
}

// heldRequest is a request of method to target with the headers given as name/value pairs, whose
// body bufferedCall.send sends.
func heldRequest(t *testing.T, method, target string, headers ...string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	return request
}

// refusedUnsent fails t unless got is the proxy's answer status with code, in words that hold
// words, and the service of r was sent nothing.
func refusedUnsent(t *testing.T, r *rig, got heldBodyAnswer, status int, code, words string) {
	t.Helper()
	if got.err != nil || got.status != status || got.code != code || !strings.Contains(got.body, words) {
		t.Fatalf("the held call was answered %d %s %q (%v); want %d %s naming %q", got.status, got.code, got.body, got.err, status, code, words)
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service was sent %+v; want nothing", seen)
	}
}

// TestABufferedCallSendsOnlyTheValuesReadAfterItsBody: each call whose body the proxy reads before
// anything of the call leaves is held to the values a read of its grant after that body releases,
// for as long as the command holds the body open: an AWS call the proxy signs, a private project's
// Slack post, a post with the Legion Slack bot token, a GitHub GraphQL call that names its account
// or its repository's id in its body, the create of a GitHub event subscription, a GitHub call an
// operation row checks, and an Azure token request. Each row holds the body, has the broker release
// other values, moves the clock past the ten minutes the first values are held for, and sends the
// rest.
//
// Each such call leaves with the refreshed values alone: the AWS stand-in verifies the signature
// with the refreshed key id and secret key, the Slack and GitHub services and the token endpoint get
// the refreshed token, and the owner lookups of a GraphQL call that names a repository by id and
// the Slack channel lookup of a post with the Legion Slack bot token are made with it too. A grant
// whose own end passes while the body is held refuses each call 407 GRANT_NOT_LIVE. A read after
// the body of another shape than the read the call was decided on - another type, another GitHub
// value, a private project's limit or the Legion Slack bot token gained - refuses the call 503
// GRANT_UNREADABLE, so the command makes it again; so does a refreshed key or token the call
// already carries, which the rules refuse, before any owner lookup, and a refreshed AWS key that
// lost the session token the call was prepared to carry. A refreshed AWS key with no key id refuses
// the call 403 NO_VALUE_RELEASED, as a new call is refused. None of those refusals sends the
// service anything. A grant made more permissive while the body is held lets the call go, as it
// lets a new one: the private project's limit gone, the Legion Slack bot token gone.
//
// The named reverts: proxy-held-body-not-read-again, which sends the values each call started
// with; proxy-held-body-past-grant-end, which reads no end of the grant after the body;
// proxy-held-body-type-unread and proxy-held-body-github-value-unread, which each leave one field
// of the shape unread; proxy-held-body-limit-gained-unread and
// proxy-held-body-channels-only-gained-unread, which each leave one restriction gained unread;
// proxy-held-body-changed-value-undecided, which decides no refreshed value;
// proxy-held-sign-failure-forbidden, which answers a key that lost its session token 403
// AWS_SIGNATURE, as a request that cannot be signed; proxy-held-body-slot-unread, which does not
// read the slot after the body; and proxy-held-post-old-channels, proxy-held-post-first-limit and
// proxy-held-post-first-channels-only, which each check a post by a part of the values it started
// with.
func TestABufferedCallSendsOnlyTheValuesReadAfterItsBody(t *testing.T) {
	const (
		tenMinutes = 10 * time.Minute
		iamBody    = "Action=CreateAccessKey&UserName=someone&Version=2010-05-08"
		statusPath = "/repos/cybermonklabs/legion/statuses/0123456789abcdef0123456789abcdef01234567"
		statusBody = `{"state":"success","context":"legion/full-suite","target_url":"https://example.test/job","description":"passed"}`
	)
	signedCall := func(t *testing.T, session bool, headers ...string) bufferedCall {
		t.Helper()
		fake := fakeClock()
		r := newRuledRig(t, awsRules(), Options{Clock: fake, Watch: time.Hour})
		awsGrant(r, session)
		r.answerWith(proxyrulestest.NewAWSStand(proxyrulestest.AWSOptions{KeyID: awsRefreshedKeyID, SecretKey: awsRefreshedSecret, Body: awsStandInAnswer}).Answer)
		request := awsRequest(t, http.MethodPost, "https://"+boundHost+"/", iamBody, "iam", session, append([]string{"Content-Type", slackForm}, headers...)...)
		return bufferedCall{
			r: r, fake: fake, client: r.client(awsKeyPlaceholder), request: request, body: iamBody,
			grantID: testGrantID, password: awsKeyPlaceholder,
			refreshed: map[string]requests.AirlockSecret{awsName: {Slots: map[string]string{
				requests.SlotAWSAccessKeyID: awsRefreshedKeyID, requests.SlotAWSSecretAccessKey: awsRefreshedSecret,
			}}},
			served: func(t *testing.T, got heldBodyAnswer, seen []seenRequest) {
				t.Helper()
				if got.status != http.StatusOK || got.body != awsStandInAnswer {
					t.Fatalf("the AWS call was answered %d %s %q; want 200 %q, the stand-in's word that the refreshed key signed it", got.status, got.code, got.body, awsStandInAnswer)
				}
				if len(seen) != 1 || seen[0].Body != iamBody || !strings.Contains(seen[0].Header.Get("Authorization"), "Credential="+awsRefreshedKeyID+"/") {
					t.Fatalf("the service was sent %+v; want the one call with its whole body, signed with the refreshed key id", seen)
				}
			},
		}
	}
	slackCall := func(t *testing.T, host, password string, start requests.AirlockSecret, lookups int, headers ...string) bufferedCall {
		t.Helper()
		const grantID = "grant-slack"
		fake := fakeClock()
		r := newServedRig(t, []string{slackAPIHost, slackFileHost}, slackRules(), Options{Clock: fake, Watch: time.Hour})
		answerLookups(r)
		grantSlack(r, password, grantID, start)
		refreshed := start
		refreshed.Slots = map[string]string{requests.SlotValue: slackRefreshedValue}
		post := postTo(channelA)
		request := heldRequest(t, http.MethodPost, "https://"+host+slackPostPath, append([]string{"Authorization", "Bearer " + password, "Content-Type", slackJSON}, headers...)...)
		return bufferedCall{
			r: r, fake: fake, client: r.client(password), request: request, body: post,
			grantID: grantID, password: password, refreshed: map[string]requests.AirlockSecret{slackName: refreshed},
			served: func(t *testing.T, got heldBodyAnswer, seen []seenRequest) {
				t.Helper()
				if got.status != http.StatusOK {
					t.Fatalf("the post was answered %d %s %q; want the service's 200", got.status, got.code, got.body)
				}
				posts, asked := 0, 0
				for _, s := range seen {
					if s.Header.Get("Authorization") != "Bearer "+slackRefreshedValue {
						t.Fatalf("the service was sent %s %s with Authorization %q; want the refreshed token", s.Method, s.Path, s.Header.Get("Authorization"))
					}
					switch {
					case s.Method == http.MethodGet && s.Path == slackLookupPath:
						asked++
					case s.Method == http.MethodPost && s.Path == slackPostPath && s.Body == post:
						posts++
					}
				}
				if posts != 1 || asked != lookups || len(seen) != lookups+1 {
					t.Fatalf("the service was sent %+v; want %d channel lookup(s) and the one post", seen, lookups)
				}
			},
		}
	}
	limited := requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: slackValue}, Limited: true, Channels: []string{channelA}}
	limitedPost := func(t *testing.T, headers ...string) bufferedCall {
		t.Helper()
		return slackCall(t, boundHost, limitedPlaceholder, limited, 0, headers...)
	}
	botPostLooking := func(t *testing.T, lookups int) bufferedCall {
		t.Helper()
		start := requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: slackValue}, ChannelsOnly: true}
		return slackCall(t, slackAPIHost, channelsOnlyPlaceholder, start, lookups)
	}
	botPost := func(t *testing.T) bufferedCall {
		t.Helper()
		return botPostLooking(t, 1)
	}
	gitHub := func(t *testing.T, subscriptions bool, path, body string, status, seen int, account string, accounts ...string) bufferedCall {
		t.Helper()
		fake := fakeClock()
		grants := newFakeGrants()
		o := Options{Clock: fake, Watch: time.Hour}
		if subscriptions {
			o.Grants = newSubscriptionGrants(grants)
		}
		stand := routedStand()
		stand.DistinctTokens = true
		rr := newRoutedRigWith(t, grants, o, stand, appGrant(routedApp, accounts...))
		values, _, err := grants.AirlockValues(t.Context(), testGrantID)
		if err != nil {
			t.Fatal(err)
		}
		refreshed := values[routedApp]
		refreshed.Slots = maps.Clone(refreshed.Slots)
		started := slices.Collect(maps.Values(refreshed.Slots))
		for _, named := range accounts {
			refreshed.Slots[requests.GitHubSlot(named)] = rr.stand.InstallationToken(named)
		}
		request := heldRequest(t, http.MethodPost, "https://"+boundHost+path, "Authorization", "token "+rr.holder(routedApp, accounts[0]), "Content-Type", "application/json")
		return bufferedCall{
			r: rr.rig, fake: fake, client: rr.client(rr.password), request: request, body: body,
			grantID: testGrantID, password: rr.password, refreshed: map[string]requests.AirlockSecret{routedApp: refreshed},
			served: func(t *testing.T, got heldBodyAnswer, sent []seenRequest) {
				t.Helper()
				if got.status != status {
					t.Fatalf("the call was answered %d %s %q; want GitHub's %d", got.status, got.code, got.body, status)
				}
				if len(sent) != seen {
					t.Fatalf("GitHub was sent %+v; want %d request(s)", sent, seen)
				}
				for _, s := range sent {
					for _, token := range started {
						if strings.Contains(s.Header.Get("Authorization"), token) {
							t.Fatalf("GitHub was sent %s %s with the token the call started with; want the refreshed tokens alone", s.Method, s.Path)
						}
					}
				}
				if want := "token " + refreshed.Slots[requests.GitHubSlot(account)]; sent[len(sent)-1].Header.Get("Authorization") != want {
					t.Fatalf("GitHub got the call with Authorization %q; want the refreshed token of %s", sent[len(sent)-1].Header.Get("Authorization"), account)
				}
			},
		}
	}
	gitHubByID := func(t *testing.T) bufferedCall {
		t.Helper()
		return gitHub(t, false, githubGraphQLPath, enqueueByID("PR_kwDOcT-zys4AAAAB"), http.StatusOK, 3, "beta", "acme", "beta")
	}
	graphQLByAccount := func(t *testing.T) bufferedCall {
		t.Helper()
		return gitHub(t, false, githubGraphQLPath, graphQL(`{repository(owner:"acme",name:"a"){id}}`, `{}`), http.StatusOK, 1, "acme", "acme")
	}
	statusPost := func(t *testing.T) bufferedCall {
		t.Helper()
		fake := fakeClock()
		rules := testRules()
		rules.Kinds[0].Allow = []proxyrules.Allow{
			{Method: http.MethodPost, PathPrefix: "/repos/cybermonklabs/legion/statuses/", Operation: proxyrules.OperationLegionFullSuiteStatus},
		}
		r := newRuledRig(t, rules, Options{GitHubAPIHost: boundHost, Clock: fake, Watch: time.Hour})
		start := requests.AirlockSecret{Type: "github-app", GitHubValue: "token", Slots: map[string]string{requests.SlotValue: workerValue}}
		r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: start})
		refreshed := start
		refreshed.Slots = map[string]string{requests.SlotValue: workerRefreshedValue}
		request := heldRequest(t, http.MethodPost, "https://"+boundHost+statusPath, "Authorization", "Bearer "+workerPlaceholder, "Content-Type", "application/json")
		return bufferedCall{
			r: r, fake: fake, client: r.client(workerPlaceholder), request: request, body: statusBody,
			grantID: testGrantID, password: workerPlaceholder, refreshed: map[string]requests.AirlockSecret{workerName: refreshed},
			served: func(t *testing.T, got heldBodyAnswer, seen []seenRequest) {
				t.Helper()
				if got.status != http.StatusOK {
					t.Fatalf("the status was answered %d %s %q; want the service's 200", got.status, got.code, got.body)
				}
				if len(seen) != 1 || seen[0].Body != statusBody || seen[0].Header.Get("Authorization") != "Bearer "+workerRefreshedValue {
					t.Fatalf("the service was sent %+v; want the one status, with the refreshed token", seen)
				}
			},
		}
	}
	azureTokenRequest := func(t *testing.T) bufferedCall {
		t.Helper()
		fake := fakeClock()
		r, _ := newAzureRig(t, Options{Clock: fake, Watch: time.Hour})
		r.answerWith(proxyrulestest.NewMicrosoftStand(proxyrulestest.MicrosoftOptions{
			Tokens: []string{azureRealAccess}, IDToken: azureRealIDToken, Assertion: azureRefreshedFederated, Lifetime: azureLifetime * time.Second,
		}).Answer)
		refreshed := requests.AirlockSecret{
			Type:  "azure-login",
			Slots: map[string]string{requests.SlotAzureFederated: azureRefreshedFederated},
			Azure: secrets.AzureLoginValue{TenantID: azureTenantID, ClientID: azureClientID},
		}
		request := heldRequest(t, http.MethodPost, "https://"+boundHost+azureTokenPath, "Content-Type", "application/x-www-form-urlencoded")
		return bufferedCall{
			r: r, fake: fake, client: r.client(azureFederatedPlaceholder), request: request, body: tokenForm(azureFederatedPlaceholder).Encode(),
			grantID: testGrantID, password: azureFederatedPlaceholder, refreshed: map[string]requests.AirlockSecret{azureName: refreshed},
			served: func(t *testing.T, got heldBodyAnswer, seen []seenRequest) {
				t.Helper()
				if got.status != http.StatusOK {
					t.Fatalf("the token request was answered %d %s %q; want 200 and the exchange's document", got.status, got.code, got.body)
				}
				placeholderTokenOf(t, got.body)
				if len(seen) != 1 || !strings.Contains(seen[0].Body, "client_assertion="+url.QueryEscape(azureRefreshedFederated)) || strings.Contains(seen[0].Body, azureRealFederated) {
					t.Fatalf("the token endpoint was sent %+v; want the one exchange, with the refreshed federated token as its assertion", seen)
				}
			},
		}
	}

	for _, path := range []struct {
		name string
		open func(t *testing.T) bufferedCall
	}{
		{"an AWS call the proxy signs", func(t *testing.T) bufferedCall { return signedCall(t, false) }},
		{"a private project's Slack post", func(t *testing.T) bufferedCall { return limitedPost(t) }},
		{"a post with the Legion Slack bot token", botPost},
		{"a GitHub GraphQL call that names its account", graphQLByAccount},
		{"a GitHub GraphQL call that names its repository by id", gitHubByID},
		{"the create of a GitHub event subscription", func(t *testing.T) bufferedCall {
			return gitHub(t, true, "/event-subscriptions", subscribe("https://github.com/acme/a/pull/2"), http.StatusCreated, 1, "acme", "acme")
		}},
		{"a GitHub call an operation row checks", statusPost},
		{"an Azure token request", azureTokenRequest},
	} {
		t.Run(path.name+" carries the values read after its body", func(t *testing.T) {
			c := path.open(t)
			got := c.send(t, c.refreshed, tenMinutes)
			if got.err != nil {
				t.Fatalf("the held call got no answer: %v", got.err)
			}
			c.served(t, got, c.r.requests())
		})
		t.Run(path.name+" is refused when its grant ends while its body is held", func(t *testing.T) {
			c := path.open(t)
			c.endsIn(5 * time.Minute)
			got := c.send(t, c.refreshed, 5*time.Minute)
			refusedUnsent(t, c.r, got, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		})
	}

	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a private project's post whose grant is no longer limited", func(t *testing.T) {
			c := limitedPost(t)
			refreshed := c.refreshed[slackName]
			refreshed.Limited, refreshed.Channels = false, nil
			c.served(t, c.send(t, map[string]requests.AirlockSecret{slackName: refreshed}, tenMinutes), c.r.requests())
		}},
		{"a post whose grant no longer serves the Legion Slack bot token", func(t *testing.T) {
			c := botPostLooking(t, 0)
			refreshed := c.refreshed[slackName]
			refreshed.ChannelsOnly = false
			c.served(t, c.send(t, map[string]requests.AirlockSecret{slackName: refreshed}, tenMinutes), c.r.requests())
		}},
	} {
		t.Run(row.name, row.run)
	}

	changed := func(t *testing.T, c bufferedCall, refreshed map[string]requests.AirlockSecret) {
		t.Helper()
		refusedUnsent(t, c.r, c.send(t, refreshed, tenMinutes), http.StatusServiceUnavailable, codeGrantUnreadable, credentialChangedWords)
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"an AWS key read after the body as a secret of another type", func(t *testing.T) {
			c := signedCall(t, false)
			refreshed := c.refreshed[awsName]
			refreshed.Type = "azure-login"
			changed(t, c, map[string]requests.AirlockSecret{awsName: refreshed})
		}},
		{"a GitHub App read after the body with another GitHub value", func(t *testing.T) {
			c := graphQLByAccount(t)
			refreshed := c.refreshed[routedApp]
			refreshed.GitHubValue = "token"
			changed(t, c, map[string]requests.AirlockSecret{routedApp: refreshed})
		}},
		{"a post with the Legion Slack bot token whose grant became limited", func(t *testing.T) {
			c := botPost(t)
			refreshed := c.refreshed[slackName]
			refreshed.Limited, refreshed.Channels = true, []string{channelA}
			changed(t, c, map[string]requests.AirlockSecret{slackName: refreshed})
		}},
		{"a private project's post whose grant came to serve the Legion Slack bot token", func(t *testing.T) {
			c := limitedPost(t)
			refreshed := c.refreshed[slackName]
			refreshed.ChannelsOnly = true
			changed(t, c, map[string]requests.AirlockSecret{slackName: refreshed})
		}},
		{"an AWS call that already carries the refreshed key id", func(t *testing.T) {
			c := signedCall(t, false, "X-Note", awsRefreshedKeyID)
			changed(t, c, c.refreshed)
		}},
		{"a private project's post that already carries the refreshed token", func(t *testing.T) {
			c := limitedPost(t, "X-Note", slackRefreshedValue)
			changed(t, c, c.refreshed)
		}},
		{"a GitHub GraphQL call that names its account and already carries the refreshed token", func(t *testing.T) {
			c := graphQLByAccount(t)
			c.request.Header.Set("X-Note", c.refreshed[routedApp].Slots[requests.GitHubSlot("acme")])
			changed(t, c, c.refreshed)
		}},
		{"a GitHub GraphQL call that names its repository by id and already carries a refreshed token", func(t *testing.T) {
			c := gitHubByID(t)
			c.request.Header.Set("X-Note", c.refreshed[routedApp].Slots[requests.GitHubSlot("beta")])
			changed(t, c, c.refreshed)
		}},
		{"an AWS call carrying a session token whose refreshed key has none", func(t *testing.T) {
			c := signedCall(t, true)
			changed(t, c, c.refreshed)
		}},
		{"an AWS call whose refreshed key has no key id", func(t *testing.T) {
			c := signedCall(t, false)
			got := c.send(t, map[string]requests.AirlockSecret{awsName: {Slots: map[string]string{requests.SlotAWSSecretAccessKey: awsRefreshedSecret}}}, tenMinutes)
			refusedUnsent(t, c.r, got, http.StatusForbidden, codeNoValue, noSlotValue(pair{name: awsName, slot: requests.SlotAWSAccessKeyID}))
		}},
	} {
		t.Run(row.name, row.run)
	}
}
