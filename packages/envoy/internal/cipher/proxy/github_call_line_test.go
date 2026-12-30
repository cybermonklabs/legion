package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// callLineRules binds the rig's one name to the bound host in Authorization with no allow rule,
// so every GitHub path a row sends is carried (testRules' kind allows one path alone).
func callLineRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}
}

func TestEachAirlockGitHubResponseHasOneDisposition(t *testing.T) {
	const start = "/repos/acme/a"
	const next = "/repos/acme/b"
	const before = int64(40)
	type response struct {
		path, body, location string
		status               int
		used                 int64
		class, nonRate       string
		gap                  bool
	}
	for _, row := range []struct {
		name, method, payload string
		conditional           bool
		hops                  []response
	}{
		{"redirect", http.MethodGet, "", false, []response{
			{path: start, status: http.StatusFound, location: next, used: 41},
			{path: next, status: http.StatusOK, body: `{}`, used: 42},
		}},
		{"undecodable refusal", http.MethodGet, "", false, []response{
			{path: start, status: http.StatusForbidden, body: `{"message":`, used: 41, class: "unclassified", gap: true},
		}},
		{"decoded permission refusal", http.MethodGet, "", false, []response{
			{path: start, status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`, used: 41, nonRate: "permission"},
		}},
		{"conditional response", http.MethodGet, "", true, []response{
			{path: start, status: http.StatusNotModified, used: 40},
		}},
		{"write response", http.MethodPost, `{"title":"fixture"}`, false, []response{
			{path: start, status: http.StatusCreated, body: `{}`, used: 41},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
			r.useGitHubAppGrant()
			r.answerWith(func(w http.ResponseWriter, _ *http.Request, got proxyrulestest.Request) bool {
				for _, hop := range row.hops {
					if got.Path != hop.path {
						continue
					}
					w.Header().Set("X-RateLimit-Resource", "core")
					w.Header().Set("X-RateLimit-Used", strconv.FormatInt(hop.used, 10))
					w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(5000-hop.used, 10))
					if hop.location != "" {
						w.Header().Set("Location", hop.location)
					}
					w.WriteHeader(hop.status)
					if hop.body != "" {
						_, _ = io.WriteString(w, hop.body)
					}
					return true
				}
				t.Errorf("unexpected upstream request %s %s", got.Method, got.Path)
				w.WriteHeader(http.StatusInternalServerError)
				return true
			})
			headers := []string{"Authorization", "Bearer " + workerPlaceholder}
			if row.conditional {
				headers = append(headers, "If-None-Match", `"fixture"`)
			}
			answer, body := r.do(r.client(workerPlaceholder), row.method, "https://"+boundHost+start, row.payload, headers...)
			last := row.hops[len(row.hops)-1]
			if answer.StatusCode != last.status || body != last.body {
				t.Fatalf("caller received %d %q; want %d %q", answer.StatusCode, body, last.status, last.body)
			}
			if err := r.proxy.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			sent, lines := r.requests(), r.logs.calls()
			if len(sent) != len(row.hops) || len(lines) != len(sent) || len(r.logs.refusals()) != 0 || len(r.logs.ownerLookups()) != 0 {
				t.Fatalf("GitHub requests=%d, carried dispositions=%d, broker refusals=%d, owner lookups=%d; want %d requests and one disposition per response",
					len(sent), len(lines), len(r.logs.refusals()), len(r.logs.ownerLookups()), len(row.hops))
			}
			byStatus := make(map[int64]map[string]any, len(lines))
			for _, line := range lines {
				status, ok := line.fields["upstream_status"].(int64)
				if !ok || byStatus[status] != nil {
					t.Fatalf("missing or duplicate upstream status in disposition %v", line.fields)
				}
				byStatus[status] = line.fields
			}
			previous := before
			for index, hop := range row.hops {
				request := sent[index]
				if request.Path != hop.path || request.Method != row.method || request.Body != row.payload ||
					request.Header.Get("Authorization") != "Bearer "+githubAcmeToken {
					t.Errorf("upstream request %d = %s %s with body %q; want %s %s with body %q and the installation credential",
						index+1, request.Method, request.Path, request.Body, row.method, hop.path, row.payload)
				}
				fields := byStatus[int64(hop.status)]
				used, ok := fields["ratelimit_used"].(int64)
				if !ok || used != hop.used {
					t.Errorf("GitHub status %d used=%v; want %d", hop.status, fields["ratelimit_used"], hop.used)
				} else {
					t.Logf("%s %s status=%d charged=%d total=1", row.method, hop.path, hop.status, used-previous)
				}
				previous = hop.used
				if at, ok := fields["observed_timestamp_seconds"].(int64); !ok || at <= 0 {
					t.Errorf("GitHub status %d has no header-arrival timestamp: %v", hop.status, fields)
				}
				if got, named := fields["class"]; named != (hop.class != "") || named && got != hop.class {
					t.Errorf("GitHub status %d class=%v; want %q", hop.status, got, hop.class)
				}
				if got, named := fields["non_rate_refusal"]; named != (hop.nonRate != "") || named && got != hop.nonRate {
					t.Errorf("GitHub status %d non_rate_refusal=%v; want %q", hop.status, got, hop.nonRate)
				}
				if got, named := fields["inspection_gap"]; named != hop.gap || named && got != true {
					t.Errorf("GitHub status %d inspection_gap=%v; want %t", hop.status, got, hop.gap)
				}
			}
		})
	}
}

// TestCallLineNamesCallerAccountRouteAndRateHeaders: a bound App's GET of acme/a on the GitHub
// API host, a page of it, sent through a proxy credential whose user is
// agent-secrets+S+M+I and carrying beta's placeholder, writes one call line naming S, M and I as
// session, machine and invocation, the account the path names (acme) and acme's installation,
// the route with the owner and the repository made placeholders and the query left out, and the
// rate resource, remaining and used GitHub answered with. The session is the proxy user's, never
// the grant's own (testSession): the enrollment's session is every session of its box. The named
// revert: proxy-call-line-session-from-grant.
func TestCallLineNamesCallerAccountRouteAndRateHeaders(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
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

func TestRESTCommitCallLineNamesTheTemplate(t *testing.T) {
	for _, row := range []struct {
		name, head, route string
	}{
		{"SHA-1", strings.Repeat("a", 40), "/repos/{owner}/{repo}/commits/{sha}/check-runs"},
		{"SHA-256", strings.Repeat("a", 64), "/repos/{owner}/{repo}/commits/{sha}/check-runs"},
		{"malformed neighbor", strings.Repeat("a", 63), "/repos/{owner}/{repo}/commits/" + strings.Repeat("a", 63) + "/check-runs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
			r.answerWith(conditionalAnswer(http.StatusOK, http.Header{}, `{}`))
			path := "/repos/acme/a/commits/" + row.head + "/check-runs"
			answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+path, "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != http.StatusOK {
				t.Fatalf("the call answered %d %q; want 200", answer.StatusCode, body)
			}
			if got := r.logs.callsAtLeast(t, 1)[0].fields["route"]; got != row.route {
				t.Errorf("the call line's route = %#v; want %q", got, row.route)
			}
		})
	}
}

// TestOldUserStillWorks: a client using the default agent-secrets user or any other
// unattributed user is carried as before. Its call line omits the session, machine and
// invocation. The route still templates the run number and omits the query, and GitHub's
// answer supplies the rate resource.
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

// The stored-token call line names the operation both when the policy reads the body and
// when the proxy observes it in flight. The body reaches GitHub unchanged in both cases.
func TestAGraphQLCallWithoutAppBindingNamesItsRoute(t *testing.T) {
	for _, row := range []struct {
		name  string
		allow []proxyrules.Allow
	}{
		{name: "streamed"},
		{name: "read by policy", allow: []proxyrules.Allow{
			{Method: http.MethodPost, PathPrefix: "/graphql", Operation: proxyrules.OperationQuery},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rules := callLineRules()
			rules.Kinds[0].Allow = row.allow
			r := newRuledRig(t, rules, Options{GitHubAPIHost: boundHost})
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
		})
	}
}

// A bound App's owner lookup can fail with 401: the proxy's own 502 line still names the route
// of the GraphQL call that did not reach GitHub.
func TestTheCallLineOfAnAnswerTheChooserMadeNamesItsRoute(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	rr.stand.EndTokens()
	read := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`)
	if answer, body := rr.call(http.MethodPost, "/graphql", read, rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusBadGateway {
		t.Fatalf("the node read answered %d %q; want the chooser's 502", answer.StatusCode, body)
	}
	if got := rr.logs.callsAtLeast(t, 1)[0].fields["route"]; got != "graphql query node" {
		t.Errorf("the 502's call line names the route %#v; want graphql query node", got)
	}
}

// TestAnOwnerLookupLineNamesItsCallerRouteAndRate: an owner lookup the chooser sends for a call
// (TestNodeIDOnlyMutationGoesToTheNodesInstallation) is a call GitHub counts as it counts the call itself,
// so its line names what the call's line names of it: the caller the proxy user names, the route
// /repositories/{id}, and the rate resource, remaining and used GitHub answered the lookup with.
// Here acme's lookup of beta's pull request, answered 404, then beta's, answered 200, sent for an
// enqueue through a proxy user naming S, M and I. The named revert:
// proxy-owner-lookup-line-callerless.
func TestAnOwnerLookupLineNamesItsCallerRouteAndRate(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	const session, machine, invocation = "lookup-session", "lookup-machine", "0123456789abcdef"
	client := rr.clientAs(rr.addr, cipheraddr.AirlockProxyUserFor(session, machine, invocation), rr.password)
	enqueue := enqueueByID(proxyrulestest.GitHubNodeID("PR", 1900000202, 4))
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

// TestAnOwnerLookupGitHubRefusesForRateNamesTheClass: an owner lookup GitHub refuses for a
// secondary rate limit, a 403 with requests remaining, names class secondary on its line, and the
// lookup GitHub answers names none. Here acme's lookup of beta's pull request is refused and beta's
// is answered, so the enqueue goes on. The named revert: proxy-call-line-names-no-refusal-class.
func TestAnOwnerLookupGitHubRefusesForRateNamesTheClass(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	var refused atomic.Bool
	rr.answerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		if strings.HasPrefix(seen.Path, "/repositories/") && refused.CompareAndSwap(false, true) {
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Remaining", "4000")
			w.Header().Set("X-RateLimit-Used", "1000")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
			return true
		}
		return rr.stand.Answer(w, request, seen)
	})
	enqueue := enqueueByID(proxyrulestest.GitHubNodeID("PR", 1900000202, 4))
	if answer, body := rr.call(http.MethodPost, "/graphql", enqueue, rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the enqueue answered %d %q; want 200", answer.StatusCode, body)
	}
	lookups := rr.logs.ownerLookupsAtLeast(t, 2)[:2]
	if got := lookups[0].fields["class"]; lookups[0].fields["upstream_status"] != int64(http.StatusForbidden) || got != "secondary" {
		t.Errorf("the refused lookup's line names upstream_status %#v and class %#v; want 403 and secondary (line %v)", lookups[0].fields["upstream_status"], got, lookups[0].fields)
	}
	if got, named := lookups[1].fields["class"]; named {
		t.Errorf("the answered lookup's line names class %#v; want none", got)
	}
}

// A stored token sends its mutation directly, without a separate nodes lookup.
func TestAStoredTokenMutationNamesItsCallerRouteAndRate(t *testing.T) {
	r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{
		"X-Ratelimit-Resource": {"graphql"}, "X-Ratelimit-Remaining": {"4999"}, "X-Ratelimit-Used": {"1"},
	}, `{"data":{"addComment":{"clientMutationId":null}}}`))
	const session, machine, invocation = "stored-session", "stored-machine", "0123456789abcdef"
	client := r.clientAs(r.addr, cipheraddr.AirlockProxyUserFor(session, machine, invocation), workerPlaceholder)
	comment := graphQL(`mutation($id:ID!){addComment(input:{subjectId:$id,body:"x"}){clientMutationId}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 303, 1)+`"}`)
	answer, body := r.do(client, http.MethodPost, "https://"+boundHost+"/graphql", comment, "Authorization", "token "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the comment answered %d %q; want 200", answer.StatusCode, body)
	}
	if sent := r.requests(); len(sent) != 1 || sent[0].Body != comment {
		t.Fatalf("the service was sent %+v; want only the unmodified mutation", sent)
	}
	if lookups := r.logs.ownerLookups(); len(lookups) != 0 {
		t.Fatalf("the stored token's call logged %d owner lookups; want none", len(lookups))
	}
	line := r.logs.callsAtLeast(t, 1)[0]
	for name, want := range map[string]any{
		"session": session, "machine": machine, "invocation": invocation,
		"route": "graphql mutation addComment", "method": http.MethodPost, "path": "/graphql",
		"ratelimit_resource": "graphql", "ratelimit_remaining": int64(4999), "ratelimit_used": int64(1),
	} {
		if got := line.fields[name]; got != want {
			t.Errorf("the stored token's call line's %s = %#v; want %#v", name, got, want)
		}
	}
	if _, named := line.fields["installation"]; named {
		t.Errorf("the stored token's call line names an installation: %v", line.fields)
	}
}

// TestARefusalLineNamesTheCallersSession: a call the chooser refuses on a decrypted connection, a
// bound App's {viewer{login}} that names no account, writes its refusal line with the session,
// the machine and the invocation the proxy user names, the session in place of the enrollment's;
// a client naming the plain user gets the enrollment's session and no machine or invocation. The
// named revert: proxy-refusal-line-session-from-grant.
func TestARefusalLineNamesTheCallersSession(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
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

// Each forwarded call names its one installation of the bound App. The REST path selects acme,
// and a GraphQL enqueue names beta by node ID. The call line reuses the binding's GraphQL parse.
func TestABoundAppCallLineNamesItsAccountInstallationAndGraphQLRoute(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	client := rr.clientAs(rr.addr, cipheraddr.AirlockProxyUserFor("routed-session", "routed-machine", "0123456789abcdef"), rr.password)
	held := rr.holder(routedApp, "acme")
	for i, row := range []struct {
		what, method, path, body, account, source, route string
		installation                                     int64
	}{
		{"a REST read of acme/a", http.MethodGet, "/repos/acme/a", "", "acme", "path", "/repos/{owner}/{repo}", 7001},
		{"an enqueue of beta/b's pull request by node id", http.MethodPost, "/graphql", enqueueByID(proxyrulestest.GitHubNodeID("PR", 1900000202, 4)), "beta", "node-id", "graphql mutation enqueuePullRequest", 7002},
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

// TestTheCallLineNamesTheClassOfARateLimitRefusal: a call GitHub refuses for a rate limit names the
// limit as class by the refusal rule githubrate keeps (githubrate.ReadAnswer): primary for no
// request remaining, else secondary for Retry-After, else the limit the body's documented message
// names, else unclassified, for a 403, a 429 and a query's 200 whose errors name a limit alike. A
// permission's 403 is no refusal whatever its headers say. Where the rule needed the body and could
// not decode GitHub's envelope whole from it, here past its 64 KiB inspection limit or a query's
// 200 holding neither data nor errors, the line says inspection_gap and names the class the headers
// give. Every other answer names neither, and the command reads every
// answer's body as GitHub sent it. The named reverts: proxy-call-line-names-no-refusal-class,
// proxy-call-line-names-no-inspection-gap.
func TestTheCallLineNamesTheClassOfARateLimitRefusal(t *testing.T) {
	const rateLimited = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7001."}]}`
	const query = `{"query":"query { viewer { login } }"}`
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	const permission = `{"message":"Resource not accessible by integration"}`
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(rateLimited))
	_ = writer.Close()
	const inspected = 64 << 10
	long := `{"data":{"viewer":{"login":"` + strings.Repeat("a", 2*inspected) + `"}}}`
	longRefused := `{"data":{"viewer":{"login":"` + strings.Repeat("a", 2*inspected) + `"}},"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7001."}]}`
	padded := `{"message":"You have exceeded a secondary rate limit.","documentation_url":"` + strings.Repeat("a", inspected) + `"}`
	left := http.Header{"X-Ratelimit-Remaining": {"4000"}, "X-Ratelimit-Used": {"1000"}}
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Used": {"5000"}}
	for _, row := range []struct {
		name, method, path, sent string
		status                   int
		header                   http.Header
		body, class              string
		gap                      bool
	}{
		{"a 403 naming the secondary limit", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden, left, secondary, "secondary", false},
		{"a 403 with no request remaining", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden, spent,
			`{"message":"API rate limit exceeded for installation ID 7001."}`, "primary", false},
		{"a headerless 403 naming the installation's limit", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden, http.Header{},
			`{"message":"API rate limit exceeded for installation ID 7001."}`, "primary", false},
		{"a 429 with Retry-After", http.MethodGet, "/repos/acme/a", "", http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}}, `{"message":"slow down"}`, "secondary", false},
		{"a 429 naming no limit", http.MethodGet, "/repos/acme/a", "", http.StatusTooManyRequests, http.Header{}, `{"message":"slow down"}`, "unclassified", false},
		{"a 403 for a permission", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden, left, permission, "", false},
		{"a 403 for a permission with no request remaining", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden, spent, permission, "", false},
		{"a 403 whose secondary message is past the inspection limit", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden, http.Header{}, padded, "unclassified", true},
		{"a 403 with Retry-After whose message is past the inspection limit", http.MethodGet, "/repos/acme/a", "", http.StatusForbidden,
			http.Header{"Retry-After": {"60"}}, padded, "secondary", true},
		{"a query GitHub answers 200 RATE_LIMITED with no exhausted header", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{}, rateLimited, "primary", false},
		{"a query's 200 RATE_LIMITED naming the secondary limit", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{},
			`{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit."}]}`, "secondary", false},
		{"a query's gzipped 200 RATE_LIMITED", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{"Content-Encoding": {"gzip"}}, zipped.String(), "primary", false},
		{"a query's 200 RATE_LIMITED after a long data part", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{}, longRefused, "primary", false},
		{"a query's 200 of an empty object", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{}, `{}`, "", true},
		{"a query GitHub answers", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{}, `{"data":{"viewer":{"login":"RATE_LIMITED"}}}`, "", false},
		{"a query's long answer", http.MethodPost, "/graphql", query, http.StatusOK, http.Header{}, long, "", false},
		{"a REST read's 200 holding the word", http.MethodGet, "/repos/acme/a", "", http.StatusOK, http.Header{}, rateLimited, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
			r.answerWith(conditionalAnswer(row.status, row.header, row.body))
			answer, body := r.do(r.client(workerPlaceholder), row.method, "https://"+boundHost+row.path, row.sent, "Authorization", "Bearer "+workerPlaceholder)
			want := row.body
			if answer.Uncompressed {
				want = rateLimited
			}
			if answer.StatusCode != row.status || body != want {
				t.Fatalf("the call answered %d %q; want GitHub's %d %q as sent", answer.StatusCode, body, row.status, want)
			}
			line := r.logs.callsAtLeast(t, 1)[0]
			if got, named := line.fields["class"]; row.class == "" && named || row.class != "" && got != row.class {
				t.Errorf("the call line's class = %#v (named %t); want %q (line %v)", got, named, row.class, line.fields)
			}
			if got, named := line.fields["inspection_gap"]; named != row.gap || row.gap && got != true {
				t.Errorf("the call line's inspection_gap = %#v (named %t); want named %t (line %v)", got, named, row.gap, line.fields)
			}
		})
	}
}

// githubHostsRules binds the rig's one name, made a github-app name by useGitHubAppGrant, to the
// bound host, github.com and uploads.github.com, with no method or path rule.
func githubHostsRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost, gitHost, gitHubUploadsHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}
}

