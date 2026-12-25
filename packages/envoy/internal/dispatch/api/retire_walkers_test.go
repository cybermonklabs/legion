package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAnIssueWhoseDecisionsDocumentTheStepRetiredClosesAndReopensWithItsOpenAskAndASweepThatLogsNoError(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, logger: logger, documentLogger: logger})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	type converted struct {
		what, key, ask, decisions string
		version                   int
	}
	var issues []*converted
	for _, spec := range []struct{ what, markdown string }{
		{"with an open ask", "A spec.\n\n:::ask{#q1 urgency=\"low\" multiple=\"false\"}\nShould the census print the corpus size?\n:::\n"},
		{"with no ask", "A spec with no ask.\n"},
	} {
		issue := createSpecIssue(t, handler, "CORE", spec.markdown)
		settleIssue(t, documents, issue.Key)
		held := &converted{what: spec.what, key: issue.Key}
		if strings.Contains(spec.markdown, ":::ask") {
			held.ask = blockAskID(t, handler, issue.Key, "q1")
		}
		held.decisions = seedDecisionsDocument(t, database, documents, issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
		issues = append(issues, held)
	}
	step := docs.NewDecisionStep(database, "", nil)
	step.UseDocuments(documents)
	pass, err := step.RestoreAndConvert(context.Background(), "CORE", true, false)
	done, failed := pass.Done, pass.Failed
	if err != nil || len(failed) > 0 || len(done) != len(issues) {
		t.Fatalf("the decisions step answered %+v, %+v, %v, want each of the %d issues converted", done, failed, err, len(issues))
	}
	for _, result := range done {
		if !result.Retired {
			t.Fatalf("the decisions step did %+v, want the issue's decisions document retired", result)
		}
	}
	for _, issue := range issues {
		issue.version = latestVersion(t, database, issue.decisions).Number
	}
	mark := logs.Len()

	for _, issue := range issues {
		for _, move := range []struct{ status, askState string }{{"done", "resolved"}, {"todo", "open"}} {
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.key, map[string]any{"status": move.status}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH /api/v1/issues/%s (%s) to %s, the decisions step having retired its decisions document %s: status=%d body=%s, want 200",
					issue.key, issue.what, move.status, issue.decisions, response.Code, response.Body.String())
			}
			if issue.ask == "" {
				continue
			}
			if state := readBlockAsk(t, handler, issue.ask).State; state != move.askState {
				t.Errorf("after the move of %s to %s the ask of block q1 reads %q, want %s", issue.key, move.status, state, move.askState)
			}
		}
		if after := latestVersion(t, database, issue.decisions).Number; after != issue.version {
			t.Errorf("the close and reopen of %s (%s) wrote version %d of its retired decisions document %s, past its version %d",
				issue.key, issue.what, after, issue.decisions, issue.version)
		}
	}
	for _, line := range []string{"dispatch: sweep the ask blocks of a closed issue", "dispatch: refuse a write into a retired document"} {
		if logged := loggedSince(logs, mark, line); logged != "" {
			t.Errorf("the closes and reopens logged %q:\n%s\nwant no such line: no writer of an issue's documents writes into its retired decisions document", line, logged)
		}
	}
}

func loggedSince(logs *storetest.LockedLog, from int, substring string) string {
	var said strings.Builder
	for line := range strings.Lines(logs.String()[from:]) {
		if strings.Contains(line, substring) {
			said.WriteString(line)
		}
	}
	return said.String()
}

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

