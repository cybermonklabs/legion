package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// An agent's edit that a block schema install overtakes after it rendered answers a 503 whose
// words say to send the same request again, stores no version and appends no update, and leaves
// the document as it was; the same request sent again stores the edit in the installed schema's
// spelling.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditAnInstallOvertakesAnswersA503ToSendAgain(t *testing.T) {
	pmdoctest.UseBlockSchema(t, calloutKindCreatableFrom(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "SCHEMA", "An install during an edit", ":::callout{#c1}\nInside the callout.\n:::\n\nLast paragraph.\n")
	id := issue.PrimaryArtifactID
	updates := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, id).Scan(&count); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		return count
	}
	versions, appended := len(documentVersions(t, handler, id)), updates()
	installed := false
	service.OnWriteSchemaCheckForTest(func() {
		if !installed {
			installed = true
			if err := pmdoc.Install(calloutKindCreatableFrom(t, 1)); err != nil {
				t.Errorf("install the schema that makes callout's kind creatable: %v", err)
			}
		}
	})
	t.Cleanup(func() { service.OnWriteSchemaCheckForTest(nil) })
	ops := []map[string]any{{"op": "replace", "find": "Last paragraph.", "with": "Last paragraph, edited by an agent."}}
	status, code, refusal := postEdits(t, handler, id, ops)
	if status != http.StatusServiceUnavailable || refusal != docs.ErrSchemaChangedDuringWrite.Error() {
		t.Fatalf("an edit an install overtook answered %d %s %q, want 503 %q", status, code, refusal, docs.ErrSchemaChangedDuringWrite.Error())
	}
	if after := len(documentVersions(t, handler, id)); after != versions {
		t.Errorf("the refused edit left %d versions, want the %d before it", after, versions)
	}
	if after := updates(); after != appended {
		t.Errorf("the refused edit left %d updates, want the %d before it", after, appended)
	}
	if markdown := documentMarkdown(t, handler, id); strings.Contains(markdown, "edited by an agent") {
		t.Errorf("the refused edit's text is in the document: %q", markdown)
	}
	if status, code, refusal := postEdits(t, handler, id, ops); status != http.StatusOK {
		t.Fatalf("the same edit sent again answered %d %s %q, want 200", status, code, refusal)
	}
	if markdown := documentMarkdown(t, handler, id); !strings.Contains(markdown, "edited by an agent") || !strings.Contains(markdown, `kind="note"`) {
		t.Errorf("after the edit sent again the document is %q, want the edit in the installed schema's spelling", markdown)
	}
	if after := len(documentVersions(t, handler, id)); after != versions+1 {
		t.Errorf("the edit sent again left %d versions, want %d", after, versions+1)
	}
}
