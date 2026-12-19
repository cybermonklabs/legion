//go:build testhooks

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A reopen follows the versions a settlement wrote while the issue was closed
// (docs.Service.FollowClosedIssueVersions): it moves the open approval request that names a
// document to the document's latest version, as that version's own write moves it on an open
// issue. A retired document takes no new text, and the reopen moves no request onto it. The
// approval request of notes.md waits on alice at version 1. The issue closes, and a browser edit
// the store admits inside the close margin is settled on the closed issue into version 2. notes.md
// is then retired, and the reopen through PATCH is taken: it restores the request still naming
// version 1 of the retired document, and appends no ask.edited.
func TestAReopenMovesNoApprovalRequestOntoTheClosedVersionOfARetiredDocument(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "An approval request on a document retired while closed", "Context\n")
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "Context\n")
	f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: notes.ID, clocks: []*clocktest.Fake{settles}}
	settleNow(t, documentService, database, issue.PrimaryArtifactID, settles)
	settleNow(t, documentService, database, notes.ID, settles)
	request := requestApproval(t, handler, notes.ID)
	named := request.Approval.Version

	f.peer = connectBrowserPeer(t, documentService, notes.ID)
	closeArtifactIssue(t, handler, issue.Key)
	settleNow(t, documentService, database, notes.ID, settles)
	closed := settleClosedEdit(t, f, replaceFirstParagraph("Context", "Context, edited in the margin"))
	if closed <= named {
		t.Fatalf("the closed issue's settlement left notes.md at version %d, want a version above the %d the request names", closed, named)
	}
	retireTestDocument(t, database, notes.ID)

	seq := latestIssueSeq(t, database, issue.Key)
	reopenAndSettle(t, f, issue.Key)
	if restored := readCarriedAsk(t, handler, request.ID); restored.Approval.Version != named {
		t.Fatalf("after the reopen the restored request names version %d of the retired notes.md, want version %d, the one it named before the close: FollowClosedIssueVersions moved it onto the retired document",
			restored.Approval.Version, named)
	}
	if ask := readBlockAsk(t, handler, request.ID); ask.State != "open" {
		t.Fatalf("after the reopen the approval request reads %s, want open", ask.State)
	}
	for _, event := range issueEventsAfter(t, database, issue.Key, seq) {
		if event.kind == "ask.edited" {
			t.Fatalf("the reopen appended %+v, want no ask.edited: no request moves onto a retired document", event)
		}
	}
}
