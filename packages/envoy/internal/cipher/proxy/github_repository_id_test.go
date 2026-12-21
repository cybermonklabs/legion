// packages/envoy/internal/cipher/proxy/github_repository_id_test.go
//
// The rows about a request that names its repository only by the repository's own node id, as
// gh pr create and gh issue create do (input.repositoryId), in today's form and in the legacy one.
package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestCreatePullRequestByRepositoryIDGoesToItsInstallation: gh pr create and gh issue create send
// gh's own documents, which name their repository only by input.repositoryId, a repository's node
// id: R_ and the array [0, repository id] of two, not three. Each goes under the installation of
// that repository's account, and so does an issue whose repositoryId is the repository's legacy
// id ("010:Repository1415231272") written with dots, which GitHub reads as the id written plainly.
// The named reverts: proxy-node-id-array-of-three-only and proxy-node-id-legacy-strict.
func TestCreatePullRequestByRepositoryIDGoesToItsInstallation(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	repository := proxyrulestest.GitHubRepositoryNodeID(1415231272)
	const legacy = "MDEw.OlJl.cG9z.aXRv.cnkx.NDE1.MjMx.Mjcy"
	for i, row := range []struct{ field, body string }{
		{"createPullRequest", graphQL(ghPullRequestCreate, `{"input":{"repositoryId":"`+repository+`","title":"t","body":"b","baseRefName":"main","headRefName":"topic"}}`)},
		{"createIssue", graphQL(ghIssueCreate, `{"input":{"repositoryId":"`+repository+`","title":"t","body":"b"}}`)},
		{"createIssue", graphQL(ghIssueCreate, `{"input":{"repositoryId":"`+legacy+`","title":"t","body":"b"}}`)},
	} {
		before := len(rr.stand.Calls())
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, rr.holder(routedApp, "acme"))
		if answer.StatusCode != http.StatusOK || !strings.Contains(body, "https://github.com/beta/b/") {
			t.Fatalf("%s answered %d %s; want 200 and beta/b's new object", row.field, answer.StatusCode, body)
		}
		calls := rr.standCalls(before)
		if last := calls[len(calls)-1]; last.GraphQL != row.field || last.Installation != 7002 {
			t.Errorf("%s: the stand saw %+v; want it under beta's installation 7002", row.field, last)
		}
		checkAccountLine(t, row.field, rr.logs.callsAtLeast(t, i+1)[i], routedApp, requests.GitHubSlot("beta"), "beta", "node-id", 7002)
	}
}
