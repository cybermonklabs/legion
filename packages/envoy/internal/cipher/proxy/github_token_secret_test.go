// packages/envoy/internal/cipher/proxy/github_token_secret_test.go
//
// The rows about a stored token secret the chooser routes (a routed name whose value is one
// token, such as a person's token serving public upstream repositories): its token reaches
// everything its account reaches, and writes are the boundary, reads are not. A read (a GET or
// HEAD, or a GraphQL document of no mutation) goes under it as the chooser routed it, by the
// header or a repository the call names, and may read whatever the token reads. A REST write goes
// under it only where its path names a repository it serves; a GraphQL mutation only where it is
// its document's one operation, names a repository other than by the header, and holds no node
// id whose repository the broker does not read. An installation's token needs none of this:
// GitHub refuses it on another installation's repository.
package proxy

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// tokenGrantRig is a routed rig of an App over acme and beta and a stored token serving
// upstream/*, the shape of an agent's grant once a person's token of public repositories is
// routed beside the agent's App.
func tokenGrantRig(t *testing.T) *routedRig {
	t.Helper()
	return newRoutedRig(t, routedStand(),
		appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"),
		tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))
}

// checkTokenCarried checks that a call went out under the stored token: the proxy refused nothing
// of it, the stand saw its path, whatever it answered, and the proxy wrote its call line, the
// calls'th, naming the token secret, no slot (a value slot is named by none), the account upstream
// and source, where the chooser read it.
func checkTokenCarried(t *testing.T, rr *routedRig, what string, calls, seen int, path, source string, answer *http.Response, body string) {
	t.Helper()
	if strings.HasPrefix(body, "airlock:") {
		t.Errorf("%s: the proxy answered %d %s; want it carried to GitHub", what, answer.StatusCode, body)
		return
	}
	testwait.Until(t, what+": the stand to see a call of "+path, func() (bool, bool) {
		return true, slices.ContainsFunc(rr.standCalls(seen), func(call proxyrulestest.GitHubCall) bool { return call.Path == path })
	})
	checkAccountLine(t, what, rr.logs.callsAtLeast(t, calls+1)[calls], routedPublic, "", "upstream", source, 0)
}

// checkTokenRefused checks that a call the token rule refused was answered 403
// GITHUB_REPOSITORY_NOT_SERVED naming the token secret and words, that it wrote no call line, and
// that the stand saw nothing of it but the owner lookups, which write lines of their own.
func checkTokenRefused(t *testing.T, rr *routedRig, what string, calls, seen int, answer *http.Response, body string, words ...string) {
	t.Helper()
	checkRefused(t, rr.rig, what, answer, body, http.StatusForbidden, refusedNotServed, append([]string{routedPublic, "stored token"}, words...)...)
	if got := len(rr.logs.calls()); got != calls {
		t.Errorf("%s: the proxy wrote %d call lines, %d before it; want none for a refused call", what, got, calls)
	}
	for _, call := range rr.standCalls(seen) {
		if call.Path != "/repositories/303" {
			t.Errorf("%s: the stand saw %+v; want nothing of a refused call", what, call)
		}
	}
}

