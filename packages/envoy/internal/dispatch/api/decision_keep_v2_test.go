package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestArtifactDecisionKeepV2TargetsTheChosenDocument(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	const block = "shared"
	agentUploadAs(t, tour.handler, issue.Key, "first.md", ":::decision{#shared}\nUse the same transport.\n:::\n", nil)
	agentUploadAs(t, tour.handler, issue.Key, "second.md", ":::decision{#shared}\nUse the same transport.\n:::\n", nil)
	first := readDecisionDocument(t, tour.database, issue.Key, "first-md")
	second := readDecisionDocument(t, tour.database, issue.Key, "second-md")
	read := func(documentID string) decisionEntry {
		t.Helper()
		for _, entry := range readEntries(t, tour.handler, issue.Key) {
			if entry.Document != nil && entry.Document.ArtifactID == documentID && entry.Document.BlockID == block {
				return entry
			}
		}
		t.Fatalf("no decision %q in document %s", block, documentID)
		return decisionEntry{}
	}
	firstEntry, secondEntry := read(first.id), read(second.id)
	if firstEntry.TextSHA256 == "" || firstEntry.TextSHA256 != secondEntry.TextSHA256 || firstEntry.Ref == secondEntry.Ref {
		t.Fatalf("fixture needs distinct references with identical digests, got %+v and %+v", firstEntry, secondEntry)
	}

	v1Path := "/api/v1/artifacts/" + second.id + "/blocks/" + block + "/keep"
	old := dispatchRequest(t, tour.handler, http.MethodPost, v1Path, map[string]string{"text_sha256": secondEntry.TextSHA256}, "alice")
	if old.Code != http.StatusOK {
		t.Fatalf("v1 document keep: %d %s", old.Code, old.Body)
	}
	want := decodeBody[model.DecisionKeep](t, old)
	if want.ArtifactID != second.id || want.BlockID != block || want.KeptBy != "alice" {
		t.Fatalf("v1 keep returned %+v for the second decision", want)
	}
	stored, err := headingKeep(t.Context(), tour.database.Pool, second.id, block)
	if err != nil || stored == nil || stored.TextSHA256 != secondEntry.TextSHA256 {
		t.Fatalf("the v1 keep stored %+v, %v; want the second decision's digest %s", stored, err, secondEntry.TextSHA256)
	}
	v2Body := map[string]string{"state": "kept", "text_sha256": secondEntry.TextSHA256}
	path := "/api/v2/artifacts/" + second.id + "/decisions/" + block + "/state"
	before := tour.eventCount(t, issue.Key, "decision.kept")
	retry := dispatchRequest(t, tour.handler, http.MethodPut, path, v2Body, "alice")
	if retry.Code != http.StatusOK {
		t.Fatalf("v2 repeat of the same keep: %d %s, want the v1 keep %s", retry.Code, retry.Body, old.Body)
	}
	repeated := decodeBody[struct {
		model.DecisionKeep
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, retry)
	if repeated.DecisionKeep != want {
		t.Fatalf("v2 keep = %+v, want the v1 keep %+v", repeated.DecisionKeep, want)
	}
	if recipients := repeated.Recipients; recipients == nil || !recipients.Known || len(recipients.Items) != 0 || len(recipients.EventIDs) != 0 {
		t.Fatalf("repeating the keep returned %+v, want known empty write recipients", recipients)
	}
	if after := tour.eventCount(t, issue.Key, "decision.kept"); after != before {
		t.Fatalf("repeating the same keep appended %d events", after-before)
	}

	kept := dispatchRequest(t, tour.handler, http.MethodPut, path, v2Body, "bob")
	if kept.Code != http.StatusOK {
		t.Fatalf("v2 document keep: %d %s", kept.Code, kept.Body)
	}
	if got := decodeBody[model.DecisionKeep](t, kept); got.ArtifactID != second.id || got.BlockID != block || got.KeptBy != "bob" {
		t.Fatalf("v2 document keep returned %+v, want Bob's keep of the second decision", got)
	}
	if earlier, later := read(first.id).Kept, read(second.id).Kept; earlier != nil || later == nil || later.KeptBy != "bob" {
		t.Fatalf("after the document keep: first %+v and second %+v, want only Bob's keep", earlier, later)
	}

	issuePath := "/api/v2/issues/" + issue.Key + "/decisions/" + block + "/state"
	legacy := dispatchRequest(t, tour.handler, http.MethodPut, issuePath, v2Body, "alice")
	if legacy.Code != http.StatusOK {
		t.Fatalf("issue-addressed keep: %d %s", legacy.Code, legacy.Body)
	}
	if got := decodeBody[model.DecisionKeep](t, legacy); got.ArtifactID != first.id {
		t.Fatalf("issue-addressed keep returned %+v, want the oldest document %s", got, first.id)
	}
	if earlier, later := read(first.id).Kept, read(second.id).Kept; earlier == nil || earlier.KeptBy != "alice" || later == nil || later.KeptBy != "bob" {
		t.Fatalf("after the issue keep: first %+v and second %+v, want Alice's and Bob's respective keeps", earlier, later)
	}
}

func TestArtifactDecisionKeepV2RefusesWithoutWriting(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	agentUploadAs(t, tour.handler, issue.Key, "choice.md", ":::decision{#d1}\nUse this transport.\n:::\n", nil)
	document := readDecisionDocument(t, tour.database, issue.Key, "choice-md")
	for _, row := range []struct {
		name, id, block, state, sum, code string
		status                            int
	}{
		{"unknown document", "f8abf254-401e-4739-bb38-87e4dc34e4b9", "d1", "kept", "digest", "ARTIFACT_NOT_FOUND", http.StatusNotFound},
		{"missing decision", document.id, "absent", "kept", "digest", "BLOCK_NOT_FOUND", http.StatusNotFound},
		{"changed decision", document.id, "d1", "kept", "stale", "DECISION_CHANGED", http.StatusConflict},
		{"missing digest", document.id, "d1", "kept", "", "INVALID_KEEP", http.StatusBadRequest},
		{"unknown state", document.id, "d1", "reopened", "digest", "STATE_INVALID", http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := dispatchRequest(t, tour.handler, http.MethodPut,
				"/api/v2/artifacts/"+row.id+"/decisions/"+row.block+"/state",
				map[string]string{"state": row.state, "text_sha256": row.sum}, "alice")
			if response.Code != row.status || decodeBody[errorBody](t, response).Code != row.code {
				t.Fatalf("keep: %d %s, want %d %s", response.Code, response.Body, row.status, row.code)
			}
		})
	}
	if count := tour.eventCount(t, issue.Key, "decision.kept"); count != 0 {
		t.Fatalf("refused keeps appended %d events", count)
	}
}
