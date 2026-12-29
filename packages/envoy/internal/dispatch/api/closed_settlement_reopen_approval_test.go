package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAReopenAboveNamesTheDocumentEventsOfTheIssueItReopens: the write that reopens a child also reopens the closed
// issue above it. Its write_recipients name each event of that issue, those of its documents among them.
func TestAReopenAboveNamesTheDocumentEventsOfTheIssueItReopens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, documents := closedSettlementHandlerOn(t, docs.Deps{Settle: pastTheRun}, func(input *DepsInput) {
		input.ParentStatusRule = ParentStatusRule{projects: []string{"TEST"}}
	})
	parent := createInteractionIssue(t, handler, "TEST", "Issue reopened from below", "Context\n")
	spec := parent.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(ctx, parent.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		awaitSettled(t, database, spec)
	}
	settle("the spec")
	requestApproval(t, handler, spec)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Child reopened later", "parent": parent.Key, "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("file the child: status=%d body=%s", created.Code, created.Body.String())
	}
	child := decodeBody[model.Issue](t, created).Key
	setIssueStatus(t, handler, child, "done")
	settle("the issue's documents")
	peer := connectBrowserPeer(t, documents, spec)
	closeIssueThroughPatch(t, handler, database, parent.Key)
	stored := storedUpdateCount(t, database, spec)
	peer.edit(t, replaceFirstParagraph("Context", "Context, edited in the margin"))
	peer.barrier(t)
	awaitStoredUpdates(t, database, spec, stored+1)
	settle("the closed issue's documents")
	peer.closeAndWait(t)

	seq := issueLastSeq(t, database, parent.Key)
	reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen the child: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	recipients := decodeBody[struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, reopened).Recipients
	var ids []int64
	var kinds []string
	if err := database.Pool.QueryRow(ctx, `
		select array_agg(id order by seq), array_agg(type order by seq) from events where issue_key = $1 and seq > $2
	`, parent.Key, seq).Scan(&ids, &kinds); err != nil {
		t.Fatalf("read the events of %s: %v", parent.Key, err)
	}
	if !slices.Contains(kinds, "ask.edited") {
		t.Fatalf("the reopen appended %v on %s, want the approval request moved to the newest version among them", kinds, parent.Key)
	}
	for index, id := range ids {
		if !slices.Contains(recipients.EventIDs, id) {
			t.Errorf("write_recipients name the events %v without the %s %d of %s", recipients.EventIDs, kinds[index], id, parent.Key)
		}
	}
}

func TestAReopenedIssuesApprovalRequestStillWaitsOnThePersonOnceItsDocumentsSettle(t *testing.T) {
	t.Parallel()
	f := newCloseAsksFixtureSettlingAfter(t, pastTheRun)
	ctx := context.Background()
	before := readBlockAsk(t, f.handler, f.approvalAsk)
	if before.State != "open" || before.WaitingOn != "human" {
		t.Fatalf("approval request before the close = %s waiting on %q, want open waiting on human", before.State, before.WaitingOn)
	}

	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
		"status": "done",
	}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := f.documents.SettleIssueDocuments(ctx, f.issue); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	awaitSettled(t, f.database, f.spec, f.copy)

	settled := readIssueDetail(t, f.handler, f.issue)
	if reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
		"status": "todo", "expected_sequence": settled.LastSeq,
	}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := f.documents.SettleIssueDocuments(ctx, f.issue); err != nil {
		t.Fatalf("settle the reopened issue's documents: %v", err)
	}
	awaitSettled(t, f.database, f.spec, f.copy)

	if got := readBlockAsk(t, f.handler, f.approvalAsk); got.State != "open" || got.WaitingOn != "human" {
		t.Fatalf("approval request after the reopen's settlement = %s waiting on %q, want open waiting on human as before the close",
			got.State, got.WaitingOn)
	}
	if approval := readApproval(t, f.handler, f.spec).Approval; approval == nil || approval.State != "awaiting" || approval.WaitingOn != "human" {
		t.Fatalf("the spec's approval after the reopen's settlement = %#v, want awaiting the person", approval)
	}
	if inbox := inboxAskIDs(t, f.handler); !slices.Contains(inbox, f.approvalAsk) {
		t.Fatalf("inbox after the reopen's settlement = %v, want the restored approval request %s", inbox, f.approvalAsk)
	}
}

