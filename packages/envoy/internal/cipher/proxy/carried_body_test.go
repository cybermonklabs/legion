package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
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
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	request := c.request.WithContext(ctx)
	request.Body, request.GetBody, request.ContentLength = body, nil, int64(len(c.body))
	return &heldCall{cancel: cancel, done: sendInBackground(c.r.client(c.password), request)}
}

// startAllButLast is start with all of the body sent but its last byte, and the function that sends
// that byte.
func (c grantedCall) startAllButLast(t *testing.T) (*heldCall, func()) {
	t.Helper()
	body, rest := io.Pipe()
	t.Cleanup(func() { rest.Close() })
	call := c.start(t, body)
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
// the slot of that account leaves the call. The call is checked against that reading once its body
// names the slot, with no wait for the next read: it is ended then, once, for the slot, and nothing
// of it reaches GitHub.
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
	c.endedByTheWatch(t, "the call once its body named the withdrawn slot", call, http.StatusForbidden, codeNoValue, noSlotValue(pair{name: routedApp, slot: acme}), 0)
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

type bufferedOutputFunc func(*http.Request) (*http.Response, error)

func (f bufferedOutputFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type bodyReadFunc struct {
	io.Reader
	firstRead func()
}

func (b *bodyReadFunc) Read(p []byte) (int, error) {
	if b.firstRead != nil {
		b.firstRead()
		b.firstRead = nil
	}
	return b.Reader.Read(p)
}

func TestBufferedCallsUseRefreshedCredentials(t *testing.T) {
	const credentialA = "fixture-credential-a-0001"
	const credentialB = "fixture-credential-b-0002"
	for _, mode := range []string{"AWS", "Slack"} {
		t.Run(mode, func(t *testing.T) {
			grants := newFakeGrants()
			r := &rig{grants: grants}
			var req *http.Request
			var name, password string
			const body = `{"channel":"C0ALLOWED1","text":"hello"}`
			a, b := requests.AirlockSecret{}, requests.AirlockSecret{}
			switch mode {
			case "AWS":
				grants.setRules(awsRules())
				awsGrant(r, true)
				name, password = awsName, awsKeyPlaceholder
				a.Slots = map[string]string{requests.SlotAWSAccessKeyID: credentialA, requests.SlotAWSSecretAccessKey: credentialA, requests.SlotAWSSessionToken: credentialA}
				b.Slots = map[string]string{requests.SlotAWSAccessKeyID: credentialB, requests.SlotAWSSecretAccessKey: credentialB, requests.SlotAWSSessionToken: credentialB}
				req = awsRequest(t, http.MethodPost, "https://"+boundHost+"/", body, "execute-api", true)
			case "Slack":
				grants.setRules(slackRules())
				name, password = slackName, limitedPlaceholder
				a = requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: credentialA}, Limited: true, Channels: []string{channelA}}
				b = requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: credentialB}, Limited: true, Channels: []string{channelA}}
				grantSlack(r, password, testGrantID, a)
				post := jsonPost(body)
				var err error
				req, err = http.NewRequest(post.method, "https://"+boundHost+post.path, strings.NewReader(post.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", slackJSON)
				req.Header.Set("Authorization", "Bearer "+password)
			}
			grants.setValues(testGrantID, map[string]requests.AirlockSecret{name: a})
			req.Body = io.NopCloser(&bodyReadFunc{Reader: req.Body, firstRead: func() {
				grants.setValues(testGrantID, map[string]requests.AirlockSecret{name: b})
				grants.setPolicyVersion("policy-v2")
			}})
			req.GetBody = nil
			req.TLS = &tls.ConnectionState{ServerName: boundHost}
			s := New(Options{Grants: grants})
			s.upstream = &http.Transport{}
			var seen http.Header
			var seenBody string
			s.upstream.RegisterProtocol("https", bufferedOutputFunc(func(out *http.Request) (*http.Response, error) {
				seen = out.Header.Clone()
				data, err := io.ReadAll(out.Body)
				out.Body.Close()
				seenBody = string(data)
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody, Request: out}, err
			}))
			s.upstream.DialContext = func(context.Context, string, string) (net.Conn, error) {
				return nil, fmt.Errorf("buffered output must stay in process")
			}
			ctx := context.WithValue(t.Context(), connKey{}, connInfo{host: boundHost, target: boundHost + ":443", port: 443, password: password})
			reply := httptest.NewRecorder()
			s.record(http.StatusOK, s.serveBound).ServeHTTP(reply, req.WithContext(ctx))
			if reply.Code != http.StatusNoContent || seen == nil || seenBody != body {
				t.Fatalf("buffered request returned status %d or did not preserve its body", reply.Code)
			}
			grants.mu.Lock()
			reads := grants.valueCalls[testGrantID]
			grants.mu.Unlock()
			if reads != 2 {
				t.Fatalf("read %d credential states, want 2", reads)
			}
			got := seen.Get("Authorization")
			if mode == "AWS" {
				if !strings.Contains(got, "Credential="+credentialB+"/") || seen.Get("X-Amz-Security-Token") != credentialB {
					t.Fatal("AWS prepared the buffered request without refreshed credential B")
				}
			} else if got != "Bearer "+credentialB {
				t.Fatal("Slack prepared the buffered request without refreshed credential B")
			}
		})
	}
}
