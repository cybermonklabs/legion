// packages/envoy/internal/cipher/proxy/github_token_secret_test.go
//
// The rows about a stored token secret the chooser routes (a routed name whose value is one
// token, such as a person's token serving public upstream repositories): its token reaches
// everything its account reaches, so serves is the whole of what it may be sent for. A REST call
// goes under it only where its path names a repository it serves; a GraphQL call only where every
// repository the document names, by name or by node id, is one it serves, it names no account
// alone, and it selects nothing past them at its top. An installation's token needs none of this:
// GitHub refuses it on another installation's repository.
package proxy

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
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

// checkTokenRefused checks that a call the token rule refused was answered 403
// GITHUB_REPOSITORY_NOT_SERVED naming the token secret and words, and that it wrote no call line:
// nothing of it went out but the owner lookups, which write lines of their own.
func checkTokenRefused(t *testing.T, rr *routedRig, what string, calls int, answer *http.Response, body string, words ...string) {
	t.Helper()
	checkRefused(t, rr.rig, what, answer, body, http.StatusForbidden, refusedNotServed, append([]string{routedPublic, "stored token"}, words...)...)
	if got := len(rr.logs.calls()); got != calls {
		t.Errorf("%s: the proxy wrote %d call lines, %d before it; want none for a refused call", what, got, calls)
	}
}

// TestAStoredTokenIsSentOnlyForAPathOfARepositoryItServes: a REST call goes under a stored token
// secret only where its path names a repository the secret serves, /repos/OWNER/REPO/…: a
// Cipher-Repository header naming one does not make a path of no repository one of it, and an
// account's routes, the authenticated user's, search, notifications, a repository named by id and
// an Event Streams subscription are each refused 403 GITHUB_REPOSITORY_NOT_SERVED before GitHub
// sees them. The control: /repos/upstream/u goes under the token. The named revert:
// proxy-token-secret-any-path.
func TestAStoredTokenIsSentOnlyForAPathOfARepositoryItServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	answer, body := rr.call(http.MethodGet, "/repos/upstream/u", "", held)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("GET /repos/upstream/u answered %d %s; want 200", answer.StatusCode, body)
	}
	checkAccountLine(t, "GET /repos/upstream/u", rr.logs.callsAtLeast(t, 1)[0], routedPublic, requests.SlotValue, "upstream", "path", 0)
	header := []string{"Cipher-Repository", "upstream/u"}
	for _, row := range []struct {
		what, method, path, body string
		headers                  []string
	}{
		{"the authenticated user's repositories, the header naming upstream/u", http.MethodGet, "/user/repos", "", header},
		{"a code search of upstream/u", http.MethodGet, "/search/code?q=repo:upstream/u+secret", "", header},
		{"the installation's repositories, the header naming upstream/u", http.MethodGet, "/installation/repositories", "", header},
		{"the notifications, the header naming upstream/u", http.MethodGet, "/notifications", "", header},
		{"the organization upstream", http.MethodGet, "/orgs/upstream", "", nil},
		{"the user upstream's repositories", http.MethodGet, "/users/upstream/repos", "", nil},
		{"upstream/u named by its id", http.MethodGet, "/repositories/303", "", nil},
		{"an Event Streams subscription to upstream/u's pull request", http.MethodPost, "/event-subscriptions", subscribe("https://github.com/upstream/u/pull/1"), nil},
	} {
		calls := len(rr.logs.calls())
		answer, body := rr.call(row.method, row.path, row.body, held, row.headers...)
		checkTokenRefused(t, rr, row.what, calls, answer, body, "path names")
	}
}

// TestAStoredTokenIsSentOnlyForGraphQLInsideItsServes: a GraphQL call goes under a stored token
// secret only where the repositories its document names, by name, by node id and by a search's
// repo: qualifiers, are each one the secret serves, it names no account alone, every node id it
// holds is one whose repository the broker reads, it is one operation, and its top selects none
// of resource, viewer, nodes, a search past a repository, or a fragment. Each is refused 403
// GITHUB_REPOSITORY_NOT_SERVED naming the part refused, before GitHub sees it; the controls go
// under the token. The named reverts: proxy-token-secret-account-names,
// proxy-token-secret-top-level-fields, proxy-token-secret-unqualified-search,
// proxy-token-secret-operations, proxy-token-secret-unread-node-ids and
// proxy-token-secret-top-level-spreads.
func TestAStoredTokenIsSentOnlyForGraphQLInsideItsServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	const repository = `repository(owner:"upstream",name:"u"){id}`
	pull := proxyrulestest.GitHubNodeID("PR", 303, 1)
	for i, row := range []struct {
		what, document, variables string
	}{
		{"a read of upstream/u by name", `query{` + repository + `}`, `{}`},
		{"a read of upstream/u's pull request by node id", `query($p:ID!){node(id:$p){id}}`, `{"p":"` + pull + `"}`},
		{"a search of upstream/u", `query{search(query:"repo:upstream/u secret",type:ISSUE,first:1){issueCount}}`, `{}`},
	} {
		answer, body := rr.call(http.MethodPost, "/graphql", graphQL(row.document, row.variables), held)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d %s; want it carried", row.what, answer.StatusCode, body)
		}
		checkAccountLine(t, row.what, rr.logs.callsAtLeast(t, i+1)[i], routedPublic, requests.SlotValue, "upstream", map[bool]string{true: "graphql", false: "node-id"}[i != 1], 0)
	}
	for _, row := range []struct {
		what, document, variables, says string
	}{
		{"the organization upstream alone", `query{organization(login:"upstream"){id}}`, `{}`, "upstream alone"},
		{"viewer beside upstream/u", `query{` + repository + ` viewer{login}}`, `{}`, "viewer"},
		{"resource beside upstream/u", `query{` + repository + ` resource(url:"https://github.com/acme/a"){__typename}}`, `{}`, "resource"},
		{"nodes beside upstream/u", `query($ids:[ID!]!){` + repository + ` nodes(ids:$ids){id}}`, `{"ids":["` + pull + `"]}`, "nodes"},
		{"a search of no repository beside upstream/u", `query{` + repository + ` search(query:"secret",type:REPOSITORY,first:1){repositoryCount}}`, `{}`, "search"},
		{"a search of the owner upstream", `query{search(query:"org:upstream secret",type:REPOSITORY,first:1){repositoryCount}}`, `{}`, "search"},
		{"two operations", `query A{` + repository + `} query B{viewer{login}}`, `{}`, "operations"},
		{"a project's node id beside upstream/u", `query($p:ID!){` + repository + ` node(id:$p){id}}`, `{"p":"` + proxyrulestest.GitHubNodeID("PVT", 303, 9) + `"}`, "node id"},
		{"a fragment at the top beside upstream/u", `query{...on Query{viewer{login}} ` + repository + `}`, `{}`, "fragment"},
	} {
		calls := len(rr.logs.calls())
		answer, body := rr.call(http.MethodPost, "/graphql", graphQL(row.document, row.variables), held)
		checkTokenRefused(t, rr, row.what, calls, answer, body, row.says)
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