type closedEditFixture struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	spec      string
	peer      *syncedPeer
	clocks    []*clocktest.Fake
}

func replaceFirstParagraph(from, to string) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		if len(tree.Children) == 0 || len(tree.Children[0].Children) != 1 || tree.Children[0].Children[0].Text != from {
			return fmt.Errorf("the first paragraph is not the one text run %q", from)
		}
		tree.Children[0].Children[0].Text = to
		return nil
	}
}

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

func describeApproval(read approvalRead) string {
	approval := read.Approval
	if approval == nil {
		return "no approval"
	}
	described := fmt.Sprintf("%s, latest version %d", approval.State, approval.LatestVersion)
	if approval.WaitingOn != "" {
		described += ", waiting on " + approval.WaitingOn
	}
	if approval.Version != nil {
		described += fmt.Sprintf(", reviewed version %d", *approval.Version)
	}
	if approval.By != nil {
		described += " by " + approval.By.ID
	}
	if approval.Reason != nil {
		described += fmt.Sprintf(", reason %q", *approval.Reason)
	}
	if approval.CarriesVersion != nil {
		described += fmt.Sprintf(", carrying version %d", *approval.CarriesVersion)
	}
	return described
}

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
	if actor := scanEventActor(t, database, `select actor from events where id = $1`, versionEvent(t, database, f.spec, closed)); !actor.SameAs(alice) {
		t.Fatalf("the closed issue's settlement wrote version %d in the name of %+v, want %+v, whose edit it holds", closed, actor, alice)
	}

	review := reviewDocument(t, handler, f.spec, "alice", "approved", "")
	if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != closed || review.Version != closed {
		t.Fatalf("alice approved from the restored request: review of version %d, approval %s, want approved at version %d", review.Version, describeApproval(read), closed)
	}
}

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

type loggedEvent struct {
	kind     string
	actor    model.Actor
	notify   bool
	id       string
	quiet    bool
	editedBy model.Actor
}

