//go:build testhooks

package api

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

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