// TestEveryGitHubHostGetsTheRefusalRule: a 429 from any GitHub host the airlock carries names its
// class by the refusal rule, as a call to the API does: a release asset upload to
// uploads.github.com, a call to github.com that is no git call, and git's ref advertisement or pack
// exchange on github.com, with .git or without, whose body the rule reads as text
// (TestAGitSmartHTTPRefusalGetsTheRefusalRule). A body that is no JSON envelope of GitHub's, or
// text that names no documented message, is a gap. The named reverts:
// proxy-github-hosts-rule-on-the-api-alone, proxy-git-429-names-no-class.
func TestEveryGitHubHostGetsTheRefusalRule(t *testing.T) {
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	const plain = "too many requests\n"
	waited := http.Header{"Retry-After": {"1"}}
	for _, row := range []struct {
		name, host, address, method, path string
		header                            http.Header
		body, class                       string
		gap                               bool
	}{
		{"a release asset upload naming the secondary limit", gitHubUploadsHost, "93.184.216.39", http.MethodPost, "/repos/zed/widget/releases/1/assets", http.Header{}, secondary, "secondary", false},
		{"a release asset upload with Retry-After and no JSON", gitHubUploadsHost, "93.184.216.39", http.MethodPost, "/repos/zed/widget/releases/1/assets", waited, plain, "secondary", true},
		{"a release download from github.com", gitHost, "93.184.216.38", http.MethodGet, "/zed/widget/releases/download/v1/widget.tar.gz", waited, plain, "secondary", true},
		{"git's ref advertisement", gitHost, "93.184.216.38", http.MethodGet, "/zed/widget.git/info/refs", waited, plain, "secondary", true},
		{"git's pack exchange on a path without .git", gitHost, "93.184.216.38", http.MethodPost, "/zed/widget/git-upload-pack", waited, plain, "secondary", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, githubHostsRules(), Options{GitHubAPIHost: boundHost})
			r.useGitHubAppGrant()
			r.serveGitHubHost(row.host, row.address).AnswerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				for name, values := range row.header {
					w.Header()[name] = values
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, row.body)
				return true
			})
			answer, body := r.do(r.client(workerPlaceholder), row.method, "https://"+row.host+row.path, "", "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != http.StatusTooManyRequests || body != row.body {
				t.Fatalf("the call answered %d %q; want the host's 429 %q as sent", answer.StatusCode, body, row.body)
			}
			line := r.logs.callsAtLeast(t, 1)[0]
			if got := line.fields["class"]; got != row.class {
				t.Errorf("the call line's class = %#v; want %q (line %v)", got, row.class, line.fields)
			}
			if got, named := line.fields["inspection_gap"]; named != row.gap || row.gap && got != true {
				t.Errorf("the call line's inspection_gap = %#v (named %t); want named %t (line %v)", got, named, row.gap, line.fields)
			}
		})
	}
}