func issueEventsAfter(t *testing.T, database *store.Store, issue string, seq int) []loggedEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, actor, notify, coalesce(payload->>'id', ''), coalesce((payload->>'quiet')::boolean, false), payload->'edited_by'
		from events where issue_key = $1 and seq > $2 order by seq
	`, issue, seq)
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer rows.Close()
	var logged []loggedEvent
	for rows.Next() {
		var event loggedEvent
		var actor, editedBy []byte
		if err := rows.Scan(&event.kind, &actor, &event.notify, &event.id, &event.quiet, &editedBy); err != nil {
			t.Fatalf("read an event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(actor, &event.actor); err != nil {
			t.Fatalf("decode an event's actor: %v", err)
		}
		if editedBy != nil {
			if err := json.Unmarshal(editedBy, &event.editedBy); err != nil {
				t.Fatalf("decode an ask.edited event's edited_by: %v", err)
			}
		}
		logged = append(logged, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	return logged
}

func eventKinds(logged []loggedEvent) []string {
	kinds := make([]string, len(logged))
	for index, event := range logged {
		kinds[index] = event.kind
	}
	return kinds
}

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

func TestAReopenKeepsTheRequestWithThePersonWhenItsVersionDiffersOnlyInTheAskAttributes(t *testing.T) {
	t.Parallel()
	handler, database, documentService := settlingCarryDocuments(t, pastTheRun)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "A reopen over the release before's form", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		awaitSettled(t, database, spec)
	}
	var request carriedAsk
	whileTheReleaseBeforeServes(t, database, func() {
		settle("the spec")
		awaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
		settle("the spec's block written in step")
		request = requestApproval(t, handler, spec)
	})
	named := request.Approval.Version
	if _, text := documentTexts(t, handler, spec); !strings.Contains(text, `#reopen-decision urgency="med" multiple="false" state="open"}`) {
		t.Fatalf("the version the request names (%d) reads:\n%s\nwant the open decision's block holding state=\"open\", as the release before's pages read it", named, text)
	}

	closeArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	seq := latestIssueSeq(t, database, issue.Key)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	settle("the reopened issue's spec")
	reopened := latestVersion(t, database, spec).Number
	if _, text := documentTexts(t, handler, spec); reopened <= named || !strings.Contains(text, `#reopen-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the reopened issue's spec is at version %d reading:\n%s\nwant a version past %d whose open decision's block holds no state", reopened, text, named)
	}
	moved := readCarriedAsk(t, handler, request.ID)
	if ask := readBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "human" ||
		moved.Approval.Version != reopened || moved.Approval.RequestedVersion != reopened {
		t.Errorf("the version the reopen's settlement wrote moved the approval request to its agent: the request reads %s waiting on %q at version %d requested at %d, want it waiting on the person at version %d requested at %d",
			ask.State, ask.WaitingOn, moved.Approval.Version, moved.Approval.RequestedVersion, reopened, reopened)
	}
	var edits []loggedEvent
	for _, event := range issueEventsAfter(t, database, issue.Key, seq) {
		if event.kind == "ask.edited" && event.id == request.ID {
			edits = append(edits, event)
		}
	}
	if len(edits) == 0 || slices.ContainsFunc(edits, func(edit loggedEvent) bool { return !edit.quiet || edit.notify }) {
		t.Errorf("the reopen moved the request with the ask.edited events %+v, want each quiet and notifying nobody", edits)
	}
}

func TestOnlyASettlementsVersionKeepsAnApprovalRequestWithThePerson(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		spec      string
		write     func(t *testing.T, c reopenCarryCase)
		keepsTurn bool
		twoBuilds bool
	}{
		{
			name: "a person's named version",
			spec: "Context\n",
			write: func(t *testing.T, c reopenCarryCase) {
				if named := dispatchRequest(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.spec+"/versions", map[string]any{"summary": "checkpoint while reviewing"}, "alice"); named.Code != http.StatusCreated {
					t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
				}
			},
		},
		{
			name: "an upload of the unchanged text",
			spec: "Context\n",
			write: func(t *testing.T, c reopenCarryCase) {
				_, text := documentTexts(t, c.handler, c.spec)
				if text == "" {
					t.Fatal("the spec's latest version reads no text to upload again")
				}
				if uploaded := sessionRequest(t, c.handler, http.MethodPost, "/api/v1/issues/"+c.issue+"/artifacts", map[string]any{
					"actor": sessionActor(), "name": "spec.md", "content": text,
					"precondition": uploadBase(t, c.handler, c.spec),
				}); uploaded.Code != http.StatusCreated {
					t.Fatalf("upload the spec's text again: status=%d body=%s", uploaded.Code, uploaded.Body.String())
				}
			},
		},
		{
			name:      "a settlement's version after a reopen",
			spec:      reopenDecisionSpec,
			keepsTurn: true,
			twoBuilds: true,
			write: func(t *testing.T, c reopenCarryCase) {
				closeArtifactIssue(t, c.handler, c.issue)
				c.settle(t, "the closed issue's spec")
				if reopened := dispatchRequest(t, c.handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
					t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
				}
				c.settle(t, "the reopened issue's spec")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, database, documents := settlingCarryDocuments(t, pastTheRun)
			if test.twoBuilds {
				registerTwoBuilds(t, database)
			}
			issue := createInteractionIssue(t, handler, "TEST", "A version of the requested text: "+test.name, test.spec)
			c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
			c.settle(t, "the spec")
			request := requestApproval(t, handler, c.spec)
			named := request.Approval.Version
			_, namedText := documentTexts(t, handler, c.spec)
			if before := readApproval(t, handler, c.spec); before.Approval == nil || before.Approval.WaitingOn != "human" || namedText == "" {
				t.Fatalf("before the version the spec's approval = %s and version %d reads %q, want the request waiting on the person over a text", describeApproval(before), named, namedText)
			}
			seq := latestIssueSeq(t, database, c.issue)

			test.write(t, c)
			_, written := documentTexts(t, handler, c.spec)
			latest := latestVersion(t, database, c.spec).Number
			if latest <= named || written != namedText {
				t.Fatalf("the spec's latest version is %d reading:\n%s\nwant a version above %d holding its text:\n%s", latest, written, named, namedText)
			}
			moved := readCarriedAsk(t, handler, request.ID)
			read := readApproval(t, handler, c.spec)
			var edits []loggedEvent
			for _, event := range issueEventsAfter(t, database, c.issue, seq) {
				if event.kind == "ask.edited" {
					edits = append(edits, event)
				}
			}
			if len(edits) == 0 || read.Approval == nil || read.Approval.State != "awaiting" || moved.Approval.Version != latest {
				t.Fatalf("after version %d the request names version %d with ask.edited events %+v, and the approval reads %s; want the request moved to version %d and awaiting approval",
					latest, moved.Approval.Version, edits, describeApproval(read), latest)
			}
			if test.keepsTurn {
				if read.Approval.WaitingOn != "human" || moved.Approval.RequestedVersion != latest || !edits[len(edits)-1].quiet {
					t.Fatalf("after a settlement's version of the named text the request waits on %q requested at version %d, last move %+v; want it waiting on the person, requested at version %d, moved quietly",
						read.Approval.WaitingOn, moved.Approval.RequestedVersion, edits[len(edits)-1], latest)
				}
			} else if read.Approval.WaitingOn != "agent" || moved.Approval.RequestedVersion != named || edits[len(edits)-1].quiet {
				t.Fatalf("after a route's version of the named text the request waits on %q requested at version %d, last move %+v; want it waiting on its agent, requested at version %d, moved with a move that is not quiet",
					read.Approval.WaitingOn, moved.Approval.RequestedVersion, edits[len(edits)-1], named)
			}
		})
	}
}

func TestAReopenWithNoClosedVersionMovesAndCarriesNothing(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "A reopen with no closed version", "Context\n")
	spec := issue.PrimaryArtifactID
	settleNow(t, documentService, database, spec, settles)
	request := requestApproval(t, handler, spec)
	named := request.Approval.Version
	peer := connectBrowserPeer(t, documentService, spec)
	stored := storedUpdateCount(t, database, spec)
	peer.edit(t, replaceFirstParagraph("Context", "Context, changed while open"))
	peer.barrier(t)
	awaitStoredUpdates(t, database, spec, stored+1)
	awaitSettledVersionHolding(t, handler, database, spec, "changed while open", settles)
	moved := readCarriedAsk(t, handler, request.ID)
	if moved.Approval.Version != named+1 || moved.Approval.RequestedVersion != named {
		t.Fatalf("the request after the edit on the open issue names version %d requested %d, want %d requested %d",
			moved.Approval.Version, moved.Approval.RequestedVersion, named+1, named)
	}

	closeArtifactIssue(t, handler, issue.Key)
	settleNow(t, documentService, database, spec, settles)
	if latest := readApproval(t, handler, spec).Approval.LatestVersion; latest != named+1 {
		t.Fatalf("the spec is at version %d after the close, want %d: the close left nothing to save", latest, named+1)
	}
	seq := latestIssueSeq(t, database, issue.Key)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	settleNow(t, documentService, database, spec, settles)
	if kinds := eventKinds(issueEventsAfter(t, database, issue.Key, seq)); !slices.Equal(kinds, []string{"ask.opened", "issue.updated"}) {
		t.Fatalf("the reopen appended %v, want only the restored request's ask.opened and the issue.updated", kinds)
	}
	if after := readCarriedAsk(t, handler, request.ID); after.Approval.Version != named+1 || after.Approval.RequestedVersion != named {
		t.Fatalf("the restored request names version %d requested %d, want %d requested %d as before the close",
			after.Approval.Version, after.Approval.RequestedVersion, named+1, named)
	}
}

func TestAReopenWritesNoSecondReviewForAnApprovalAlreadyCarriedToTheLatestVersion(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "An approval carried before the close", "Context\n")
	spec := issue.PrimaryArtifactID
	settleNow(t, documentService, database, spec, settles)
	approved := reviewDocument(t, handler, spec, "alice", "approved", "")
	peer := connectBrowserPeer(t, documentService, spec)
	for _, edit := range []struct{ from, to, settled string }{
		{"Context", "Context, changed while open", "changed while open"},
		{"Context, changed while open", "Context", "Context"},
	} {
		stored := storedUpdateCount(t, database, spec)
		peer.edit(t, replaceFirstParagraph(edit.from, edit.to))
		peer.barrier(t)
		awaitStoredUpdates(t, database, spec, stored+1)
		awaitSettledVersionHolding(t, handler, database, spec, edit.settled, settles)
	}
	carried := approved.Version + 2
	if read := readApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != carried ||
		read.Approval.Version == nil || *read.Approval.Version != carried {
		t.Fatalf("approval after the undo on the open issue = %s, want approved at version %d by its own write's carry", describeApproval(read), carried)
	}
	reviews := artifactReviewCount(t, database, spec)

	closeArtifactIssue(t, handler, issue.Key)
	settleNow(t, documentService, database, spec, settles)
	seq := latestIssueSeq(t, database, issue.Key)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	settleNow(t, documentService, database, spec, settles)
	if kinds := eventKinds(issueEventsAfter(t, database, issue.Key, seq)); !slices.Equal(kinds, []string{"issue.updated"}) {
		t.Fatalf("the reopen appended %v, want only its issue.updated", kinds)
	}
	if got := artifactReviewCount(t, database, spec); got != reviews {
		t.Fatalf("the spec has %d reviews after the reopen, want the %d it had", got, reviews)
	}
	if read := readApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.Version == nil || *read.Approval.Version != carried {
		t.Fatalf("approval after the reopen = %s, want approved at version %d", describeApproval(read), carried)
	}
}

func artifactReviewCount(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_reviews where artifact_id = $1`, document).Scan(&count); err != nil {
		t.Fatalf("count the reviews of %s: %v", document, err)
	}
	return count
}

