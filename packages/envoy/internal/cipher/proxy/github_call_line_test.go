// packages/envoy/internal/cipher/proxy/github_call_line_test.go
//
// The rows about what one carried GitHub call's line names beside its grant: the caller the proxy
// credential's user carries (cipheraddr.AirlockProxyUserFor: the session, the machine and the one
// gh invocation it ran for), the route the call took, and the rate-limit headers GitHub answered
// it with. The grant cannot name the session: a grant is its enrollment's, and every session of a
// box spends its enrollment's grant, so only the user the command's own client sends can say
// whose call it was. The user is self-asserted, which is enough for a count, and never refuses a
// call.
package proxy

import (
	"encoding/base64"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// callLineRules binds the rig's one name to the bound host in Authorization with no allow rule,
// so every GitHub path a row sends is carried (testRules' kind allows one path alone).
func callLineRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}
}

// TestCallLineNamesCallerAccountRouteAndRateHeaders: a routed grant's GET of acme/a on the GitHub
// API host, a page of it, sent through a proxy credential whose user is
// agent-secrets+S+M+I and carrying beta's placeholder, writes one call line naming S, M and I as
// session, machine and invocation, the account the path names (acme) and acme's installation,
// the route with the owner and the repository made placeholders and the query left out, and the
// rate resource, remaining and used GitHub answered with. The session is the proxy user's, never
// the grant's own (testSession): the enrollment's session is every session of its box. The named
// revert: proxy-call-line-session-from-grant.
func TestCallLineNamesCallerAccountRouteAndRateHeaders(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	const session, machine, invocation = "00000000-0000-4000-8000-000000000001", "devbox-1", "0123456789abcdef"
	client := rr.clientAs(rr.addr, cipheraddr.AirlockProxyUserFor(session, machine, invocation), rr.password)
	answer, body := rr.do(client, http.MethodGet, "https://"+boundHost+"/repos/acme/a?per_page=100&page=2", "", "Authorization", "token "+rr.holder(routedApp, "beta"))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the call answered %d %q; want 200", answer.StatusCode, body)
	}
	line := rr.logs.callsAtLeast(t, 1)[0]
	checkAccountLine(t, "a read of acme/a carrying beta's placeholder", line, routedApp, requests.GitHubSlot("acme"), "acme", "path", 7001)
	for name, want := range map[string]any{
		"session": session, "machine": machine, "invocation": invocation,
		"route": "/repos/{owner}/{repo}", "ratelimit_resource": "core",
	} {
		if got := line.fields[name]; got != want {
			t.Errorf("the call line's %s = %#v; want %#v (line %v)", name, got, want, line.fields)
		}
	}
	remaining, counted := line.fields["ratelimit_remaining"].(int64)
	used, _ := line.fields["ratelimit_used"].(int64)
	if !counted || used < 1 || remaining+used != 5000 {
		t.Errorf("the call line's ratelimit_remaining %v and ratelimit_used %v; want the stand's count of acme's calls, which sums to 5000", line.fields["ratelimit_remaining"], line.fields["ratelimit_used"])
	}
}

// TestOldUserStillWorks: a client that names the plain user agent-secrets, as every agent-secrets
// before the caller's user did, or any other user, is carried as it always was, and its line names
// no session, machine or invocation, rather than an empty one or the grant's. Its route is named
// all the same, with a run's number made a placeholder and the query left out, and of GitHub's
// rate headers the line names those the answer carried, here the resource alone.
func TestOldUserStillWorks(t *testing.T) {
	r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"X-Ratelimit-Resource": {"core"}}, `{}`))
	for i, user := range []string{cipheraddr.AirlockProxyUser, "agent", "agent-secrets+only-one-part"} {
		client := r.clientAs(r.addr, user, workerPlaceholder)
		answer, body := r.get(client, "https://"+boundHost+"/repos/acme/a/actions/runs/9/jobs?per_page=100&page=2", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("user %q: the call answered %d %q; want 200", user, answer.StatusCode, body)
		}
		line := r.logs.callsAtLeast(t, i+1)[i]
		for _, name := range []string{"session", "machine", "invocation", "ratelimit_remaining", "ratelimit_used"} {
			if got, named := line.fields[name]; named {
				t.Errorf("user %q: the call line names %s=%#v; want no such field", user, name, got)
			}
		}
		for name, want := range map[string]any{"route": "/repos/{owner}/{repo}/actions/runs/{id}/jobs", "ratelimit_resource": "core"} {
			if got := line.fields[name]; got != want {
				t.Errorf("user %q: the call line's %s = %#v; want %#v", user, name, got, want)
			}
		}
	}
}