// TestAGitSmartHTTPRefusalGetsTheRefusalRule: a 403 or a 429 that github.com gives git's smart
// HTTP, a pack exchange or a ref advertisement that carried the broker's token, names its class on
// its call line by the refusal rule the API's answers get, its body read as the text it is
// (githubrate.ReadTextAnswer): primary for no request remaining, else secondary for Retry-After,
// else the limit a line of the text starts with ("You have triggered an abuse detection mechanism"
// secondary, "API rate limit exceeded" primary), else unclassified. A line that starts with a
// permission's message makes a 403 no refusal, whatever its headers say. Text in which no line
// starts with any of these messages, one that quotes a message after words of its own among them,
// is nothing the rule decoded, so the line says inspection_gap, as it does for a body that is not
// there, but for a 403 whose X-RateLimit-Remaining 0 or Retry-After names its class: its line names
// that class and no gap, since the class needs nothing of its text. A 200 names neither, and its
// pack reaches git byte for byte as github.com sent it, as every answer's body does. The named
// reverts: proxy-git-smart-http-bypasses-the-rule, proxy-git-429-names-no-class.
func TestAGitSmartHTTPRefusalGetsTheRefusalRule(t *testing.T) {
	const (
		pack       = "/zed/widget.git/git-upload-pack"
		refs       = "/zed/widget.git/info/refs"
		wants      = "0032want 0123456789abcdef0123456789abcdef01234567\n00000009done\n"
		abuse      = "You have triggered an abuse detection mechanism. Please wait a few minutes before you try again.\n"
		installed  = "API rate limit exceeded for installation ID 7002.\n"
		nameless   = "Something went wrong.\n"
		quoted     = "Your fetch was refused: You have triggered an abuse detection mechanism.\n"
		permission = "Resource not accessible by integration\n"
		packed     = "0008NAK\nPACK\x00\x00\x00\x02\x00\x00\x00\x01\x9d\x0ax\x9c\x00\xffYou have triggered an abuse detection mechanism.\n"
	)
	waited := http.Header{"Retry-After": {"60"}}
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	for _, row := range []struct {
		name, method, path string
		status             int
		header             http.Header
		body, class        string
		gap                bool
	}{
		{"a pack exchange's 403 with Retry-After whose text names nothing", http.MethodPost, pack, http.StatusForbidden, waited, nameless, "secondary", false},
		{"a pack exchange's 403 with Retry-After whose text names the installation's limit", http.MethodPost, pack, http.StatusForbidden, waited, installed, "secondary", false},
		{"a pack exchange's headerless 403 naming abuse detection", http.MethodPost, pack, http.StatusForbidden, http.Header{}, abuse, "secondary", false},
		{"a ref advertisement's headerless 403 naming the installation's limit", http.MethodGet, refs, http.StatusForbidden, http.Header{}, installed, "primary", false},
		{"a ref advertisement's 403 with no request remaining whose text names nothing", http.MethodGet, refs, http.StatusForbidden, spent, nameless, "primary", false},
		{"a pack exchange's headerless 403 whose text names nothing", http.MethodPost, pack, http.StatusForbidden, http.Header{}, nameless, "unclassified", true},
		{"a pack exchange's headerless 403 quoting abuse detection after words of its own", http.MethodPost, pack, http.StatusForbidden, http.Header{}, quoted, "unclassified", true},
		{"a permission's 403 with no request remaining", http.MethodPost, pack, http.StatusForbidden, spent, permission, "", false},
		{"a pack exchange's bare 429", http.MethodPost, pack, http.StatusTooManyRequests, http.Header{}, "", "unclassified", true},
		{"a pack exchange's 200", http.MethodPost, pack, http.StatusOK, http.Header{}, packed, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
			r.useGitHubAppGrant()
			git := r.serveGitHost()
			git.AnswerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				for name, values := range row.header {
					w.Header()[name] = values
				}
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
				return true
			})
			sent := ""
			if row.method == http.MethodPost {
				sent = wants
			}
			answer, body := r.do(r.client(workerPlaceholder), row.method, "https://"+gitHost+row.path, sent, "Authorization", gitBasic(workerPlaceholder))
			if answer.StatusCode != row.status || body != row.body {
				t.Fatalf("git's call answered %d %q; want github.com's %d %q byte for byte", answer.StatusCode, body, row.status, row.body)
			}
			if seen := git.Requests(); len(seen) != 1 || seen[0].Header.Get("Authorization") != gitBasic(githubZedToken) || seen[0].Body != sent {
				t.Fatalf("github.com was sent %+v; want the one call, carrying zed's installation token and git's body as written", seen)
			}
			line := r.logs.callsAtLeast(t, 1)[0]
			if got := line.fields["upstream_status"]; got != int64(row.status) {
				t.Errorf("the call line's upstream_status = %#v; want %d (line %v)", got, row.status, line.fields)
			}
			if got, named := line.fields["class"]; row.class == "" && named || row.class != "" && got != row.class {
				t.Errorf("the call line's class = %#v (named %t); want %q (line %v)", got, named, row.class, line.fields)
			}
			if got, named := line.fields["inspection_gap"]; named != row.gap || row.gap && got != true {
				t.Errorf("the call line's inspection_gap = %#v (named %t); want named %t (line %v)", got, named, row.gap, line.fields)
			}
		})
	}
}

