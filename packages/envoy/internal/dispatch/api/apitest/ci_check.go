//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	CiCheckRun             = "go-test"
	CiCheckNegativeControl = "Break the build and watch the run fail."
)

const (
	CiCheckKept     = `negative_control="` + CiCheckNegativeControl + `" ci_check="` + CiCheckRun + `"`
	CiCheckOrdinary = `negative_control="` + CiCheckNegativeControl + `"`
)

func CiCheckBlock(id, attributes string) string {
	return ":::check{#" + id + " " + attributes + "}\nThe server builds at the head.\n:::\n"
}

// IndexedCheckWords is the version the block index last changed the check in and the sum of its
// text there: the words a result recorded by hand against it names.
func IndexedCheckWords(t *testing.T, database *store.Store, artifactID, blockID string) (int, string) {
	t.Helper()
	var version int
	var sum string
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_version, text_sha256 from document_blocks where artifact_id = $1::uuid and block_id = $2
	`, artifactID, blockID).Scan(&version, &sum); err != nil {
		t.Fatalf("read the block index's version and text sum of %s: %v", blockID, err)
	}
	return version, sum
}

// SeedHandResult stores a tester's pass at HeadCommit against the check's words of version and
// sum, as a result recorded by hand before the rules of ci_check judged it.
func SeedHandResult(t *testing.T, database *store.Store, issueKey, artifactID, blockID string, version int, sum string) {
	t.Helper()
	SeedExec(t, database, "a result recorded by hand against "+blockID, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, $3, $4, $5, 'tester', $6, 'pass', '{"kind":"user","id":"alice"}')`,
		issueKey, artifactID, blockID, version, sum, HeadCommit)
}

func UploadVerification(t *testing.T, handler http.Handler, issueKey, content string) *httptest.ResponseRecorder {
	t.Helper()
	artifacts := "/api/v1/issues/" + issueKey + "/artifacts"
	return DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "verification.md", "content": content,
		"precondition": UploadBaseNamed(t, handler, artifacts, "verification.md"),
	}, "alice")
}

func ApplyOp(t *testing.T, handler http.Handler, artifactID string, op map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return EditDocument(t, handler, artifactID, map[string]any{"ops": []map[string]any{op}})
}

// ApplyOpFrom is ApplyOp with the precondition that the caller read.
func ApplyOpFrom(t *testing.T, handler http.Handler, artifactID string, precondition map[string]string, op map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return EditDocument(t, handler, artifactID, map[string]any{"ops": []map[string]any{op}, "precondition": precondition})
}