// TestAGraphQLCallOfAGrantWithNoServesNamesItsRoute: a GraphQL call under a name of no serves,
// which no chooser reads, is named by its operation and field all the same, from the one parse the
// proxy makes of the body, and the body reaches the service byte for byte. The named revert:
// proxy-call-line-graphql-route-unread.
func TestAGraphQLCallOfAGrantWithNoServesNamesItsRoute(t *testing.T) {
	r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"X-Ratelimit-Resource": {"graphql"}}, `{"data":{}}`))
	const document = `{"query":"query { viewer { login } }"}`
	answer, body := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+"/graphql", document, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the call answered %d %q; want 200", answer.StatusCode, body)
	}
	if sent := r.requests(); len(sent) != 1 || sent[0].Body != document {
		t.Fatalf("the service was sent %+v; want the one body as written", sent)
	}
	if got := r.logs.callsAtLeast(t, 1)[0].fields["route"]; got != "graphql query viewer" {
		t.Errorf("the call line's route = %#v; want graphql query viewer", got)
	}
}

// TestTheCallLineOfAnAnswerTheChooserMadeNamesItsRoute: a routed node read whose owner lookup
// GitHub answers 401 (every token of the stand ended) is answered 502 by the chooser and sent
// nowhere (TestAnOwnerLookupGitHubDidNotAnswerIsNoUnknownRepository), and its call line names its
// route all the same.
func TestTheCallLineOfAnAnswerTheChooserMadeNamesItsRoute(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*"}, "acme"))
	rr.stand.EndTokens()
	read := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`)
	if answer, body := rr.call(http.MethodPost, "/graphql", read, rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusBadGateway {
		t.Fatalf("the node read answered %d %q; want the chooser's 502", answer.StatusCode, body)
	}
	// The call's line names its route though the chooser answered it: every call line of a call to
	// the GitHub API host does (callFields).
	if got := rr.logs.callsAtLeast(t, 1)[0].fields["route"]; got != "graphql query node" {
		t.Errorf("the 502's call line names the route %#v; want graphql query node", got)
	}
}

// TestAnOwnerLookupLineNamesItsCallerRouteAndRate: an owner lookup the chooser sends for a call
// (TestAnOwnerLookupWritesItsOwnCallLine) is a call GitHub counts as it counts the call itself,
// so its line names what the call's line names of it: the caller the proxy user names, the route
// /repositories/{id}, and the rate resource, remaining and used GitHub answered the lookup with.
// Here acme's lookup of beta's pull request, answered 404, then beta's, answered 200, sent for an
// enqueue through a proxy user naming S, M and I. The named revert:
// proxy-owner-lookup-line-callerless.
func TestAnOwnerLookupLineNamesItsCallerRouteAndRate(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	const session, machine, invocation = "lookup-session", "lookup-machine", "0123456789abcdef"
	client := rr.clientAs(rr.addr, cipheraddr.AirlockProxyUserFor(session, machine, invocation), rr.password)
	enqueue := enqueueByID(proxyrulestest.GitHubNodeID("PR", 1415231272, 4))
	if answer, body := rr.do(client, http.MethodPost, "https://"+boundHost+"/graphql", enqueue, "Authorization", "token "+rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the enqueue answered %d %q; want 200", answer.StatusCode, body)
	}
	for i, lookup := range rr.logs.ownerLookupsAtLeast(t, 2)[:2] {
		for name, want := range map[string]any{
			"session": session, "machine": machine, "invocation": invocation,
			"route": "/repositories/{id}", "ratelimit_resource": "core",
		} {
			if got := lookup.fields[name]; got != want {
				t.Errorf("owner lookup %d's %s = %#v; want %#v (line %v)", i, name, got, want, lookup.fields)
			}
		}
		remaining, counted := lookup.fields["ratelimit_remaining"].(int64)
		used, _ := lookup.fields["ratelimit_used"].(int64)
		if !counted || used < 1 || remaining+used != 5000 {
			t.Errorf("owner lookup %d's ratelimit_remaining %v and ratelimit_used %v; want the stand's count of its installation's calls, which sums to 5000", i, lookup.fields["ratelimit_remaining"], lookup.fields["ratelimit_used"])
		}
	}
}

// TestANodesLookupLineNamesItsCallerRouteAndRate: the nodes(ids:) read the chooser sends under a
// stored token for its write (TestAStoredTokenSendsAGraphQLMutationOnlyInsideItsServes) is a call
// GitHub counts too, so its owner_lookup line names the caller the proxy user names, the route
// graphql, method POST, path /graphql, and the rate resource, remaining and used GitHub answered
// the read with, as an owner lookup's line does; the comment's own line names its route. Here a
// comment on upstream/u's pull request through a proxy user naming S, M and I. The named revert:
// proxy-owner-nodes-lookup-rateless.
func TestANodesLookupLineNamesItsCallerRouteAndRate(t *testing.T) {
	rr := tokenGrantRig(t)
	const session, machine, invocation = "nodes-session", "nodes-machine", "0123456789abcdef"
	client := rr.clientAs(rr.addr, cipheraddr.AirlockProxyUserFor(session, machine, invocation), rr.password)
	comment := graphQL(`mutation($id:ID!){addComment(input:{subjectId:$id,body:"x"}){clientMutationId}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 303, 1)+`"}`)
	answer, body := rr.do(client, http.MethodPost, "https://"+boundHost+"/graphql", comment, "Authorization", "token "+rr.holder(routedPublic, ""))
	if strings.HasPrefix(body, "airlock:") {
		t.Fatalf("the comment answered %d %s; want it carried to GitHub", answer.StatusCode, body)
	}
	var nodes []logLine
	for _, line := range rr.logs.ownerLookups() {
		if _, named := line.fields["node_ids"]; named {
			nodes = append(nodes, line)
		}
	}
	if len(nodes) != 1 {
		t.Fatalf("%d nodes(ids:) lookup lines; want 1: %v", len(nodes), rr.logs.ownerLookups())
	}
	line := nodes[0]
	for name, want := range map[string]any{
		"session": session, "machine": machine, "invocation": invocation,
		"route": "graphql", "method": http.MethodPost, "path": "/graphql", "ratelimit_resource": "graphql",
	} {
		if got := line.fields[name]; got != want {
			t.Errorf("the nodes(ids:) lookup line's %s = %#v; want %#v (line %v)", name, got, want, line.fields)
		}
	}
	remaining, counted := line.fields["ratelimit_remaining"].(int64)
	used, _ := line.fields["ratelimit_used"].(int64)
	if !counted || used < 1 || remaining+used != 5000 {
		t.Errorf("the nodes(ids:) lookup line's ratelimit_remaining %v and ratelimit_used %v; want the stand's count, which sums to 5000", line.fields["ratelimit_remaining"], line.fields["ratelimit_used"])
	}
	calls := rr.logs.callsAtLeast(t, 1)
	if got := calls[len(calls)-1].fields["route"]; got != "graphql mutation addComment" {
		t.Errorf("the comment's own line names the route %#v; want graphql mutation addComment", got)
	}
}