// heldRecordGrants is the fake grants with the broker's record of Event Streams subscriptions,
// whose record of a create waits for the row: the proxy records a create's subscription once
// GitHub has answered it and before any of that answer reaches the command
// (eventSubscriptionTransport), so a grant that ends while the record waits ends the call between
// GitHub's answer and the command's.
type heldRecordGrants struct {
	*subscriptionGrants
	recording, release chan struct{}
}

func (g *heldRecordGrants) RecordEventSubscription(ctx context.Context, subscription requests.EventSubscription) error {
	close(g.recording)
	<-g.release
	return g.subscriptionGrants.RecordEventSubscription(ctx, subscription)
}

// TestACallCutAfterGitHubAnsweredNamesGitHubsAnswerOnItsOneLine: GitHub answers a call, and the
// grant stops carrying the call before any of that answer reaches the command; here an Event
// Streams create, which the proxy holds while it records the subscription. The command is refused
// as every call of the grant now is, and that refusal's line, the call's one line, names the answer
// GitHub gave as a carried call's line does: upstream_status, and the installation whose token the
// call carried; a create GitHub answered 201 names no class and no inspection_gap. No call line is
// written beside it. The named revert: proxy-cut-after-answer-names-no-upstream.
func TestACallCutAfterGitHubAnsweredNamesGitHubsAnswerOnItsOneLine(t *testing.T) {
	fake := newFakeGrants()
	grants := &heldRecordGrants{subscriptionGrants: newSubscriptionGrants(fake), recording: make(chan struct{}), release: make(chan struct{})}
	rr := newRoutedRigWith(t, fake, Options{Grants: grants, Clock: fakeClock()}, routedStand(), appGrant(routedApp, "acme"))
	done := rr.callInBackground(rr.client(rr.password), http.MethodPost, "https://"+boundHost+"/event-subscriptions",
		subscribe("https://github.com/acme/a/pull/1"), "Authorization", "token "+rr.holder(routedApp, "acme"))
	testwait.Receive(t, "GitHub to answer the create and the proxy to record its subscription", grants.recording)
	fake.refuseConnection(rr.password, requests.ErrGrantNotLive)
	rr.watchTick(t)
	rr.logs.linesAtLeast(t, cutMessage, 1)
	close(grants.release)
	got := testwait.Receive(t, "the command to be answered", done)
	if got.err != nil || got.answer.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("the create the grant stopped carrying was answered %v (error %v); want the grant's 407", got.answer, got.err)
	}
	refusals := rr.logs.refusals()
	if len(refusals) != 1 {
		t.Fatalf("the proxy wrote %d refusal lines; want the call's one: %v", len(refusals), refusals)
	}
	line := refusals[0].fields
	if line["upstream_status"] != int64(http.StatusCreated) || line["installation"] != int64(7001) {
		t.Errorf("the refusal line names upstream_status %#v and installation %#v; want GitHub's 201 and acme's 7001 (line %v)", line["upstream_status"], line["installation"], line)
	}
	for _, field := range []string{"class", "inspection_gap"} {
		if got, named := line[field]; named {
			t.Errorf("the refusal line names %s %#v; want none for a 201 (line %v)", field, got, line)
		}
	}
	for _, call := range rr.logs.calls() {
		if call.fields["path"] == "/event-subscriptions" {
			t.Errorf("the proxy wrote a call line beside the refusal: %v", call.fields)
		}
	}
}