const reopenDecisionSpec = "Context\n\n" +
	":::ask{#reopen-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestAnApprovalGivenBetweenTheReopenAndItsSettlementStaysApproved(t *testing.T) {
	t.Parallel()
	handler, database, documentService := settlingCarryDocuments(t, pastTheRun)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "An approval between the reopen and its settlement", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		awaitSettled(t, database, spec)
	}
	settle("the spec")
	awaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	before := latestVersion(t, database, spec).Number

	closeArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	closed := latestVersion(t, database, spec).Number
	if _, written := documentTexts(t, handler, spec); closed != before+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false" state="resolved"}`) {
		t.Fatalf("the closed issue's settlement left the spec at version %d reading:\n%s\nwant version %d showing the withdrawn decision resolved, the one version the close wrote", closed, written, before+1)
	}
	requireLiveText(t, handler, spec, `#reopen-decision state="resolved"`)

	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if !documentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the spec owing no settlement: this test is for the window before that settlement")
	}
	if review := reviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != closed {
		t.Fatalf("alice's approval from the spec's header reviews version %d, want %d, the latest version while the reopen's settlement is owed", review.Version, closed)
	}

	settle("the reopened issue's spec")
	reopened := latestVersion(t, database, spec).Number
	if _, written := documentTexts(t, handler, spec); reopened != closed+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the reopened issue's settlement left the spec at version %d reading:\n%s\nwant version %d showing the restored decision open, with no state on its opener, the one version the reopen wrote", reopened, written, closed+1)
	}
	requireLiveText(t, handler, spec, `#reopen-decision state="open"`)
	requireCarriedTo(t, handler, spec, closed, reopened, "after the reopen's settlement")
}