// TestARefusalLineNamesTheCallersSession: a call the chooser refuses on a decrypted connection, a
// routed grant's {viewer{login}} that names no account, writes its refusal line with the session,
// the machine and the invocation the proxy user names, the session in place of the enrollment's;
// a client naming the plain user gets the enrollment's session and no machine or invocation. The
// named revert: proxy-refusal-line-session-from-grant.
func TestARefusalLineNamesTheCallersSession(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	const session, machine, invocation = "refused-session", "refused-machine", "fedcba9876543210"
	for _, row := range []struct {
		user string
		want map[string]any
	}{
		{cipheraddr.AirlockProxyUserFor(session, machine, invocation), map[string]any{"session": session, "machine": machine, "invocation": invocation}},
		{"agent", map[string]any{"session": testSession, "machine": nil, "invocation": nil}},
	} {
		client := rr.clientAs(rr.addr, row.user, rr.password)
		answer, body := rr.do(client, http.MethodPost, "https://"+boundHost+"/graphql", `{"query":"{viewer{login}}"}`, "Authorization", "token "+rr.holder(routedApp, "acme"))
		checkRefused(t, rr.rig, "{viewer{login}} as "+row.user, answer, body, http.StatusBadRequest, refusedUnnamed)
		records := rr.logs.refusals()
		fields := records[len(records)-1].fields
		for name, want := range row.want {
			if got := fields[name]; got != want {
				t.Errorf("user %q: the refusal line's %s = %#v; want %#v: %v", row.user, name, got, want, fields)
			}
		}
	}
}