// TestARefusalCutAfterGitHubAnsweredNamesItsClassOnItsOneLine: GitHub refuses a call for a rate
// limit, and the grant stops carrying the call after GitHub's answer arrived and before any of it
// reached the command; the row holds the call in that window (Options.upstreamAnswered). The
// command is refused as every call of the grant now is, and that refusal's line, the call's one
// line, names GitHub's answer once: upstream_status, the class its headers give, and
// inspection_gap, since the body the rule needed was never read, whether GitHub sent it whole or
// cut it off. The named revert: proxy-cut-after-answer-names-no-upstream.
func TestARefusalCutAfterGitHubAnsweredNamesItsClassOnItsOneLine(t *testing.T) {
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		cut    bool
		class  string
	}{
		{"a 429 with Retry-After", http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}}, false, "secondary"},
		{"a 403 with no request remaining whose body GitHub cut off", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Used": {"5000"}}, true, "primary"},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, release := make(chan struct{}), make(chan struct{})
			r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost, Clock: fakeClock(), upstreamAnswered: func(*http.Request) {
				close(held)
				<-release
			}})
			r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				for name, values := range row.header {
					w.Header()[name] = values
				}
				if row.cut {
					w.Header().Set("Content-Length", "1000")
				}
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, secondary)
				return true
			})
			done := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+"/repos/acme/a", "", "Authorization", "Bearer "+workerPlaceholder)
			testwait.Receive(t, "GitHub's answer to reach the proxy", held)
			r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
			r.watchTick(t)
			r.logs.linesAtLeast(t, cutMessage, 1)
			close(release)
			got := testwait.Receive(t, "the command to be answered", done)
			if got.err != nil || got.answer.StatusCode != http.StatusProxyAuthRequired {
				t.Fatalf("the call the grant stopped carrying was answered %v (error %v); want the grant's 407", got.answer, got.err)
			}
			refusals := r.logs.refusals()
			if len(refusals) != 1 {
				t.Fatalf("the proxy wrote %d refusal lines; want the call's one: %v", len(refusals), refusals)
			}
			line := refusals[0].fields
			if line["upstream_status"] != int64(row.status) || line["class"] != row.class || line["inspection_gap"] != true {
				t.Errorf("the refusal line names upstream_status %#v, class %#v and inspection_gap %#v; want %d, %s and true (line %v)",
					line["upstream_status"], line["class"], line["inspection_gap"], row.status, row.class, line)
			}
			if calls := r.logs.calls(); len(calls) != 0 {
				t.Errorf("the proxy wrote call lines beside the refusal: %v", calls)
			}
		})
	}
}

