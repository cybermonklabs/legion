//go:build testhooks

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// settleClosedEdit has alice's browser make edit in the spec of a closed issue, waits until the
// store holds it, which leaves the spec owed, and runs the resumption, which arms the spec's
// settlement on the closed issue. It waits until the spec owes nothing, moving f's clocks through
// that settlement (awaitOwingNothingOn), and answers the spec's latest version then.
func settleClosedEdit(t *testing.T, f closedEditFixture, edit func(*pmdoc.Node) error) int {
	t.Helper()
	stored := storedUpdateCount(t, f.database, f.spec)
	f.peer.edit(t, edit)
	f.peer.barrier(t)
	awaitStoredUpdates(t, f.database, f.spec, stored+1)
	if err := f.documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	awaitOwingNothingOn(t, f.database, f.spec, f.clocks...)
	return readApproval(t, f.handler, f.spec).Approval.LatestVersion
}

// reopenAndSettle reopens issue through PATCH /api/v1/issues/{key} as alice and runs the
// resumption, which arms the settlement of whatever the reopen left owed, as the room's next load
// or its timer would, and waits until the spec owes nothing, moving f's clocks through that
// settlement (awaitOwingNothingOn).
func reopenAndSettle(t *testing.T, f closedEditFixture, issue string) {
	t.Helper()
	if reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := f.documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	awaitOwingNothingOn(t, f.database, f.spec, f.clocks...)
}

// A settlement of a closed issue's document moves no approval request (versionWrite.closedIssue),
// so the reopen moves each request it restores to the version such a settlement wrote, as that
// version's own write moves it on an open issue (docs.Service.FollowClosedIssueVersions). The
// spec's approval request waits on alice at version 1. The issue closes, and a browser edit the
// store admits inside the close margin is settled while the issue is closed, into version 2. The
// reopen through PATCH leaves the restored request naming version 2, and waiting on its agent
// since version 2 is not the text alice was asked about, as a settlement of the same edit on an
// open issue leaves it. The reopen moves it with one ask.edited in the name of alice, the editor
// the closed issue's settlement of her edit credited (doc_closed_edit_sources), which is not quiet
// and so wakes the request's agent (events.Broker.Notify), as that settlement's version on an open
// issue would have moved it. alice's approval from the request then reviews the latest version,
// and the spec reads approved.
func TestAReopenedApprovalRequestNamesTheVersionAClosedSettlementWrote(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Approval and a margin edit", "Context\n")
	f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: issue.PrimaryArtifactID, clocks: []*clocktest.Fake{settles}}
	settleNow(t, documentService, database, f.spec, settles)
	request := requestApproval(t, handler, f.spec)
	named := request.Approval.Version
	if before := readBlockAsk(t, handler, request.ID); before.State != "open" || before.WaitingOn != "human" {
		t.Fatalf("approval request before the close = %s waiting on %q, want open waiting on human", before.State, before.WaitingOn)
	}

	f.peer = connectBrowserPeer(t, documentService, f.spec)
	closeArtifactIssue(t, handler, issue.Key)
	settleNow(t, documentService, database, f.spec, settles)
	closed := settleClosedEdit(t, f, replaceFirstParagraph("Context", "Context, edited in the margin"))
	if _, written := documentTexts(t, handler, f.spec); closed <= named || !strings.Contains(written, "edited in the margin") {
		t.Fatalf("the closed issue's settlement left the spec at version %d reading:\n%s\nwant a version above the %d the request names, holding the edit",
			closed, written, named)
	}
	if still := readCarriedAsk(t, handler, request.ID); still.Approval.Version != named {
		t.Fatalf("the closed issue's settlement moved the withdrawn request to version %d, want it left at %d", still.Approval.Version, named)
	}

	seq := latestIssueSeq(t, database, issue.Key)
	reopenAndSettle(t, f, issue.Key)
	restored := awaitSettledOn(t, fmt.Sprintf("the restored request to name version %d, the one the closed issue's settlement wrote (the request)", closed), func() (carriedAsk, bool) {
		read := readCarriedAsk(t, handler, request.ID)
		return read, read.Approval.Version == closed
	}, settles)
	if ask := readBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "agent" || restored.Approval.RequestedVersion != named {
		t.Fatalf("restored request = %s waiting on %q requested at version %d, want open waiting on its agent, requested at %d, since version %d changed the text",
			ask.State, ask.WaitingOn, restored.Approval.RequestedVersion, named, closed)
	}
	var edits []loggedEvent
	for _, event := range issueEventsAfter(t, database, issue.Key, seq) {
		if event.kind == "ask.edited" {
			edits = append(edits, event)
		}
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if len(edits) != 1 || edits[0].quiet || !edits[0].notify || !edits[0].actor.SameAs(alice) {
		t.Fatalf("the reopen's ask.edited events = %+v, want one move in the name of %+v that wakes the request's agent", edits, alice)
	}

	review := reviewDocument(t, handler, f.spec, "alice", "approved", "")
	if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != closed || review.Version != closed {
		t.Fatalf("alice approved from the restored request: review of version %d, approval %s, want approved at version %d", review.Version, describeApproval(read), closed)
	}
}