const closeReopenSpec = "Context\n\n" +
	":::ask{#answered-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
	":::ask{#withdrawn-decision urgency=\"med\" multiple=\"false\"}\nShip the rest?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestOnOneBuildACloseAndAReopenEachWriteOneVersionAndOnlyTheReopensCarries(t *testing.T) {
	t.Parallel()
	handler, database, documentService := settlingCarryDocuments(t, pastTheRun)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "A close and a reopen on one build", closeReopenSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		awaitSettled(t, database, spec)
	}
	settle("the spec")
	awaitIndexedAskBlock(t, handler, spec, "answered-decision", "Ship it?")
	awaitIndexedAskBlock(t, handler, spec, "withdrawn-decision", "Ship the rest?")
	answerDecisionBlock(t, handler, requireBlockAsk(t, handler, issue.Key, spec, "answered-decision"), "alice", []string{"Yes"}, "Now it is.", nil)
	settle("the answered spec")
	const answeredOpener = `#answered-decision urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="`
	withdrawn := func(state string) string {
		if state == "open" {
			return `#withdrawn-decision urgency="med" multiple="false"}`
		}
		return `#withdrawn-decision urgency="med" multiple="false" state="` + state + `"}`
	}
	requireVersion := func(what string, number int, state string) {
		t.Helper()
		latest := latestVersion(t, database, spec).Number
		_, markdown := documentTexts(t, handler, spec)
		if latest != number || !strings.Contains(markdown, answeredOpener) || !strings.Contains(markdown, withdrawn(state)) ||
			strings.Contains(markdown, "selected=") || strings.Contains(markdown, "answer=") {
			t.Fatalf("%s: the spec is at version %d reading:\n%s\nwant version %d with the answered decision's opener holding its state, answerer and time, the other's holding %s, and no answer's words",
				what, latest, markdown, number, state)
		}
		requireLiveText(t, handler, spec, `#answered-decision state="answered" answered_by="alice"`, `#withdrawn-decision state="`+state+`"`)
	}
	approved := latestVersion(t, database, spec).Number
	requireVersion("before the close", approved, "open")
	if review := reviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != approved {
		t.Fatalf("alice's approval reviews version %d, want %d", review.Version, approved)
	}

	closeArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	requireVersion("after the close", approved+1, "resolved")
	if read := readApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != approved+1 {
		t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: a settlement on the closed issue carries nothing", describeApproval(read), approved+1)
	}

	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	settle("the reopened issue's spec")
	requireVersion("after the reopen", approved+2, "open")
	read := readApproval(t, handler, spec)
	carried := read.Approval
	if carried == nil || carried.State != "approved" || carried.LatestVersion != approved+2 || carried.Version == nil || *carried.Version != approved+2 ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil ||
		!strings.HasPrefix(*carried.Reason, fmt.Sprintf("Carried forward from the approval of version %d:", approved)) {
		t.Fatalf("approval after the reopen's settlement = %s, want approved by alice at version %d, carried from her approval of version %d",
			describeApproval(read), approved+2, approved)
	}
}

