// packages/envoy/internal/cipher/proxy/github_variables_test.go
//
// The rows about which of a GraphQL request's variables name anything: the ones its document uses
// alone. GitHub runs a document with the variables it declares and ignores the rest of the
// request's variables, so a name in a variable the document never uses names nothing GitHub acts
// on, and the chooser reads none.
package proxy

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestVariablesTheDocumentDoesNotUseNameNoAccount: {viewer{login}} sent with the variables
// owner and repo, or repo written OWNER/REPO, or login, or a node id of acme's pull request, none
// of which its document uses, names no account and is refused GITHUB_ACCOUNT_UNNAMED before GitHub
// sees it. The control: the same variables used by the document name acme/a, and the call goes
// under acme's installation. The named revert: proxy-graphql-names-unused-variables.
// If this test fails because it is brittle, delete it.
func TestVariablesTheDocumentDoesNotUseNameNoAccount(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "beta")
	pull := proxyrulestest.GitHubNodeID("PR", 101, 7)
	answer, body := rr.call(http.MethodPost, "/graphql", graphQL(`{viewer{login}}`, `{}`), held)
	checkRefused(t, rr.rig, "a request with no repository or variables", answer, body, http.StatusBadRequest, refusedUnnamed)
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Fatalf("the request without variables reached the service: %+v; want no calls", calls)
	}
	if seen := rr.requests(); len(seen) != 0 {
		t.Fatalf("the forwarding service saw %d requests without variables; want none", len(seen))
	}
	for _, row := range []struct{ what, variables string }{
		{"owner and repo", `{"owner":"acme","repo":"a"}`},
		{"repo written OWNER/REPO", `{"repo":"acme/a"}`},
		{"login", `{"login":"acme"}`},
		{"a node id of acme's pull request", `{"id":"` + pull + `"}`},
	} {
		seen := len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", graphQL(`query{viewer{login}}`, row.variables), held)
		checkRefused(t, rr.rig, "{viewer{login}} with the unused variables "+row.what, answer, body, http.StatusBadRequest, refusedUnnamed)
		if calls := rr.standCalls(seen); len(calls) != 0 {
			t.Errorf("{viewer{login}} with the unused variables %s: the stand saw %+v; want nothing", row.what, calls)
		}
	}
	answer, body = rr.call(http.MethodPost, "/graphql", graphQL(`query($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){id}}`, `{"owner":"acme","repo":"a"}`), held)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the read of acme/a by the variables its document uses answered %d %s; want 200", answer.StatusCode, body)
	}
	checkAccountLine(t, "the read of acme/a by the variables its document uses", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("acme"), "acme", "graphql", 7001)
}
