// packages/envoy/internal/cipher/proxy/github_route_test.go
//
// The rows about the route a GitHub call's line names: a REST path with every part that names one
// object made a placeholder, and a GraphQL document named by its operation and the first field it
// selects. A count by route is what a reader of the call lines asks first (which polls an hour of
// calls is made of), so two calls of one shape name one route: the owner, the repository, each
// number, each commit, and a file's path, a ref or a release tag are placeholders.
package proxy

import (
	"net/http"
	"strings"
	"testing"
)

// TestRESTRouteNamesItsTemplate: each part of a REST path that names one object is a placeholder:
// the owner and repository after /repos/, an owner after /orgs/ and /users/, every all-digit
// segment, every full commit id of either object format in either case (and not one digit fewer),
// and everything after /contents/, /git/refs/, /git/ref/, /git/matching-refs/, /releases/tags/,
// /compare/ and /branches/, which is a path, a ref or a tag of its own that may hold slashes, but
// never after an owner or a repository that bears one of those words as its name. Other segments,
// the words of GitHub's API, stay as written, a trailing slash stays (GitHub answers such a path
// 404), and a query never reaches the route.
func TestRESTRouteNamesItsTemplate(t *testing.T) {
	for _, row := range []struct{ method, path, want string }{
		{http.MethodGet, "/repos/acme/a/actions/runs/9/jobs", "/repos/{owner}/{repo}/actions/runs/{id}/jobs"},
		{http.MethodGet, "/repos/Acme/a.b/pulls/550/reviews", "/repos/{owner}/{repo}/pulls/{id}/reviews"},
		{http.MethodGet, "/repos/acme/a/commits/0123456789abcdef0123456789abcdef01234567/check-runs", "/repos/{owner}/{repo}/commits/{sha}/check-runs"},
		{http.MethodGet, "/repos/acme/a/commits/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/check-runs", "/repos/{owner}/{repo}/commits/{sha}/check-runs"},
		{http.MethodGet, "/repos/acme/a/commits/0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF/status", "/repos/{owner}/{repo}/commits/{sha}/status"},
		{http.MethodGet, "/repos/acme/a/commits/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde/status", "/repos/{owner}/{repo}/commits/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde/status"},
		{http.MethodGet, "/repos/acme/a/contents/docs/a/b.md", "/repos/{owner}/{repo}/contents/{path}"},
		{http.MethodGet, "/repos/acme/a/git/refs/heads/feature/x", "/repos/{owner}/{repo}/git/refs/{path}"},
		{http.MethodGet, "/repos/acme/a/compare/main...feature/x", "/repos/{owner}/{repo}/compare/{path}"},
		{http.MethodGet, "/repos/acme/a/branches/release/1.2", "/repos/{owner}/{repo}/branches/{path}"},
		{http.MethodPost, "/repos/acme/a/issues/12/comments", "/repos/{owner}/{repo}/issues/{id}/comments"},
		{http.MethodGet, "/orgs/acme/members", "/orgs/{owner}/members"},
		{http.MethodGet, "/users/ada/repos", "/users/{owner}/repos"},
		{http.MethodGet, "/repositories/1900000202/pulls", "/repositories/{id}/pulls"},
		{http.MethodGet, "/rate_limit", "/rate_limit"},
		{http.MethodGet, "/search/issues", "/search/issues"},
		{http.MethodGet, "/repos/acme", "/repos/{owner}"},
		{http.MethodGet, "/repos/acme/a/git/ref/heads/feature/x", "/repos/{owner}/{repo}/git/ref/{path}"},
		{http.MethodGet, "/repos/acme/a/git/matching-refs/heads/feature", "/repos/{owner}/{repo}/git/matching-refs/{path}"},
		{http.MethodGet, "/repos/acme/a/releases/tags/v1.2/rc", "/repos/{owner}/{repo}/releases/tags/{path}"},
		{http.MethodGet, "/repos/acme/a/git/tags/0123456789abcdef0123456789abcdef01234567", "/repos/{owner}/{repo}/git/tags/{sha}"},
		{http.MethodGet, "/repos/acme/contents/pulls/5", "/repos/{owner}/{repo}/pulls/{id}"},
		{http.MethodGet, "/repos/git/refs/issues/5", "/repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, "/users/branches/repos", "/users/{owner}/repos"},
		{http.MethodGet, "/repos/acme/a/pulls/550/", "/repos/{owner}/{repo}/pulls/{id}/"},
		{http.MethodGet, "/", "/"},
	} {
		if got := githubRoute(row.method, row.path, githubGraphQL{}); got != row.want {
			t.Errorf("githubRoute(%s, %s) = %q; want %q", row.method, row.path, got, row.want)
		}
	}
}

func TestRESTRouteReusesSegments(t *testing.T) {
	// One allocation splits the input, one joins the result, and one prefixes it: a segment with
	// upper-case letters whose length is no commit id's is not copied to be read as one.
	for _, row := range []struct{ path, want string }{
		{"/repos/acme/a/actions/runs/9/jobs", "/repos/{owner}/{repo}/actions/runs/{id}/jobs"},
		{"/repos/acme/a/actions/workflows/CI.yml/runs", "/repos/{owner}/{repo}/actions/workflows/CI.yml/runs"},
	} {
		var route string
		allocs := testing.AllocsPerRun(100, func() {
			route = restRoute(row.path)
		})
		if route != row.want || allocs > 3 {
			t.Fatalf("restRoute(%s) = %q, allocations = %g; want %q with at most 3 allocations", row.path, route, allocs, row.want)
		}
	}
}

// TestGraphQLRouteNamesOperationAndField: a POST to /graphql is named by its document: the type
// of the operation GitHub runs (query when it is a bare selection), and the first field it
// selects. That operation is the one the body's operationName names, and the document's one
// operation where it names none; two operations and no name is "graphql" alone. The
// operation's name and its variable definitions are skipped, and a
// comment or a string is never read as the field. A document the route cannot read is "graphql",
// so the line still says which API it was, and a document cut off anywhere, or nested past any
// depth, ends the walk with no panic.
func TestGraphQLRouteNamesOperationAndField(t *testing.T) {
	for _, row := range []struct{ body, want string }{
		{`{"query":"mutation{addComment(input:{subjectId:\"I_1\",body:\"b\"}){clientMutationId}}"}`, "graphql mutation addComment"},
		{`{"query":"query Q{repository(owner:\"acme\",name:\"a\"){id}}"}`, "graphql query repository"},
		{`{"query":"{viewer{login}}"}`, "graphql query viewer"},
		{`{"query":"query PullRequestStatus($owner: String!, $repo: String!) {\n  repository(owner: $owner, name: $repo) { id }\n}","variables":{"owner":"acme","repo":"a"}}`, "graphql query repository"},
		{`{"query":"# a comment {notAField}\nmutation M($id:ID!){ enqueuePullRequest(input:{pullRequestId:$id}){ clientMutationId } }"}`, "graphql mutation enqueuePullRequest"},
		{`{"query":"query { alias: search(query:\"repo:acme/a\", type: ISSUE, first: 1) { issueCount } }"}`, "graphql query search"},
		{`{"query":"subscription{ ping }"}`, "graphql subscription ping"},
		{`{"query":"fragment F on PullRequest { title } query Q($n:Int!) @cached(ttl: 5) { pr: node(id: \"PR_1\") { ...F } }"}`, "graphql query node"},
		{`{"query":"query { ...Fields }"}`, "graphql query"},
		{`not json`, "graphql"},
		{``, "graphql"},
		{`{"query":"query A { viewer { login } } mutation B { addStar(input:{starrableId:\"R_1\"}) { clientMutationId } }","operationName":"B"}`, "graphql mutation addStar"},
		{`{"query":"query A { viewer { login } } mutation B { addStar(input:{starrableId:\"R_1\"}) { clientMutationId } }","operationName":"A"}`, "graphql query viewer"},
		{`{"query":"query A { viewer { login } } mutation B { addStar(input:{starrableId:\"R_1\"}) { clientMutationId } }","operationName":"C"}`, "graphql"},
		{`{"query":"{ viewer { login } } query B { rateLimit { remaining } }","operationName":"B"}`, "graphql query rateLimit"},
		{`{"query":"query A { viewer { login } }","operationName":null}`, "graphql query viewer"},
		{`{"query":"query A { viewer { login } } mutation B { addStar(input:{starrableId:\"R_1\"}) { clientMutationId } }"}`, "graphql"},
		{`{"query":"fragment F on X { a } { viewer { login } } fragment G on Y { b }"}`, "graphql query viewer"},
		{`{"query":"query A { a } mutation B","operationName":"B"}`, "graphql mutation"},
		{`{"query":"query A { a ","operationName":"B"}`, "graphql"},
		{`{"query":"query Q($a: Int"}`, "graphql query"},
		{`{"query":"fragment F on X { a"}`, "graphql"},
		{`{"query":"{"}`, "graphql query"},
		{`{"query":"query Q @d(a: {b: (c)}) { x }"}`, "graphql query x"},
		{`{"query":"query Q(` + strings.Repeat("(", 100000) + `) { x }"}`, "graphql query"},
		{`{"query":"` + strings.Repeat("fragment F on X { a } ", 1000) + `{ y }"}`, "graphql query y"},
	} {
		if got := githubRoute(http.MethodPost, "/graphql", parseGitHubGraphQL([]byte(row.body))); got != row.want {
			t.Errorf("githubRoute(POST, /graphql, %s) = %q; want %q", row.body, got, row.want)
		}
	}
	if got := githubRoute(http.MethodPost, "/graphql", githubGraphQL{}); got != "graphql" {
		t.Errorf("githubRoute(POST, /graphql, no body read) = %q; want graphql", got)
	}
}