// TestAStoredTokenReadsAsRoutedAndWritesOnlyToAPathOfARepositoryItServes: a GET goes under a
// stored token as the chooser routed it, so the authenticated user's repositories and the
// notifications with Cipher-Repository naming upstream/u, a code search of upstream/u, the
// organization upstream and upstream/u by its id each go out under it. A write (any method but
// GET and HEAD) goes under it only where its path names a repository it serves: a POST to
// upstream/u's issue comments goes out, and a write named by the header alone, to an account's
// route, to a repository by its id and to Event Streams is each refused 403
// GITHUB_REPOSITORY_NOT_SERVED before GitHub sees it. The named reverts:
// proxy-token-secret-any-path, proxy-token-secret-writes-by-header,
// proxy-token-secret-account-route-writes and proxy-token-secret-reads-held.
func TestAStoredTokenReadsAsRoutedAndWritesOnlyToAPathOfARepositoryItServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	header := []string{"Cipher-Repository", "upstream/u"}
	for _, row := range []struct {
		what, method, path, body, seen, source string
		headers                                []string
	}{
		{"a read of the authenticated user's repositories, the header naming upstream/u", http.MethodGet, "/user/repos", "", "/user/repos", "header", header},
		{"a read of the notifications, the header naming upstream/u", http.MethodGet, "/notifications", "", "/notifications", "header", header},
		{"a code search of upstream/u", http.MethodGet, "/search/code?q=repo:upstream/u+secret", "", "/search/code", "search", nil},
		{"a read of the organization upstream", http.MethodGet, "/orgs/upstream", "", "/orgs/upstream", "path", nil},
		{"a read of upstream/u by its id", http.MethodGet, "/repositories/303", "", "/repositories/303", "path", nil},
		{"a HEAD of upstream/u", http.MethodHead, "/repos/upstream/u", "", "/repos/upstream/u", "path", nil},
		{"a comment on upstream/u's issue", http.MethodPost, "/repos/upstream/u/issues/1/comments", `{"body":"x"}`, "/repos/upstream/u/issues/1/comments", "path", nil},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(row.method, row.path, row.body, held, row.headers...)
		checkTokenCarried(t, rr, row.what, calls, seen, row.seen, row.source, answer, body)
	}
	for _, row := range []struct {
		what, method, path, body string
		headers                  []string
	}{
		{"a repository created as the token's owner, the header naming upstream/u", http.MethodPost, "/user/repos", `{"name":"x"}`, header},
		{"a star of upstream/u by the user's route, the header naming upstream/u", http.MethodPut, "/user/starred/upstream/u", "", header},
		{"a repository created in the organization upstream", http.MethodPost, "/orgs/upstream/repos", `{"name":"x"}`, nil},
		{"a membership of the organization upstream", http.MethodPut, "/orgs/upstream/memberships/ada", `{"role":"admin"}`, nil},
		{"a member removed from the organization upstream", http.MethodDelete, "/orgs/upstream/members/ada", "", nil},
		{"an issue of upstream/u named by its id", http.MethodPost, "/repositories/303/issues", `{"title":"x"}`, nil},
		{"an Event Streams subscription to upstream/u's pull request", http.MethodPost, "/event-subscriptions", subscribe("https://github.com/upstream/u/pull/1"), nil},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(row.method, row.path, row.body, held, row.headers...)
		checkTokenRefused(t, rr, row.what, calls, seen, answer, body, row.method, "path names none")
	}
}

// TestAStoredTokenSendsAGraphQLMutationOnlyInsideItsServes: a GraphQL document of no mutation is a
// read and goes under a stored token as the chooser routed it - viewer by the header alone,
// viewer and an unqualified search beside upstream/u, two queries, a project's node id beside
// upstream/u. A mutation goes under it only where it is its document's one operation, names a
// repository other than by the header, and holds no node id whose repository the broker does not
// read: a comment on upstream/u's pull request by its id goes out, and a mutation named by the
// header alone, one holding a project's node id, one beside a query in its document, and a body
// the broker does not read are each refused 403 GITHUB_REPOSITORY_NOT_SERVED, naming the part
// refused, before GitHub sees it. The named reverts: proxy-token-secret-operations,
// proxy-token-secret-unread-node-ids, proxy-token-secret-header-named-mutation,
// proxy-token-secret-unread-body and proxy-token-secret-queries-held.
func TestAStoredTokenSendsAGraphQLMutationOnlyInsideItsServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	header := []string{"Cipher-Repository", "upstream/u"}
	const repository = `repository(owner:"upstream",name:"u"){id}`
	const comment = `addComment(input:{subjectId:$id,body:"x"}){clientMutationId}`
	pull := `{"id":"` + proxyrulestest.GitHubNodeID("PR", 303, 1) + `"}`
	project := proxyrulestest.GitHubNodeID("PVT", 303, 9)
	for _, row := range []struct {
		what, body, source string
		headers            []string
	}{
		{"viewer, the header naming upstream/u", graphQL(`query{viewer{login}}`, `{}`), "header", header},
		{"viewer and an unqualified search beside upstream/u", graphQL(`query{`+repository+` viewer{login} search(query:"secret",type:REPOSITORY,first:1){repositoryCount}}`, `{}`), "graphql", nil},
		{"two queries beside upstream/u", graphQL(`query A{`+repository+`} query B{viewer{login}}`, `{}`), "graphql", nil},
		{"a project's node id beside upstream/u", graphQL(`query($p:ID!){`+repository+` node(id:$p){id}}`, `{"p":"`+project+`"}`), "graphql", nil},
		{"a comment on upstream/u's pull request by its id", graphQL(`mutation($id:ID!){`+comment+`}`, pull), "node-id", nil},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held, row.headers...)
		checkTokenCarried(t, rr, row.what, calls, seen, "/graphql", row.source, answer, body)
	}
	for _, row := range []struct {
		what, body, says string
		headers          []string
	}{
		{"a status set as the token's owner, the header naming upstream/u", graphQL(`mutation{changeUserStatus(input:{message:"x"}){clientMutationId}}`, `{}`), "header", header},
		{"upstream/u's pull request added to a project by the project's node id", graphQL(`mutation($p:ID!,$id:ID!){addProjectV2ItemById(input:{projectId:$p,contentId:$id}){item{id}}}`, `{"p":"`+project+`","id":"`+proxyrulestest.GitHubNodeID("PR", 303, 1)+`"}`), "node id", nil},
		{"a comment beside a query in one document", graphQL(`query A{viewer{login}} mutation B($id:ID!){`+comment+`}`, pull), "operations", nil},
		{"a batch of a comment the broker does not read, the header naming upstream/u", `[` + graphQL(`mutation($id:ID!){`+comment+`}`, pull) + `]`, "cannot tell", header},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held, row.headers...)
		checkTokenRefused(t, rr, row.what, calls, seen, answer, body, row.says)
	}
}

