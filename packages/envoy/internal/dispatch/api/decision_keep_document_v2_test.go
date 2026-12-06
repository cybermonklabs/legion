package api

// decision_keep_document_v2_test.go holds R11 of dispatch://INFRA-4771 (check c-decision-keep):
// PUT /api/v2/artifacts/{id}/decisions/{block_id}/state keeps the decision the document {id} holds
// at the block id, through the same Go as POST /api/v1/artifacts/{id}/blocks/{block_id}/keep,
// while PUT /api/v2/issues/{key}/decisions/{block_id}/state keeps the oldest of the issue's
// documents that holds a decision at the block id.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// documentKeepDecision is an agent's document holding one decision at block d1, in words of its
// own, so two such documents' decisions carry two text sums.
func documentKeepDecision(words string) string {
	return ":::decision{#d1}\n" + words + "\n:::\n"
}

// c-decision-keep. Two documents of one issue, first.md and then second.md, each hold an agent's
// decision at block d1; the issue's spec, older than both, holds none there.
//   - The document route of second.md keeps second.md's d1 and leaves first.md's unkept, with the
//     keep POST /api/v1/artifacts/{id}/blocks/{block_id}/keep records for that decision: the same
//     members, the same document, block, version and keeper. Sent again by the person who kept it,
//     it answers the keep and writes nothing, as the issue route does.
//   - The issue route finds the oldest document's d1, first.md's: second.md's sum is 409
//     DECISION_CHANGED there, and first.md's keeps first.md's d1.
//   - The document route of no document is 404 ARTIFACT_NOT_FOUND, and of the spec, which holds no
//     decision at d1, 404 BLOCK_NOT_FOUND; neither writes a keep.
func TestTheDocumentKeepKeepsThatDocumentsDecision(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	for _, document := range []struct{ name, words string }{
		{"first.md", "The first document chooses REST."},
		{"second.md", "The second document chooses gRPC."},
	} {
		agentUploadAs(t, handler, issue.Key, document.name, documentKeepDecision(document.words), nil)
	}
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	first := readDecisionDocument(t, database, issue.Key, "first-md")
	second := readDecisionDocument(t, database, issue.Key, "second-md")

	// d1 of a document in entries, a Decisions read: its text sum, and the keep it holds.
	decisionOf := func(entries []decisionEntry, document decisionDocument) decisionEntry {
		t.Helper()
		return requireEntry(t, entries, "d1 of "+document.refKey, refs.BlockNodeKind+":"+document.address("d1"))
	}
	entries := readEntries(t, handler, issue.Key)
	firstSum, secondSum := decisionOf(entries, first).TextSHA256, decisionOf(entries, second).TextSHA256
	if firstSum == secondSum {
		t.Fatalf("the two documents' d1 read one text sum %s: this case needs two decisions", firstSum)
	}
	// written counts the keeps the issue's documents hold and the decision.kept events.
	written := func() int {
		t.Helper()
		var held int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from decision_keeps where artifact_id = any($1::uuid[])) +
			       (select count(*) from events where type = 'decision.kept' and issue_key = $2)
		`, []string{spec.id, first.id, second.id}, issue.Key).Scan(&held); err != nil {
			t.Fatalf("count the keeps written: %v", err)
		}
		return held
	}
	documentKeep := func(id, sum string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+id+"/decisions/d1/state",
			map[string]any{"state": "kept", "text_sha256": sum}, "alice")
	}
	issueKeep := func(sum string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/decisions/d1/state",
			map[string]any{"state": "kept", "text_sha256": sum}, "alice")
	}
	members := func(what string, response *httptest.ResponseRecorder) map[string]json.RawMessage {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", what, response.Code, response.Body.String())
		}
		return decodeBody[map[string]json.RawMessage](t, response)
	}

	for _, refused := range []struct{ name, id, code string }{
		{"no document at all", uuid.NewString(), "ARTIFACT_NOT_FOUND"},
		{"a document with no decision at the block id", spec.id, "BLOCK_NOT_FOUND"},
	} {
		response := documentKeep(refused.id, secondSum)
		if code := decodeBody[refusalAnswer](t, response).Code; response.Code != http.StatusNotFound || code != refused.code {
			t.Errorf("the document keep of %s answered %d %s, want 404 %s: %s", refused.name, response.Code, code, refused.code, response.Body.String())
		}
	}
	if held := written(); held != 0 {
		t.Fatalf("the refused keeps wrote %d decision_keeps rows and decision.kept events, want none", held)
	}

	v2Answer := documentKeep(second.id, secondSum)
	v2 := members("the document keep of second.md", v2Answer)
	kept := decodeBody[model.DecisionKeep](t, v2Answer)
	if kept.ArtifactID != second.id || kept.BlockID != "d1" || kept.KeptBy != "alice" {
		t.Errorf("the document keep of second.md answered the keep %+v, want second.md's d1 (%s) kept by alice", kept, second.id)
	}
	entries = readEntries(t, handler, issue.Key)
	if held := decisionOf(entries, second).Kept; held == nil || held.KeptBy != "alice" {
		t.Errorf("second.md's d1 after its document keep holds the keep %+v, want alice's", held)
	}
	if held := decisionOf(entries, first).Kept; held != nil {
		t.Errorf("first.md's d1 after the document keep of second.md holds the keep %+v, want none", held)
	}

	// The /api/v1 keep of the same decision records the same keep: the same members, and each the
	// same but the time it was made.
	v1Answer := dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+second.id+"/blocks/d1/keep", map[string]any{"text_sha256": secondSum}, "alice")
	v1 := members("the /api/v1 keep of second.md's d1", v1Answer)
	if !slices.Equal(slices.Sorted(maps.Keys(v2)), slices.Sorted(maps.Keys(v1))) {
		t.Errorf("the document keep answered the members %v and the /api/v1 keep %v, want the same", slices.Sorted(maps.Keys(v2)), slices.Sorted(maps.Keys(v1)))
	}
	for member := range maps.Keys(v1) {
		if member != "kept_at" && string(v1[member]) != string(v2[member]) {
			t.Errorf("the document keep answered %s %s and the /api/v1 keep %s, want the same", member, v2[member], v1[member])
		}
	}
	if v1KeptAt := decodeBody[model.DecisionKeep](t, v1Answer).KeptAt; v1KeptAt.Before(kept.KeptAt) {
		t.Errorf("the /api/v1 keep was made at %v, want at or after the document keep's %v", v1KeptAt, kept.KeptAt)
	}

	// The same keep again by the person who kept it answers the keep and writes nothing.
	before := written()
	if again := members("the document keep of second.md again", documentKeep(second.id, secondSum)); string(again["kept_by"]) != `"alice"` ||
		string(again["artifact_id"]) != string(v1["artifact_id"]) {
		t.Errorf("the document keep sent again answered %v, want second.md's keep by alice", again)
	}
	if after := written(); after != before {
		t.Errorf("the document keep sent again by the person who kept it wrote %d keeps and events, want none", after-before)
	}

	// The issue route finds the oldest document that holds a decision at d1, first.md.
	if changed := issueKeep(secondSum); changed.Code != http.StatusConflict || decodeBody[refusalAnswer](t, changed).Code != "DECISION_CHANGED" {
		t.Errorf("the issue keep with second.md's sum answered %d %s, want 409 DECISION_CHANGED: it reads first.md's d1", changed.Code, changed.Body.String())
	}
	oldest := members("the issue keep with first.md's sum", issueKeep(firstSum))
	if string(oldest["artifact_id"]) != `"`+first.id+`"` || string(oldest["block_id"]) != `"d1"` {
		t.Errorf("the issue keep answered %v, want first.md's d1 (%s), the oldest document's", oldest, first.id)
	}
	if held := decisionOf(readEntries(t, handler, issue.Key), first).Kept; held == nil || held.KeptBy != "alice" {
		t.Errorf("first.md's d1 after the issue keep holds the keep %+v, want alice's", held)
	}
}