// TestTheCallLineNamesTheMomentGitHubsAnswerArrived: a call's one line names the moment its
// service's answer arrived on the proxy's clock, its status and headers read
// (observed_timestamp_seconds, in Unix seconds, as the broker's github_quota_refusal line names
// it), and not the moment the line is written, so a reader that counts GitHub's refusals by hour
// counts each in the hour GitHub gave it. GitHub's 429 arrives with the proxy's clock at
// 09:59:59Z, and the row holds the call there (Options.upstreamAnswered) while the clock passes
// 10:00:00Z: in one row the call is then carried, its body copied to the command and its call line
// written at 10:00:01Z; in the other its grant stops carrying it, at the watch's next read 13
// seconds on, and the cut's refusal line, the call's one line, is written at 10:00:12Z. Both name
// 09:59:59Z. The named revert: proxy-call-line-arrival-at-log-time.
func TestTheCallLineNamesTheMomentGitHubsAnswerArrived(t *testing.T) {
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	for _, row := range []struct {
		name string
		cut  bool
	}{
		{"a 429 whose body reaches the command after the hour", false},
		{"a 429 whose grant stops carrying it after the hour", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := fakeClock()
			fake.Advance(time.Hour - time.Second)
			arrived := fake.Now()
			held, release := make(chan struct{}), make(chan struct{})
			r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost, Clock: fake, upstreamAnswered: func(*http.Request) {
				close(held)
				<-release
			}})
			r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, secondary)
				return true
			})
			done := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+"/repos/acme/a", "", "Authorization", "Bearer "+workerPlaceholder)
			testwait.Receive(t, "GitHub's answer to reach the proxy", held)
			want := http.StatusTooManyRequests
			if row.cut {
				r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
				r.watchTick(t)
				r.logs.linesAtLeast(t, cutMessage, 1)
				want = http.StatusProxyAuthRequired
			} else {
				fake.Advance(2 * time.Second)
			}
			written := fake.Now()
			if written.Truncate(time.Hour).Equal(arrived.Truncate(time.Hour)) {
				t.Fatalf("the proxy's clock reads %s, in the hour the answer arrived (%s); the row moves it past the hour before the line is written", written, arrived)
			}
			close(release)
			got := testwait.Receive(t, "the command to be answered", done)
			if got.err != nil || got.answer.StatusCode != want {
				t.Fatalf("the call was answered %v (error %v); want %d", got.answer, got.err, want)
			}
			var line map[string]any
			if row.cut {
				refusals := r.logs.refusals()
				if len(refusals) != 1 {
					t.Fatalf("the proxy wrote %d refusal lines; want the call's one: %v", len(refusals), refusals)
				}
				line = refusals[0].fields
			} else {
				line = r.logs.callsAtLeast(t, 1)[0].fields
			}
			if got := line["observed_timestamp_seconds"]; got != arrived.Unix() {
				t.Errorf("the call's line names observed_timestamp_seconds %#v; want %d, the moment GitHub's answer arrived (%s), not the moment the line was written (%s) (line %v)",
					got, arrived.Unix(), arrived.Format(time.RFC3339), written.Format(time.RFC3339), line)
			}
		})
	}
}