// TestARefusalOfTheProxyPortNamesTheProxyUsersCaller: a refusal the proxy port writes before any
// connection is decrypted names the session, the machine and the invocation the proxy user names,
// the session in place of the one the ended grant's row or the grant's enrollment names, as a
// refusal on a decrypted connection does (refusalFields): the grant read of a CONNECT whose grant
// its session revoked (serveProxy), a CONNECT whose target names no port (serveConnect), and
// plain http to the bound host (servePlain). The named revert: build any of those refusals' calls
// without the user; its row then names the grant's session, or none, and no machine or
// invocation.
func TestARefusalOfTheProxyPortNamesTheProxyUsersCaller(t *testing.T) {
	const session, machine, invocation = "refused-session", "refused-machine", "0123456789abcdef"
	user := cipheraddr.AirlockProxyUserFor(session, machine, invocation)
	credential := "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+workerPlaceholder)) + "\r\n"
	revoked := &requests.EndedGrant{GrantID: "grant-revoked", SessionID: "revoked-session", RuntimeID: "revoked-runtime",
		Why: requests.GrantRevoked, At: time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)}
	for _, row := range []struct {
		name, code string
		status     int
		drive      func(t *testing.T, r *rig) proxyAnswer
	}{
		{"a CONNECT of a placeholder whose grant its session revoked", codeGrantNotLive, http.StatusProxyAuthRequired, func(t *testing.T, r *rig) proxyAnswer {
			r.grants.refuseConnection(workerPlaceholder, revoked)
			return connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), credential)
		}},
		{"a CONNECT whose target names no port", codeConnectTarget, http.StatusBadRequest, func(t *testing.T, r *rig) proxyAnswer {
			return connectAnswer(t, r, net.JoinHostPort(boundHost, "0"), credential)
		}},
		{"plain http to the bound host", codePlainHTTP, http.StatusForbidden, func(t *testing.T, r *rig) proxyAnswer {
			return answeredBy(r.get(r.clientAs(r.addr, user, workerPlaceholder), "http://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			got := row.drive(t, r)
			if got.status != row.status {
				t.Fatalf("the refusal answered %d %q; want %d", got.status, got.body, row.status)
			}
			records := linesNaming(r.logs.refusals(), got.id())
			if len(records) != 1 {
				t.Fatalf("the refusal wrote %d records naming its answer id; want 1: %v", len(records), r.logs.refusals())
			}
			fields := records[0].fields
			if fields["code"] != row.code {
				t.Errorf("the record's code is %v; want %s: %v", fields["code"], row.code, fields)
			}
			for name, want := range map[string]string{"session": session, "machine": machine, "invocation": invocation} {
				if fields[name] != want {
					t.Errorf("the record's %s is %#v; want %q, the proxy user's: %v", name, fields[name], want, fields)
				}
			}
		})
	}
}

// TestARoutedCallLineNamesItsAccountInstallationAndGraphQLRoute: a routed grant's calls, sent
// through a proxy user naming their caller, each write one line naming the caller, the account the
// chooser read and its installation, and the route: a REST read of acme/a under acme's installation,
// and a GraphQL enqueue that names beta/b's pull request by node id alone under beta's, whose route
// is the mutation's operation and field, read from the one parse the chooser read too. The named
// revert: proxy-call-line-graphql-route-unread, which names every GraphQL call "graphql".
func TestARoutedCallLineNamesItsAccountInstallationAndGraphQLRoute(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	client := rr.clientAs(rr.addr, cipheraddr.AirlockProxyUserFor("routed-session", "routed-machine", "0123456789abcdef"), rr.password)
	held := rr.holder(routedApp, "acme")
	for i, row := range []struct {
		what, method, path, body, account, source, route string
		installation                                     int64
	}{
		{"a REST read of acme/a", http.MethodGet, "/repos/acme/a", "", "acme", "path", "/repos/{owner}/{repo}", 7001},
		{"an enqueue of beta/b's pull request by node id", http.MethodPost, "/graphql", enqueueByID(proxyrulestest.GitHubNodeID("PR", 1415231272, 4)), "beta", "node-id", "graphql mutation enqueuePullRequest", 7002},
	} {
		answer, body := rr.do(client, row.method, "https://"+boundHost+row.path, row.body, "Authorization", "token "+held)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d %s; want 200", row.what, answer.StatusCode, body)
		}
		line := rr.logs.callsAtLeast(t, i+1)[i]
		checkAccountLine(t, row.what, line, routedApp, requests.GitHubSlot(row.account), row.account, row.source, row.installation)
		for name, want := range map[string]any{"session": "routed-session", "machine": "routed-machine", "invocation": "0123456789abcdef", "route": row.route} {
			if got := line.fields[name]; got != want {
				t.Errorf("%s: the call line's %s = %#v; want %#v", row.what, name, got, want)
			}
		}
	}
}
