//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type MarksRig struct {
	Handler  http.Handler
	Database *store.Store
	Document string
	Result   string
	Settler  *delivery.CheckStatesSettlerForTest
}

func NewMarksRig(t *testing.T, issues int) *MarksRig {
	t.Helper()
	handler, database, _ := NewTestServer(t, TestServerOptions{})
	return SeedMarksRig(t, handler, database, issues)
}

// SeedMarksRig is NewMarksRig on handler and database: a rig whose daemon records a test sends
// through a DaemonStepHandler it built itself.
func SeedMarksRig(t *testing.T, handler http.Handler, database *store.Store, issues int) *MarksRig {
	t.Helper()
	r := &MarksRig{Handler: handler, Database: database}
	r.Project(t, apitest.MarksProject, apitest.MarksOwnRepo)
	for n := 1; n <= issues; n++ {
		r.FileIssue(t, apitest.MarksProject, n)
	}
	return r
}

func (r *MarksRig) Project(t *testing.T, key, repo string) {
	t.Helper()
	if response := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key + " project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	SetDefaultRepository(t, r.Handler, key, repo)
}

func (r *MarksRig) FileIssue(t *testing.T, project string, n int) {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": fmt.Sprintf("Issue %d of %s", n, project),
		"spec": fmt.Sprintf("The spec of issue %d of %s.\n", n, project), "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("file issue %d of %s: status=%d body=%s", n, project, response.Code, response.Body.String())
	}
	if key, want := apitest.DecodeBody[model.Issue](t, response).Key, fmt.Sprintf("%s-%d", project, n); key != want {
		t.Fatalf("filed %s, want %s", key, want)
	}
}

func (r *MarksRig) OtherProject(t *testing.T) {
	t.Helper()
	r.Project(t, apitest.MarksOtherProject, apitest.MarksOtherRepo)
	r.FileIssue(t, apitest.MarksOtherProject, 1)
}

func (r *MarksRig) Exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.Database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r *MarksRig) Head(t *testing.T, repo string, number int, sha, state, issue string) {
	t.Helper()
	r.Exec(t, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
		values ($1, $2, $3, $4, nullif($5, ''), now())`, repo, number, sha, state, issue)
}

func (r *MarksRig) Link(t *testing.T, issue, url string) {
	t.Helper()
	r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
}

func (r *MarksRig) FormerHead(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	r.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, now())`,
		repo, number, sha)
}

func (r *MarksRig) FormerHeads(t *testing.T) []string {
	t.Helper()
	rows, err := r.Database.Pool.Query(context.Background(),
		`select repo || '#' || number || '@' || head_sha from pull_request_former_heads order by 1`)
	if err != nil {
		t.Fatalf("read the former heads: %v", err)
	}
	defer rows.Close()
	var heads []string
	for rows.Next() {
		var head string
		if err := rows.Scan(&head); err != nil {
			t.Fatalf("read a former head: %v", err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the former heads: %v", err)
	}
	return heads
}

func (r *MarksRig) UploadVerification(t *testing.T, text string) {
	t.Helper()
	r.Document = apitest.UploadDocument(t, r.Handler, "/api/v1/issues/ACME-1", "verification.md", text).Artifact.ID
}

func (r *MarksRig) CheckBlocks(t *testing.T, document string) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select count(*) from document_blocks where artifact_id = $1::uuid and type = 'check'`, document).Scan(&count); err != nil {
		t.Fatalf("count the check blocks of %s: %v", document, err)
	}
	return count
}

func (r *MarksRig) VerificationWithChild(t *testing.T) {
	t.Helper()
	r.UploadVerification(t, apitest.MarksVerification)
	r.Exec(t, `update issues set parent_key = 'ACME-1' where key = 'ACME-2'`)
}

func (r *MarksRig) RecordChildFail(t *testing.T) {
	t.Helper()
	recorded := apitest.RecordResultAsSession(t, r.Handler, "ACME-2", "ses-worker",
		apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1}))
	if recorded.CheckIssueKey != "ACME-1" {
		t.Fatalf("ACME-2's result stands against %s's check, want ACME-1's", recorded.CheckIssueKey)
	}
	r.Result = recorded.ID
}

func (r *MarksRig) StoredPass(t *testing.T, issue, repo string) {
	t.Helper()
	document := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.MarksVerification).Artifact.ID
	AwaitSettledDocuments(t, r.Database)
	var result string
	if err := r.Database.Pool.QueryRow(context.Background(), `
		insert into check_results (
			issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor, commit_repo)
		select $1, $1, b.artifact_id, b.block_id, b.changed_version, b.text_sha256,
			'tester', $2, 'pass', '{"kind":"user","id":"alice"}', nullif($3, '')
		from document_blocks b where b.artifact_id = $4::uuid and b.block_id = 'k1'
		returning id::text`, issue, apitest.HeadCommit, repo, document).Scan(&result); err != nil {
		t.Fatalf("store the pass of %s's k1 at %s@%s: %v", issue, repo, apitest.HeadCommit, err)
	}
}