// TestAReviewThroughAStoredTokensServedRepositoryIsRefused: the review approval a stored token's
// header once let through, addPullRequestReview of a pull request of acme (an App's account) with
// Cipher-Repository naming the token's upstream/u, is refused before GitHub sees it, both in a
// grant beside the App and in a grant of the token alone, and no review goes out as the token's
// owner.
func TestAReviewThroughAStoredTokensServedRepositoryIsRefused(t *testing.T) {
	const approve = `mutation($id:ID!){addPullRequestReview(input:{pullRequestId:$id,event:APPROVE}){clientMutationId}}`
	body := graphQL(approve, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`)
	for _, rr := range []*routedRig{tokenGrantRig(t), newRoutedRig(t, routedStand(), tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))} {
		calls := len(rr.logs.calls())
		answer, text := rr.call(http.MethodPost, "/graphql", body, rr.holder(routedPublic, ""), "Cipher-Repository", "upstream/u")
		if answer.StatusCode < 400 || answer.StatusCode >= 500 {
			t.Errorf("the approval of acme/a's pull request through upstream/u answered %d %s; want it refused", answer.StatusCode, text)
		}
		for _, call := range rr.standCalls(0) {
			if call.Path == "/graphql" {
				t.Errorf("the stand saw %+v; want no GraphQL call", call)
			}
		}
		if got := len(rr.logs.calls()); got != calls {
			t.Errorf("the proxy wrote %d call lines, %d before it; want none", got, calls)
		}
	}
}

// readOnlyRows are the read-only public-upstream profile's allow rows: GET and HEAD on every
// path, and POST /graphql by a row of the operation query, which admits a document of one
// operation, a query.
var readOnlyRows = []proxyrules.Allow{
	{Method: http.MethodGet, PathPrefix: "/"},
	{Method: http.MethodHead, PathPrefix: "/"},
	{Method: http.MethodPost, PathPrefix: "/graphql", Operation: proxyrules.OperationQuery},
}

// TestReadOnlyTokenServesAGraphQLQueryAndRefusesAMutation: a stored token whose profile allows
// GET, HEAD and POST /graphql by a row of the operation query - gh's repo view, pr list, pr view
// and issue view are GraphQL queries - serves a GraphQL request only where its document is one
// operation, a query. Routed, a query of upstream/u by name, its shorthand form, and a REST read
// of upstream/u go out under the token; a mutation of upstream/u's pull request, two queries and a
// subscription are each refused 403 REQUEST_NOT_ALLOWED before GitHub sees them, and so is a REST
// write, which no row admits, while a query beside a mutation is the stored token's write rule's
// to refuse first. Unrouted, the same rows hold the same token: a query goes out, and a mutation
// and a batch the broker does not read are refused. The named reverts:
// proxy-graphql-query-row-admits-a-mutation, proxy-graphql-query-row-admits-two-operations and
// proxy-graphql-query-row-refuses-the-query.
func TestReadOnlyTokenServesAGraphQLQueryAndRefusesAMutation(t *testing.T) {
	routed := tokenRouted(routedPublic, []string{"upstream/*"}, "upstream")
	routed.allow = readOnlyRows
	rr := newRoutedRig(t, routedStand(), routed)
	unrouted := tokenRouted(routedPublic, nil, "upstream")
	unrouted.allow = readOnlyRows
	plain := newRoutedRig(t, routedStand(), unrouted)
	const repository = `repository(owner:"upstream",name:"u"){id}`
	const comment = `addComment(input:{subjectId:$id,body:"x"}){clientMutationId}`
	pull := `{"id":"` + proxyrulestest.GitHubNodeID("PR", 303, 1) + `"}`
	for _, row := range []struct {
		what, method, path, body, source string
	}{
		{"a query of upstream/u", http.MethodPost, "/graphql", graphQL(`query{`+repository+`}`, `{}`), "graphql"},
		{"a query of upstream/u in the shorthand form", http.MethodPost, "/graphql", graphQL(`{`+repository+`}`, `{}`), "graphql"},
		{"a REST read of upstream/u", http.MethodGet, "/repos/upstream/u", "", "path"},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(row.method, row.path, row.body, rr.holder(routedPublic, ""))
		checkTokenCarried(t, rr, row.what, calls, seen, row.path, row.source, answer, body)
	}
	seen := len(plain.standCalls(0))
	answer, body := plain.call(http.MethodPost, "/graphql", graphQL(`query{`+repository+`}`, `{}`), plain.holder(routedPublic, ""))
	if strings.HasPrefix(body, "airlock:") {
		t.Errorf("an unrouted query of upstream/u: the proxy answered %d %s; want it carried", answer.StatusCode, body)
	} else {
		testwait.Until(t, "the stand to see the unrouted query", func() (bool, bool) { return true, len(plain.standCalls(seen)) == 1 })
	}
	for _, row := range []struct {
		rig                            *routedRig
		what, method, path, body, code string
		says                           string
	}{
		{rr, "a comment on upstream/u's pull request", http.MethodPost, "/graphql", graphQL(`mutation($id:ID!){`+comment+`}`, pull), codeNotAllowed, "a mutation"},
		{rr, "two queries of upstream/u", http.MethodPost, "/graphql", graphQL(`query A{`+repository+`} query B{`+repository+`}`, `{}`), codeNotAllowed, "2 operations"},
		{rr, "a subscription", http.MethodPost, "/graphql", graphQL(`subscription{`+repository+`}`, `{}`), codeNotAllowed, "a subscription"},
		{rr, "a REST comment on upstream/u's issue", http.MethodPost, "/repos/upstream/u/issues/1/comments", `{"body":"x"}`, codeNotAllowed, "not allowed by the profile's rule"},
		{rr, "a query beside a comment in one document", http.MethodPost, "/graphql", graphQL(`query A{`+repository+`} mutation B($id:ID!){`+comment+`}`, pull), refusedNotServed, "operations"},
		{plain, "an unrouted comment on upstream/u's pull request", http.MethodPost, "/graphql", graphQL(`mutation($id:ID!){`+comment+`}`, pull), codeNotAllowed, "a mutation"},
		{plain, "an unrouted batch of a query", http.MethodPost, "/graphql", `[` + graphQL(`query{`+repository+`}`, `{}`) + `]`, codeNotAllowed, "no GraphQL request"},
	} {
		calls, seen := len(row.rig.logs.calls()), len(row.rig.standCalls(0))
		answer, body := row.rig.call(row.method, row.path, row.body, row.rig.holder(routedPublic, ""))
		checkRefused(t, row.rig.rig, row.what, answer, body, http.StatusForbidden, row.code, row.says)
		if got := len(row.rig.logs.calls()); got != calls {
			t.Errorf("%s: the proxy wrote %d call lines, %d before it; want none for a refused call", row.what, got, calls)
		}
		for _, call := range row.rig.standCalls(seen) {
			if call.Path != "/repositories/303" {
				t.Errorf("%s: the stand saw %+v; want nothing of a refused call", row.what, call)
			}
		}
	}
}
