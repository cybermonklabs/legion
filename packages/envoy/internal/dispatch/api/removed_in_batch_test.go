package api

import (
	"net/http"
	"testing"
	"time"
)

const removedInBatchSpec = "Intro.\n\n- old one\n- old two\n\nAfter.\n"

func postEdits(t *testing.T, handler http.Handler, artifactID string, ops []map[string]any) (int, string, string) {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops":   ops,
		"actor": sessionActor(),
	})
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	return response.Code, body.Code, body.Error
}

func TestAnOperationWhoseBlockAnEarlierOperationRemovedIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "BATCH", "Removed in the batch", removedInBatchSpec)
	list := paragraphIDOf(t, handler, issue.PrimaryArtifactID, "- old one\n- old two")
	before, versions := documentMarkdown(t, handler, issue.PrimaryArtifactID), len(documentVersions(t, handler, issue.PrimaryArtifactID))
	status, code, refusal := postEdits(t, handler, issue.PrimaryArtifactID, []map[string]any{
		{"op": "replace", "find": "Intro.", "with": "Opening."},
		{"op": "delete", "block": list},
		{"op": "insert", "after": "block:" + list, "markdown": "- new"},
	})
	if status != http.StatusNotFound || code != "TARGET_NOT_FOUND" {
		t.Fatalf("insert after a block the batch deleted: status=%d code=%q error=%q, want 404 TARGET_NOT_FOUND", status, code, refusal)
	}
	if after := documentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("document after the refused batch = %q, want %q unchanged", after, before)
	}
	if after := len(documentVersions(t, handler, issue.PrimaryArtifactID)); after != versions {
		t.Fatalf("versions after the refused batch = %d, want %d", after, versions)
	}
}

func TestAListInsertedAfterAListTheSameEditDeletesIsKept(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "BATCH", "Kept in the batch", removedInBatchSpec)
	list := paragraphIDOf(t, handler, issue.PrimaryArtifactID, "- old one\n- old two")
	if status, code, refusal := postEdits(t, handler, issue.PrimaryArtifactID, []map[string]any{
		{"op": "insert", "after": "block:" + list, "markdown": "- new one\n- new two"},
		{"op": "delete", "block": list},
	}); status != http.StatusOK {
		t.Fatalf("insert after a list, then delete it: status=%d code=%q error=%q, want 200", status, code, refusal)
	}
	if after, want := documentMarkdown(t, handler, issue.PrimaryArtifactID), "Intro.\n\n- new one\n- new two\n\nAfter.\n"; after != want {
		t.Fatalf("document after the batch = %q, want %q", after, want)
	}
}

func TestADeleteNamingBothABlockAndAFindIsRefused(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "BATCH", "Both fields", removedInBatchSpec)
	status, code, refusal := postEdits(t, handler, issue.PrimaryArtifactID, []map[string]any{
		{"op": "delete", "block": "gone", "find": "Intro."},
	})
	if status != http.StatusBadRequest || code != "INVALID_OP" {
		t.Fatalf("a delete naming both fields: status=%d code=%q error=%q, want 400 INVALID_OP", status, code, refusal)
	}
}
