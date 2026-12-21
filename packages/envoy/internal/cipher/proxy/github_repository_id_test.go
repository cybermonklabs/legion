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
// id, the base64 of "010:Repository1415231272", in each form GitHub resolves to beta/b (2026-12-21
// probes of node(id:)): written with dots; with a "=" where a group of four holds its first or
// second character, which Ruby's unpack("m") drops; with a byte after it that decodes to a NUL;
// and the base64 of the text with a length of two digits, or after a space or a sign, and with an
// id after a space or a sign, written with underscores, or followed by other text, all of which
// Ruby's String#to_i reads as GitHub does.
//
// The named reverts: proxy-node-id-array-of-three-only, proxy-node-id-legacy-strict and
// proxy-node-id-legacy-exact-text.
func TestCreatePullRequestByRepositoryIDGoesToItsInstallation(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	repository := proxyrulestest.GitHubRepositoryNodeID(1415231272)
	issueBy := func(id string) string {
		return graphQL(ghIssueCreate, `{"input":{"repositoryId":"`+id+`","title":"t","body":"b"}}`)
	}
	rows := []struct{ what, field, body string }{
		{"a pull request by today's repository id", "createPullRequest", graphQL(ghPullRequestCreate, `{"input":{"repositoryId":"`+repository+`","title":"t","body":"b","baseRefName":"main","headRefName":"topic"}}`)},
		{"an issue by today's repository id", "createIssue", issueBy(repository)},
	}
	for _, legacy := range []struct{ what, id string }{
		{"written with dots", "MDEw.OlJl.cG9z.aXRv.cnkx.NDE1.MjMx.Mjcy"},
		{"after a =", "=MDEwOlJlcG9zaXRvcnkxNDE1MjMxMjcy"},
		{"with a = after its first character", "M=DEwOlJlcG9zaXRvcnkxNDE1MjMxMjcy"},
		{"with a = after its fourth character", "MDEw=OlJlcG9zaXRvcnkxNDE1MjMxMjcy"},
		{"with a = after its fifth character", "MDEwO=lJlcG9zaXRvcnkxNDE1MjMxMjcy"},
		{"with AB after it, a NUL", "MDEwOlJlcG9zaXRvcnkxNDE1MjMxMjcyAB"},
		{"of a length of two digits", "MTA6UmVwb3NpdG9yeTE0MTUyMzEyNzI="},
		{"of a length after a space", "IDEwOlJlcG9zaXRvcnkxNDE1MjMxMjcy"},
		{"of a length after a sign", "KzEwOlJlcG9zaXRvcnkxNDE1MjMxMjcy"},
		{"of an id after a space", "MDEwOlJlcG9zaXRvcnkgMTQxNTIzMTI3Mg=="},
		{"of an id after a sign", "MTA6UmVwb3NpdG9yeSsxNDE1MjMxMjcy"},
		{"of an id written with underscores", "MTA6UmVwb3NpdG9yeTFfNDE1XzIzMV8yNzI="},
		{"of an id followed by xyz", "MDEwOlJlcG9zaXRvcnkxNDE1MjMxMjcyeHl6"},
		{"of an id followed by .0", "MDEwOlJlcG9zaXRvcnkxNDE1MjMxMjcyLjA="},
		{"of an id followed by a space", "MDEwOlJlcG9zaXRvcnkxNDE1MjMxMjcyIA=="},
	} {
		rows = append(rows, struct{ what, field, body string }{"an issue by the legacy repository id " + legacy.what, "createIssue", issueBy(legacy.id)})
	}
	for _, row := range rows {
		before, lines := len(rr.stand.Calls()), len(rr.logs.calls())
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, rr.holder(routedApp, "acme"))
		if answer.StatusCode != http.StatusOK || !strings.Contains(body, "https://github.com/beta/b/") {
			t.Errorf("%s answered %d %s; want 200 and beta/b's new object", row.what, answer.StatusCode, body)
			continue
		}
		calls := rr.standCalls(before)
		if last := calls[len(calls)-1]; last.GraphQL != row.field || last.Installation != 7002 {
			t.Errorf("%s: the stand saw %+v; want it under beta's installation 7002", row.what, last)
		}
		checkAccountLine(t, row.what, rr.logs.callsAtLeast(t, lines+1)[lines], routedApp, requests.GitHubSlot("beta"), "beta", "node-id", 7002)
	}
}