// A settlement of a closed issue's document carries no approval (versionWrite.closedIssue), so the
// reopen carries the approval to a version such a settlement wrote that holds the approved text
// again, as that version's own write carries it on an open issue (docs.Service.
// FollowClosedIssueVersions, docs.carryApproval's restore). alice approves the spec at version N,
// and her browser's edit on the open issue makes version N+1, which her approval does not cover.
// The issue closes, her browser's edit inside the close margin writes back version N's text, and
// the settlement on the closed issue writes version N+2 with that text and carries nothing. After
// the reopen through PATCH the spec reads approved at version N+2, carried from her approval of
// version N.
func TestAReopenCarriesAnApprovalToTheApprovedTextAClosedSettlementWroteBack(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "An approved text written back while closed", "Context\n")
	f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: issue.PrimaryArtifactID, clocks: []*clocktest.Fake{settles}}
	settleNow(t, documentService, database, f.spec, settles)
	approved := reviewDocument(t, handler, f.spec, "alice", "approved", "")
	_, approvedText := documentTexts(t, handler, f.spec)

	f.peer = connectBrowserPeer(t, documentService, f.spec)
	stored := storedUpdateCount(t, database, f.spec)
	f.peer.edit(t, replaceFirstParagraph("Context", "Context, changed while open"))
	f.peer.barrier(t)
	awaitStoredUpdates(t, database, f.spec, stored+1)
	awaitSettledVersionHolding(t, handler, database, f.spec, "changed while open", settles)
	if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != approved.Version+1 {
		t.Fatalf("approval after the edit on the open issue = %s, want stale at version %d", describeApproval(read), approved.Version+1)
	}

	closeArtifactIssue(t, handler, issue.Key)
	settleNow(t, documentService, database, f.spec, settles)
	closed := settleClosedEdit(t, f, replaceFirstParagraph("Context, changed while open", "Context"))
	if _, written := documentTexts(t, handler, f.spec); closed != approved.Version+2 || written != approvedText {
		t.Fatalf("the closed issue's settlement left version %d reading:\n%s\nwant version %d holding the approved version %d's text:\n%s",
			closed, written, approved.Version+2, approved.Version, approvedText)
	}
	if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != closed {
		t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: such a settlement carries nothing", describeApproval(read), closed)
	}

	reopenAndSettle(t, f, issue.Key)
	read := readApproval(t, handler, f.spec)
	carried := read.Approval
	if carried == nil || carried.State != "approved" || carried.LatestVersion != closed || carried.Version == nil || *carried.Version != closed ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil ||
		!strings.HasPrefix(*carried.Reason, fmt.Sprintf("Carried forward from the approval of version %d:", approved.Version)) ||
		carried.CarriesVersion == nil || *carried.CarriesVersion != approved.Version {
		t.Fatalf("approval after the reopen = %s, want approved at version %d by alice, carried from her approval of version %d",
			describeApproval(read), closed, approved.Version)
	}
}

// A reopen that moves a restored request to a version a settlement wrote while the issue was
// closed keeps the request with the person when that version stores byte for byte the text the
// person was asked about (docs.MoveApprovalAsk), and the move is quiet, as a version of that text
// written on an open issue keeps it. The spec's request waits on alice at version N. While the
// issue is closed her browser edits the spec and then undoes the edit, each settled on the closed
// issue: version N+1 holds the edit, and version N+2 holds version N's text again. After the
// reopen through PATCH the request names version N+2 and still waits on alice, and the reopen
// moved it with one quiet ask.edited, which notifies nobody, in the name of alice, the editor the
// closed issue's settlement of her undo credited (doc_closed_edit_sources), as that settlement's
// version on an open issue would have moved it.
func TestAReopenKeepsTheRequestWithThePersonWhenAClosedSettlementWroteBackItsText(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "A requested text written back while closed", "Context\n")
	f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: issue.PrimaryArtifactID, clocks: []*clocktest.Fake{settles}}
	settleNow(t, documentService, database, f.spec, settles)
	request := requestApproval(t, handler, f.spec)
	named := request.Approval.Version
	_, namedText := documentTexts(t, handler, f.spec)

	f.peer = connectBrowserPeer(t, documentService, f.spec)
	closeArtifactIssue(t, handler, issue.Key)
	settleNow(t, documentService, database, f.spec, settles)
	if edited := settleClosedEdit(t, f, replaceFirstParagraph("Context", "Context, edited in the margin")); edited != named+1 {
		t.Fatalf("the closed issue's settlement of the edit left the spec at version %d, want %d", edited, named+1)
	}
	closed := settleClosedEdit(t, f, replaceFirstParagraph("Context, edited in the margin", "Context"))
	if _, written := documentTexts(t, handler, f.spec); closed != named+2 || written != namedText {
		t.Fatalf("the closed issue's settlement of the undo left version %d reading:\n%s\nwant version %d holding the requested version %d's text:\n%s",
			closed, written, named+2, named, namedText)
	}

	seq := latestIssueSeq(t, database, issue.Key)
	reopenAndSettle(t, f, issue.Key)
	restored := readCarriedAsk(t, handler, request.ID)
	if ask := readBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "human" ||
		restored.Approval.Version != closed || restored.Approval.RequestedVersion != closed {
		t.Fatalf("restored request = %s waiting on %q at version %d requested %d, want open waiting on the person at version %d requested %d",
			ask.State, ask.WaitingOn, restored.Approval.Version, restored.Approval.RequestedVersion, closed, closed)
	}
	if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "awaiting" || read.Approval.WaitingOn != "human" {
		t.Fatalf("the spec's approval after the reopen = %s, want awaiting the person", describeApproval(read))
	}
	var edits []loggedEvent
	for _, event := range issueEventsAfter(t, database, issue.Key, seq) {
		if event.kind == "ask.edited" {
			edits = append(edits, event)
		}
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if len(edits) != 1 || !edits[0].quiet || edits[0].notify || !edits[0].actor.SameAs(alice) {
		t.Fatalf("the reopen's ask.edited events = %+v, want one quiet move in the name of %+v that notifies nobody", edits, alice)
	}
}
