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
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// lineField is one field of a logged line, nil where the line has none.
func lineField(line logLine, name string) any {
	return line.fields[name]
}

// callLineRules binds the rig's one name to the bound host in Authorization with no allow rule,
// so every GitHub path a row sends is carried (testRules' kind allows one path alone).
func callLineRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}
}

// TestCallLineNamesCallerAccountRouteAndRateHeaders: a GET of a run's jobs on the GitHub API
// host, sent through a proxy credential whose user is agent-secrets+S+M+I, writes one call line
// naming S, M and I as session, machine and invocation, the route with the owner, the repository
// and the run's number made placeholders, and the three x-ratelimit-* headers the service
// answered with. The session is the proxy user's, never the grant's own (testSession): the
// enrollment's session is every session of its box. The named revert:
// proxy-call-line-session-from-grant.
func TestCallLineNamesCallerAccountRouteAndRateHeaders(t *testing.T) {
	r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
	const session, machine, invocation = "01a27705-325e-7510-9ec9-632176d63b37", "sami-devbox", "0123456789abcdef"
	if session == testSession {
		t.Fatal("the row's session is the grant's own, so it could not tell the two apart")
	}
	user := cipheraddr.AirlockProxyUserFor(session, machine, invocation)
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{
		"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {"14000"}, "X-Ratelimit-Used": {"1000"},
	}, `{"jobs":[]}`))
	client := r.clientAs(r.addr, user, workerPlaceholder)
	answer, body := r.get(client, "https://"+boundHost+"/repos/acme/a/actions/runs/9/jobs", "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the call answered %d %q; want 200", answer.StatusCode, body)
	}
	line := r.logs.callsAtLeast(t, 1)[0]
	for name, want := range map[string]any{
		"session": session, "machine": machine, "invocation": invocation,
		"route":              "/repos/{owner}/{repo}/actions/runs/{id}/jobs",
		"ratelimit_resource": "core", "ratelimit_remaining": int64(14000), "ratelimit_used": int64(1000),
	} {
		if got := lineField(line, name); got != want {
			t.Errorf("the call line's %s = %#v; want %#v (line %v)", name, got, want, line.fields)
		}
	}
}

// TestOldUserStillWorks: a client that names the plain user agent-secrets, as every agent-secrets
// before the caller's user did, or any other user, is carried as it always was, and its line names
// no session, machine or invocation, rather than an empty one or the grant's. Its route and rate
// headers are named all the same.
func TestOldUserStillWorks(t *testing.T) {
	r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"X-Ratelimit-Resource": {"core"}}, `{}`))
	for i, user := range []string{cipheraddr.AirlockProxyUser, "agent", "agent-secrets+only-one-part"} {
		client := r.clientAs(r.addr, user, workerPlaceholder)
		answer, body := r.get(client, "https://"+boundHost+"/repos/acme/a", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("user %q: the call answered %d %q; want 200", user, answer.StatusCode, body)
		}
		line := r.logs.callsAtLeast(t, i+1)[i]
		for _, name := range []string{"session", "machine", "invocation"} {
			if got, named := line.fields[name]; named {
				t.Errorf("user %q: the call line names %s=%#v; want no such field", user, name, got)
			}
		}
		if got := lineField(line, "route"); got != "/repos/{owner}/{repo}" {
			t.Errorf("user %q: the call line's route = %#v; want /repos/{owner}/{repo}", user, got)
		}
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
			if got := lineField(line, name); got != want {
				t.Errorf("%s: the call line's %s = %#v; want %#v", row.what, name, got, want)
			}
		}
	}
}
