//go:build testhooks

package testserver

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func IdOf(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("the seeded %s has no id: %s", what, response.Body.String())
	}
	return id
}

func (g *DriveGitHub) ServeDriveResults(issues map[string]string) {
	issues = maps.Clone(issues)
	g.answersPulls(func(repo, sha string) string {
		issue, known := issues[repo]
		if !known || sha != apitest.HeadCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
			"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
			"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
			issue+" the work", repo, apitest.BaseMergeCommit, apitest.HeadCommit, repo)
	})
	g.answersCompare(func(base, head string) string {
		if base == "main" && (head == apitest.IntegrationCommit || head == apitest.MergeCommit) {
			return "behind"
		}
		return "diverged"
	})
}
