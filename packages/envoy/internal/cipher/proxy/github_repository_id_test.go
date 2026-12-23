// packages/envoy/internal/cipher/proxy/github_repository_id_test.go
//
// The rows about a request that names its repository only by the repository's own node id, as
// gh pr create and gh issue create do (input.repositoryId), in today's form and in the legacy one.
package proxy

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestCreatePullRequestByRepositoryIDGoesToItsInstallation: gh pr create and gh issue create send
// gh's own documents, which name their repository only by input.repositoryId, a repository's node
// id. Both creates use the repository's installation. Legacy variants cover Base64 padding,
// whitespace and dots, plus signed, separated and decimal-prefixed numbers.
//
// The named reverts: proxy-node-id-array-of-three-only, proxy-node-id-legacy-strict and
// proxy-node-id-legacy-exact-text.
// If this test fails because it is brittle, delete it.
func TestCreatePullRequestByRepositoryIDGoesToItsInstallation(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	repository := proxyrulestest.GitHubRepositoryNodeID(1900000202)
	issueBy := func(id string) string {
		return graphQL(ghIssueCreate, `{"input":{"repositoryId":"`+id+`","title":"t","body":"b"}}`)
	}
	rows := []struct{ what, field, body string }{
		{"a pull request by today's repository id", "createPullRequest", graphQL(ghPullRequestCreate, `{"input":{"repositoryId":"`+repository+`","title":"t","body":"b","baseRefName":"main","headRefName":"topic"}}`)},
		{"an issue by today's repository id", "createIssue", issueBy(repository)},
	}
	for _, legacy := range []struct{ what, id string }{
		{"written with dots", "MDEw.OlJl.cG9z.aXRv.cnkx.OTAw.MDAw.MjAy"},
		{"after a =", "=MDEwOlJlcG9zaXRvcnkxOTAwMDAwMjAy"},
		{"with a = after its first character", "M=DEwOlJlcG9zaXRvcnkxOTAwMDAwMjAy"},
		{"with a = after its fourth character", "MDEw=OlJlcG9zaXRvcnkxOTAwMDAwMjAy"},
		{"with a = after its fifth character", "MDEwO=lJlcG9zaXRvcnkxOTAwMDAwMjAy"},
		{"with AB after it, a NUL", "MDEwOlJlcG9zaXRvcnkxOTAwMDAwMjAyAB"},
		{"of a length of two digits", "MTA6UmVwb3NpdG9yeTE5MDAwMDAyMDI="},
		{"of a length after a space", "IDEwOlJlcG9zaXRvcnkxOTAwMDAwMjAy"},
		{"of a length after a sign", "KzEwOlJlcG9zaXRvcnkxOTAwMDAwMjAy"},
		{"of an id after a space", "MDEwOlJlcG9zaXRvcnkgMTkwMDAwMDIwMg=="},
		{"of an id after a sign", "MTA6UmVwb3NpdG9yeSsxOTAwMDAwMjAy"},
		{"of an id written with underscores", "MTA6UmVwb3NpdG9yeTFfOTAwXzAwMF8yMDI="},
		{"of an id followed by xyz", "MDEwOlJlcG9zaXRvcnkxOTAwMDAwMjAyeHl6"},
		{"of an id followed by .0", "MDEwOlJlcG9zaXRvcnkxOTAwMDAwMjAyLjA="},
		{"of an id followed by a space", "MDEwOlJlcG9zaXRvcnkxOTAwMDAwMjAyIA=="},
	} {
		rows = append(rows, struct{ what, field, body string }{"an issue by the legacy repository id " + legacy.what, "createIssue", issueBy(legacy.id)})
	}
	for _, text := range []string{"0d10:Repository1900000202", "10:Repository+0D1900000202"} {
		id := base64.StdEncoding.EncodeToString([]byte(text))
		rows = append(rows, struct{ what, field, body string }{"a legacy repository ID with a decimal prefix", "createIssue", issueBy(id)})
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