type reopenCarryCase struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	issue     string
	spec      string
}

func (c reopenCarryCase) settle(t *testing.T, what string) {
	t.Helper()
	if err := c.documents.SettleIssueDocuments(context.Background(), c.issue); err != nil {
		t.Fatalf("settle %s: %v", what, err)
	}
	awaitSettled(t, c.database, c.spec)
}

const respellDecisionSpec = "Context\n\n- first\n\n- second\n\n- third\n\n" +
	":::ask{#reopen-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestAReopenCarriesAnApprovalOfAClosedVersionAnotherRendererVersionStored(t *testing.T) {
	t.Parallel()
	handler, database, documents := settlingCarryDocuments(t, pastTheRun)
	issue := createInteractionIssue(t, handler, "TEST", "A reopen carry over another renderer version's text", respellDecisionSpec)
	c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
	c.settle(t, "the spec")
	awaitIndexedAskBlock(t, handler, c.spec, "reopen-decision", "Ship it?")

	closeArtifactIssue(t, handler, c.issue)
	c.settle(t, "the closed issue's spec")
	closed := latestVersion(t, database, c.spec).Number
	another := pmdoc.RendererVersion - 1
	stored := respellVersion(t, database, c.spec, closed, &another)
	if !strings.Contains(stored, `#reopen-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the closed issue's settlement left the spec at version %d reading:\n%s\nwant the withdrawn decision resolved", closed, stored)
	}

	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if !documentOwesSettlement(t, database, c.spec) {
		t.Fatal("the reopen left the spec owing no settlement: this test is for the window before that settlement")
	}
	if review := reviewDocument(t, handler, c.spec, "alice", "approved", ""); review.Version != closed {
		t.Fatalf("alice's approval from the spec's header reviews version %d, want %d, the latest version while the reopen's settlement is owed", review.Version, closed)
	}

	c.settle(t, "the reopened issue's spec")
	reopened := latestVersion(t, database, c.spec).Number
	if _, written := documentTexts(t, handler, c.spec); reopened != closed+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the reopened issue's settlement left the spec at version %d reading:\n%s\nwant version %d showing the restored decision open, with no state on its opener", reopened, written, closed+1)
	}
	read := readApproval(t, handler, c.spec)
	want := attributeRemovalSentence(closed)
	if carried := read.Approval; carried == nil || carried.State != "approved" || carried.LatestVersion != reopened || carried.Version == nil || *carried.Version != reopened ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil || *carried.Reason != want {
		t.Fatalf("the spec's approval after the reopen's settlement = %s, want approved by alice at version %d with the reason %q", describeApproval(read), reopened, want)
	}
}

func TestAReopenKeepsTheRequestWithThePersonOverATextAnotherRendererVersionStored(t *testing.T) {
	t.Parallel()
	handler, database, documents := settlingCarryDocuments(t, pastTheRun)
	issue := createInteractionIssue(t, handler, "TEST", "A kept turn over another renderer version's text", respellDecisionSpec)
	c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
	c.settle(t, "the spec")
	awaitIndexedAskBlock(t, handler, c.spec, "reopen-decision", "Ship it?")
	request := requestApproval(t, handler, c.spec)
	named := request.Approval.Version
	_, namedText := documentTexts(t, handler, c.spec)
	another := pmdoc.RendererVersion - 1
	stored := respellVersion(t, database, c.spec, named, &another)
	if before := readApproval(t, handler, c.spec); before.Approval == nil || before.Approval.WaitingOn != "human" {
		t.Fatalf("before the close the spec's approval = %s, want the request waiting on the person", describeApproval(before))
	}
	seq := latestIssueSeq(t, database, c.issue)

	closeArtifactIssue(t, handler, c.issue)
	c.settle(t, "the closed issue's spec")
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	c.settle(t, "the reopened issue's spec")

	_, written := documentTexts(t, handler, c.spec)
	latest := latestVersion(t, database, c.spec).Number
	if latest <= named || written != namedText || written == stored {
		t.Fatalf("the spec's latest version is %d reading:\n%s\nwant a version above %d holding this build's spelling of its text:\n%s", latest, written, named, namedText)
	}
	moved := readCarriedAsk(t, handler, request.ID)
	read := readApproval(t, handler, c.spec)
	var edits []loggedEvent
	for _, event := range issueEventsAfter(t, database, c.issue, seq) {
		if event.kind == "ask.edited" {
			edits = append(edits, event)
		}
	}
	if len(edits) == 0 || read.Approval == nil || read.Approval.State != "awaiting" || moved.Approval.Version != latest {
		t.Fatalf("after version %d the request names version %d with ask.edited events %+v, and the approval reads %s; want the request moved to version %d and awaiting approval",
			latest, moved.Approval.Version, edits, describeApproval(read), latest)
	}
	if read.Approval.WaitingOn != "human" || moved.Approval.RequestedVersion != latest || !edits[len(edits)-1].quiet {
		t.Fatalf("after a settlement's version of the named text the request waits on %q requested at version %d, last move %+v; want it waiting on the person, requested at version %d, moved quietly",
			read.Approval.WaitingOn, moved.Approval.RequestedVersion, edits[len(edits)-1], latest)
	}
}
