//go:build !race && testhooks

package documents_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

//nolint:paralleltest // the open document and the edit's copy each hold a history of a million items.
func TestAnEditPastTheCapClosesAKeptDocumentFirst(t *testing.T) {
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock: clocktest.New(time.Now()), DocumentTestHooks: true, OpenDocumentsLimit: 1 << 40,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "KEEP", "A document at the decode cap", "Spec paragraph.\n")
	document := agentDocument{handler: handler, database: database, documents: deps.Docs.(*docs.Service),
		artifactID: testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Seed paragraph.\n").ID}
	testserver.AwaitSettledDocuments(t, database)
	history := docstest.HistoryBelowDecodeCap(t, "Kept paragraph.\n\nEditable paragraph.", uint64(docs.MaxUpdateItems()))
	if _, err := docs.NewPgVersioned(database).AppendUpdate(t.Context(), document.artifactID, history); err != nil {
		t.Fatalf("append the history just below the decode cap: %v", err)
	}
	document.mustEdit(t, agent, "Editable paragraph.", "Edited paragraph.")
	testserver.AwaitSettledDocuments(t, database)
	document.requireOpen(t, "at the cap", true, "after its agent's edit and the save")
	if figures := document.documents.RoomFigures(); figures.KeptRooms != 1 {
		t.Fatalf("kept_rooms is %d after the agent's edit, want 1, or nothing here is tested", figures.KeptRooms)
	}

	document.mustEdit(t, next, "Edited paragraph.", "Revised paragraph.\n\n"+strings.Repeat("z\n\n", 8192))
	if rows := updateRowCounts(t, database, []string{document.artifactID})[document.artifactID]; rows != 1 {
		t.Errorf("the edit past the cap left %d stored rows, want the one of a rebuilt history", rows)
	}
	document.requireOpen(t, "at the cap", false, "after the edit that rebuilt it")
	requireReadsWhatIsStored(t, handler, database, document.artifactID, "Kept paragraph.", "Revised paragraph.")
}