func TestTheGitTransportRecordsARefusalThenTheNextResponse(t *testing.T) {
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	r.useGitHubAppGrant()
	git := r.serveGitHost()
	var refused atomic.Bool
	git.AnswerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		if refused.CompareAndSwap(false, true) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "too many requests\n")
			return true
		}
		return false
	})
	for index, want := range []int{http.StatusTooManyRequests, http.StatusOK} {
		answer, body := r.get(r.client(workerPlaceholder), "https://"+gitHost+"/zed/widget.git/info/refs", "Authorization", gitBasic(workerPlaceholder))
		if answer.StatusCode != want {
			t.Fatalf("call %d answered %d %q; want %d", index+1, answer.StatusCode, body, want)
		}
		fields := r.logs.callsAtLeast(t, index+1)[index].fields
		if got := fields["upstream_status"]; got != int64(want) {
			t.Errorf("call %d logged upstream_status %#v; want %d (line %v)", index+1, got, want, fields)
		}
		if want == http.StatusTooManyRequests && fields["class"] != "secondary" {
			t.Errorf("the refused git call's line names class %#v; want secondary (line %v)", fields["class"], fields)
		}
		if got, named := fields["class"]; want == http.StatusOK && named {
			t.Errorf("the answered git call's line names class %#v; want none (line %v)", got, fields)
		}
	}
}