func TestAnAnswerToAnAskWhoseRowNamesARetiredDecisionsDocumentIsTakenAndWritesItNoVersion(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	decisions := seedDecisionsDocument(t, database, documents, issue.Key, "# Decisions\n\n"+
		":::ask{#d1 urgency=\"low\" multiple=\"false\"}\nShould the census print the corpus size?\n\n- Yes: Print it.\n- No: Leave it out.\n:::\n\n"+
		":::ask{#d2 urgency=\"low\" multiple=\"false\"}\nShould the census print the run's date?\n\n- Yes: Print it.\n- No: Leave it out.\n:::\n")
	settleIssue(t, documents, issue.Key)
	answers := []struct {
		block, method, route, askID string
		body                        map[string]any
	}{
		{block: "d1", method: http.MethodPost, route: "/api/v1/asks/{id}/answer",
			body: map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}},
		{block: "d2", method: http.MethodPut, route: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
	}
	for index := range answers {
		answer := &answers[index]
		answer.askID = blockAskID(t, handler, issue.Key, answer.block)
		var named string
		if err := database.Pool.QueryRow(context.Background(), `select coalesce(block_artifact_id::text, '') from asks where id = $1`, answer.askID).Scan(&named); err != nil || named != decisions {
			t.Fatalf("the ask of block %s names block document %q (%v), want the decisions document %s", answer.block, named, err, decisions)
		}
	}
	before := latestVersion(t, database, decisions).Number
	retireTestDocument(t, database, decisions)

	for _, answer := range answers {
		path := strings.Replace(answer.route, "{id}", answer.askID, 1)
		response := dispatchRequest(t, handler, answer.method, path, answer.body, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("%s %s, the ask's block %s in the retired decisions document %s: status=%d body=%s, want 200: KeepAskBlockInStep writes nothing into a retired document",
				answer.method, path, answer.block, decisions, response.Code, response.Body.String())
			continue
		}
		if ask := readBlockAsk(t, handler, answer.askID); ask.State != "answered" {
			t.Errorf("after %s %s the ask reads %s, want answered", answer.method, path, ask.State)
		}
		if after := latestVersion(t, database, decisions).Number; after != before {
			t.Errorf("%s %s wrote version %d of the retired decisions document, past its version %d", answer.method, path, after, before)
		}
	}
	settleIssue(t, documents, issue.Key)
	if after := latestVersion(t, database, decisions).Number; after != before {
		t.Fatalf("the settlement after the answer wrote version %d of the retired decisions document, past its version %d", after, before)
	}
}

func TestACommentsMarkOnARetiredDecisionsDocumentIsRefusedAsDecisionsAreNodes(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	decisions := seedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
	retireTestDocument(t, database, decisions)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Use gRPC.", "anchor": map[string]string{"artifact": "decisions-md", "quote": "HTTP it is"},
	}, "alice")
	body := response.Body.String()
	if response.Code != http.StatusConflict || responseCode(t, response) != apicode.DecisionsAreNodes.V1Name() {
		t.Fatalf("a comment's mark on the retired decisions document %s: status=%d body=%s, want 409 %s",
			decisions, response.Code, body, apicode.DecisionsAreNodes.V1Name())
	}
	if versions := latestVersion(t, database, decisions); versions.Number != 1 {
		t.Fatalf("the retired decisions document reads version %d after the refused mark, want 1", versions.Number)
	}
}

func TestAnAskStateWriteSkipsADocumentRetiredAfterItsListWasRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	settleIssue(t, documents, issue.Key)
	before := latestVersion(t, database, notes.ID).Number
	alice := model.Actor{Kind: "user", ID: "alice"}

	ctx := context.Background()
	retirement, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer retirement.Rollback(ctx)
	if _, err := docs.RetireDocument(ctx, retirement, notes.ID, alice, "The test retires it."); err != nil {
		t.Fatalf("retire %s: %v", notes.ID, err)
	}
	written := make(chan error, 1)
	go func() {
		written <- func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := documents.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := documents.WriteIssueAskStates(joined, issue.Key, nil, alice, true); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}()
	}()
	waitForDatabaseLocks(t, retirement, 1)
	if err := retirement.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	if err := testwait.Receive(t, "the ask-state write to answer once the retirement committed", written); err != nil {
		t.Fatalf("the ask-state write whose list read notes.md before its retirement committed answered %v, want no error: WriteIssueAskStates reads the retirement under the owner's lock and skips the retired document", err)
	}
	if after := latestVersion(t, database, notes.ID).Number; after != before {
		t.Fatalf("the ask-state write gave the retired notes.md version %d, past its version %d", after, before)
	}
}

func TestSettlingAnIssuesDocumentsSettlesARetiredOneWithNoErrorAndNoVersion(t *testing.T) {
	t.Parallel()
	handler, database, documentService := closedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, handler, "TEST", "A retired document owing a settlement", "Context\n")
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "Context\n")
	settleIssue(t, documentService, issue.Key)
	before := latestVersion(t, database, notes.ID).Number

	peer := connectBrowserPeer(t, documentService, notes.ID)
	stored := storedUpdateCount(t, database, notes.ID)
	peer.edit(t, replaceFirstParagraph("Context", "Context, typed before the retirement"))
	peer.barrier(t)
	awaitStoredUpdates(t, database, notes.ID, stored+1)
	retireTestDocument(t, database, notes.ID)

	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the documents of %s, notes.md retired and owing a settlement: %v, want no error", issue.Key, err)
	}
	awaitSettled(t, database, notes.ID)
	if after := latestVersion(t, database, notes.ID).Number; after != before {
		t.Fatalf("the settlement of the retired notes.md wrote version %d, past its version %d", after, before)
	}
}
