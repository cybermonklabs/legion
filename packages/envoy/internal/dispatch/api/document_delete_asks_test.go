package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// askBlockText is a block ask whose block id is id, asking question with the options Postgres
// and Files, as a document's text holds it.
func askBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question +
		"\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
}

// documentOf is a document's text: a heading and each of blocks after it.
func documentOf(title string, blocks ...string) string {
	return "# " + title + "\n\n" + strings.Join(blocks, "\n")
}

// answerPostgres answers the ask askID with Postgres as alice, its first answer, and fails the
// test where it is not answered.
func answerPostgres(t *testing.T, handler http.Handler, askID string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
}

// requireAskReads fails the test unless the ask askID reads state with a resolution of kind (none
// for "").
func requireAskReads(t *testing.T, handler http.Handler, askID, what, state, kind string) model.Ask {
	t.Helper()
	ask := readBlockAsk(t, handler, askID)
	got := ""
	if ask.Resolution != nil {
		got = ask.Resolution.Kind
	}
	if ask.State != state || got != kind {
		t.Fatalf("%s (ask %s) reads %s %q, want %s %q: %+v", what, askID, ask.State, got, state, kind, ask.Resolution)
	}
	return ask
}

// requireDeleteWithdrawn fails the test unless the ask askID is resolved document_deleted by the
// delete of the document named name, by alice.
func requireDeleteWithdrawn(t *testing.T, handler http.Handler, askID, what, name string) {
	t.Helper()
	ask := requireAskReads(t, handler, askID, what, "resolved", model.AskResolutionDocumentDeleted)
	if ask.Resolution.Reason != "Withdrawn by the delete of "+name+"." || ask.Resolution.Actor.Kind != "user" || ask.Resolution.Actor.ID != "alice" {
		t.Fatalf("%s (ask %s) is resolved %+v, want the reason of the delete of %s, by alice", what, askID, ask.Resolution, name)
	}
}

// askEventIDs is the ids of the asks whose events of type eventType the owner's log holds, in log
// order: an issue's history where issue is set, else the document artifactID's own events, and
// only those with a resolution of kind where kind is set.
func askEventIDs(t *testing.T, database *store.Store, issue, artifactID, eventType, kind string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload->>'id' from events
		where type = $3
			and ((nullif($1, '') is not null and issue_key = $1)
				or (nullif($1, '') is null and issue_key is null and artifact_id::text = $2))
			and ($4 = '' or payload->'resolution'->>'kind' = $4)
		order by id
	`, issue, artifactID, eventType, kind)
	if err != nil {
		t.Fatalf("read the %s events: %v", eventType, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a %s event: %v", eventType, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events: %v", eventType, err)
	}
	return ids
}

// withdrawByHand leaves the ask askID withdrawn as a close by a release before this one leaves
// one: its row by a statement of its own, since no route of this build writes that over an ask of
// a deleted document, and its node as the catch-up states the row's answer state, which this
// build reads (settleAskAsTheCatchUp).
func withdrawByHand(t *testing.T, database *store.Store, askID, issue string) {
	t.Helper()
	resolution := model.AskResolution{
		Kind:   model.AskResolutionWithdrawn,
		Reason: "Withdrawn by the close of " + issue + ".",
		Actor:  model.Actor{Kind: "user", ID: "alice"},
		At:     time.Now().UTC(),
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set state = 'resolved', answer = null, resolution = jsonb_build_object(
			'kind', 'withdrawn', 'reason', $2::text,
			'actor', jsonb_build_object('kind', 'user', 'id', 'alice'), 'at', to_jsonb($3::timestamptz))
		where id = $1
	`, askID, resolution.Reason, resolution.At); err != nil {
		t.Fatalf("leave ask %s withdrawn: %v", askID, err)
	}
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Event = resolution.Actor, resolution.At, graphstore.NoEvent
	settleAskAsTheCatchUp(t, database, askID, change)
}

// The delete withdraws each open block ask of the document and each open approval request of it,
// resolved document_deleted with the delete's reason and one ask.resolved each, and leaves an
// answered ask answered. A project document's open block ask is withdrawn the same way, its
// ask.resolved in the document's own events.
func TestTheDeleteWithdrawsTheDocumentsAsks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "WDRW", "Asks a delete withdraws", "The spec.\n").Key
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("open_q", "Which store keeps the open records?"),
		askBlockText("answered_q", "Which store keeps the answered records?"))).Artifact
	project := uploadDocument(t, handler, "/api/v1/projects/WDRW", "notes.md", documentOf("The notes",
		askBlockText("project_q", "Which store keeps the project's records?"))).Artifact
	awaitSettled(t, database, design.ID, project.ID)
	open := requireBlockAsk(t, handler, issue, design.ID, "open_q")
	answered := requireBlockAsk(t, handler, issue, design.ID, "answered_q")
	projectAsk := askOfBlock(t, handler, "/api/v1/artifacts/"+project.ID+"/asks", project.ID, "project_q")
	answerPostgres(t, handler, answered)
	approval := requestApproval(t, handler, design.ID).ID

	removedDocument(t, handler, design.ID)
	removedDocument(t, handler, project.ID)

	requireDeleteWithdrawn(t, handler, open, "design.md's open block ask", "design.md")
	requireDeleteWithdrawn(t, handler, approval, "design.md's open approval request", "design.md")
	requireAskReads(t, handler, answered, "design.md's answered ask", "answered", "")
	requireDeleteWithdrawn(t, handler, projectAsk, "notes.md's open block ask", "notes.md")
	if got, want := askEventIDs(t, database, issue, "", "ask.resolved", model.AskResolutionDocumentDeleted), sorted([]string{open, approval}); !slices.Equal(sorted(got), want) {
		t.Errorf("the issue's history holds ask.resolved document_deleted for %v, want one for each of %v", got, want)
	}
	if got := askEventIDs(t, database, "", project.ID, "ask.resolved", model.AskResolutionDocumentDeleted); !slices.Equal(got, []string{projectAsk}) {
		t.Errorf("notes.md's own events hold ask.resolved document_deleted for %v, want one for %s", got, projectAsk)
	}
}

// A copy of a block ask is the copy's document's, in the three placements a delete can meet. The
// deleted document holding a copy of another document's open ask leaves that ask open, and the
// restore settles the copy to show that ask as it now stands. Another document holding a copy of
// the deleted document's open ask opens an ask of its own once the settlement the delete owed it
// runs, and keeps it after the restore, which opens the withdrawn ask. Another document holding a
// copy of the deleted document's answered ask goes on showing the answer, and opens no ask.
func TestTheDeleteLeavesACopiedAskToItsOwnDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	// A copy's source and state are read from the text an agent reads, whose asks member holds
	// both (agentText): a stored block holds no state where its ask is open (docs.keptAskState).
	copyShows := func(document, source, state string) func() (string, bool) {
		return func() (string, bool) {
			text := agentText(t, handler, document)
			return text, strings.Contains(text, `copied_from="`+source+`"`) && strings.Contains(text, `state="`+state+`"`)
		}
	}

	t.Run("the deleted document holds a copy of another document's open ask", func(t *testing.T) {
		issue := createInteractionIssue(t, handler, "CPHD", "A copy the delete holds", "The spec.\n").Key
		question := askBlockText("held_q", "Which store keeps the held records?")
		source := uploadDocument(t, handler, "/api/v1/issues/"+issue, "source.md", documentOf("The source", question)).Artifact
		awaitSettled(t, database, source.ID)
		held := requireBlockAsk(t, handler, issue, source.ID, "held_q")
		design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design", question)).Artifact
		testwait.UntilPolling(t, 20*time.Millisecond, "design.md's block to show source.md's open ask as a copy", copyShows(design.ID, held, "open"))

		removedDocument(t, handler, design.ID)
		requireAskReads(t, handler, held, "source.md's ask", "open", "")
		answerPostgres(t, handler, held)
		restoredDocument(t, handler, design.ID)
		testwait.UntilPolling(t, 20*time.Millisecond, "the restored copy to show source.md's ask answered", copyShows(design.ID, held, "answered"))
	})

	t.Run("another document holds a copy of the deleted document's open ask", func(t *testing.T) {
		issue := createInteractionIssue(t, handler, "CPOP", "A copy of a withdrawn ask", "The spec.\n").Key
		question := askBlockText("shared_q", "Which store keeps the shared records?")
		design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design", question)).Artifact
		awaitSettled(t, database, design.ID)
		shared := requireBlockAsk(t, handler, issue, design.ID, "shared_q")
		notes := uploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", documentOf("The notes", question)).Artifact
		testwait.UntilPolling(t, 20*time.Millisecond, "notes.md's block to show design.md's ask as a copy", copyShows(notes.ID, shared, "open"))
		if own := findBlockAsk(t, handler, issue, notes.ID, "shared_q"); own != "" {
			t.Fatalf("ask %s indexes the copy's block before the delete, want none", own)
		}

		removedDocument(t, handler, design.ID)
		requireDeleteWithdrawn(t, handler, shared, "design.md's ask", "design.md")
		own := ""
		testwait.UntilPolling(t, 20*time.Millisecond, "the copy's block to index an open ask of its own", func() (string, bool) {
			own = findBlockAsk(t, handler, issue, notes.ID, "shared_q")
			return own, own != "" && own != shared && readBlockAsk(t, handler, own).State == "open"
		})

		restoredDocument(t, handler, design.ID)
		requireAskReads(t, handler, shared, "design.md's ask after the restore", "open", "")
		requireAskReads(t, handler, own, "the copy's own ask after the restore", "open", "")
		awaitSettled(t, database, design.ID, notes.ID)
		if still := findBlockAsk(t, handler, issue, notes.ID, "shared_q"); still != own {
			t.Fatalf("the copy's block is indexed by ask %q after the restore, want its own ask %s", still, own)
		}
	})

	t.Run("another document holds a copy of the deleted document's answered ask", func(t *testing.T) {
		issue := createInteractionIssue(t, handler, "CPAN", "A copy of a decided ask", "The spec.\n").Key
		question := askBlockText("decided_q", "Which store keeps the decided records?")
		design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design", question)).Artifact
		awaitSettled(t, database, design.ID)
		decided := requireBlockAsk(t, handler, issue, design.ID, "decided_q")
		answerPostgres(t, handler, decided)
		notes := uploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", documentOf("The notes", question)).Artifact
		testwait.UntilPolling(t, 20*time.Millisecond, "notes.md's block to show design.md's answered ask as a copy", copyShows(notes.ID, decided, "answered"))

		removedDocument(t, handler, design.ID)
		edit := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line that settles the copy."}},
		}, "alice")
		if edit.Code != http.StatusOK {
			t.Fatalf("edit notes.md: status=%d body=%s", edit.Code, edit.Body.String())
		}
		awaitSettled(t, database, notes.ID)
		requireAskReads(t, handler, decided, "design.md's answered ask", "answered", "")
		if text, shows := copyShows(notes.ID, decided, "answered")(); !shows {
			t.Fatalf("notes.md no longer shows the answered ask as a copy:\n%s", text)
		}
		if own := findBlockAsk(t, handler, issue, notes.ID, "decided_q"); own != "" {
			t.Fatalf("ask %s indexes the copy's block, want none", own)
		}
	})
}

// An answer to an ask of a deleted document is refused 410 ARTIFACT_DELETED, a change of an
// answered ask's answer and a first answer, a decline and a resolve of the ask the delete
// withdrew alike, at /api/v1 and /api/v2; each ask's row stays as it was, and after the restore
// the document holds the versions it held before the delete.
func TestAnAnswerToAnAskOfADeletedDocumentIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "ANSR", "Answers to a deleted document", "The spec.\n").Key
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("kept_q", "Which store keeps the kept records?"),
		askBlockText("dropped_q", "Which store keeps the dropped records?"))).Artifact
	awaitSettled(t, database, design.ID)
	kept := requireBlockAsk(t, handler, issue, design.ID, "kept_q")
	dropped := requireBlockAsk(t, handler, issue, design.ID, "dropped_q")
	answerPostgres(t, handler, kept)
	awaitSettled(t, database, design.ID)
	versions := specVersionCount(t, database, design.ID)
	answer := readBlockAsk(t, handler, kept).Answer

	removedDocument(t, handler, design.ID)
	rows := askRowTexts(t, database, kept, dropped)
	for _, refused := range []struct {
		what, method, target string
		body                 map[string]any
	}{
		{"a change of the answered ask's answer", http.MethodPost, "/api/v1/asks/" + kept + "/answer", map[string]any{
			"selected": []string{"Files"}, "text": "We keep files after all.", "expected_edited_at": nil, "expected_answer_at": answer.At,
		}},
		{"a change of the answered ask's answer at /api/v2", http.MethodPut, "/api/v2/asks/" + kept + "/state", map[string]any{
			"state": "answered", "selected": []string{"Files"}, "expected_edited_at": nil, "expected_answer_at": answer.At,
		}},
		{"an answer to the withdrawn ask", http.MethodPost, "/api/v1/asks/" + dropped + "/answer", map[string]any{
			"selected": []string{"Files"}, "expected_edited_at": nil,
		}},
		{"a decline of the withdrawn ask", http.MethodPost, "/api/v1/asks/" + dropped + "/decline", map[string]any{"note": "Not now."}},
		{"a resolve of the withdrawn ask", http.MethodPost, "/api/v1/asks/" + dropped + "/resolve", map[string]any{
			"kind": "resolved", "reason": "Settled elsewhere.",
		}},
		{"a resolve of the withdrawn ask at /api/v2", http.MethodPut, "/api/v2/asks/" + dropped + "/state", map[string]any{
			"state": "resolved", "reason": "Settled elsewhere.",
		}},
	} {
		requireDeletedAnswer(t, refused.what, dispatchRequest(t, handler, refused.method, refused.target, refused.body, "alice"))
	}
	if after := askRowTexts(t, database, kept, dropped); !slices.Equal(after, rows) {
		t.Fatalf("the refused writes moved the asks:\nbefore %v\nafter  %v", rows, after)
	}

	restoredDocument(t, handler, design.ID)
	awaitSettled(t, database, design.ID)
	if got := specVersionCount(t, database, design.ID); got != versions {
		t.Fatalf("after the restore design.md holds %d versions, want the %d it held before the delete", got, versions)
	}
	requireAskReads(t, handler, kept, "the answered ask after the restore", "answered", "")
}

// On an open issue the restore opens exactly the asks the delete withdrew, the block ask and the
// approval request, each with an ask.opened, and an ask resolved before the delete stays
// resolved. A project document's withdrawn ask opens the same way, its ask.opened in the
// document's own events.
func TestTheRestoreOpensTheAsksTheDeleteWithdrew(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RSTO", "Asks a restore opens", "The spec.\n").Key
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("reopened_q", "Which store keeps the reopened records?"),
		askBlockText("settled_q", "Which store keeps the settled records?"))).Artifact
	project := uploadDocument(t, handler, "/api/v1/projects/RSTO", "notes.md", documentOf("The notes",
		askBlockText("project_q", "Which store keeps the project's records?"))).Artifact
	awaitSettled(t, database, design.ID, project.ID)
	reopened := requireBlockAsk(t, handler, issue, design.ID, "reopened_q")
	settled := requireBlockAsk(t, handler, issue, design.ID, "settled_q")
	projectAsk := askOfBlock(t, handler, "/api/v1/artifacts/"+project.ID+"/asks", project.ID, "project_q")
	if resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+settled+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled before the delete."}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the settled ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	approval := requestApproval(t, handler, design.ID).ID
	removedDocument(t, handler, design.ID)
	removedDocument(t, handler, project.ID)
	requireDeleteWithdrawn(t, handler, reopened, "the open block ask", "design.md")
	requireDeleteWithdrawn(t, handler, approval, "the approval request", "design.md")
	openedBefore := askEventIDs(t, database, issue, "", "ask.opened", "")

	restored := restoredDocument(t, handler, design.ID)
	restoredDocument(t, handler, project.ID)

	requireAskReads(t, handler, reopened, "the block ask after the restore", "open", "")
	requireAskReads(t, handler, approval, "the approval request after the restore", "open", "")
	requireAskReads(t, handler, settled, "the ask resolved before the delete", "resolved", "resolved")
	requireAskReads(t, handler, projectAsk, "notes.md's ask after the restore", "open", "")
	if restored.Approval == nil || restored.Approval.AskID == nil || *restored.Approval.AskID != approval {
		t.Errorf("the restore answers the approval %+v, want the open request %s", restored.Approval, approval)
	}
	opened := askEventIDs(t, database, issue, "", "ask.opened", "")[len(openedBefore):]
	if want := sorted([]string{reopened, approval}); !slices.Equal(sorted(opened), want) {
		t.Errorf("the restore appended ask.opened for %v, want one for each of %v", opened, want)
	}
	if got := askEventIDs(t, database, "", project.ID, "ask.opened", ""); !slices.Contains(got, projectAsk) {
		t.Errorf("notes.md's own events hold ask.opened for %v, want one for %s", got, projectAsk)
	}
}

// On a closed issue the restore leaves the asks the delete withdrew withdrawn, as the close leaves
// an ask, and the issue's reopen opens them.
func TestTheRestoreOnAClosedIssueLeavesTheAsksToTheReopen(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RSTC", "A restore on a closed issue", "The spec.\n").Key
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("waiting_q", "Which store keeps the waiting records?"))).Artifact
	awaitSettled(t, database, design.ID)
	waiting := requireBlockAsk(t, handler, issue, design.ID, "waiting_q")
	removedDocument(t, handler, design.ID)
	requireDeleteWithdrawn(t, handler, waiting, "the open block ask", "design.md")
	closeArtifactIssue(t, handler, issue)

	restoredDocument(t, handler, design.ID)
	ask := requireAskReads(t, handler, waiting, "the ask on the closed issue after the restore", "resolved", model.AskResolutionWithdrawn)
	if ask.Resolution.Reason != withdrawnReason(issue) {
		t.Fatalf("the restore withdrew the ask with %q, want the close's reason %q", ask.Resolution.Reason, withdrawnReason(issue))
	}
	setIssueStatus(t, handler, issue, "backlog")
	requireAskReads(t, handler, waiting, "the ask after the reopen", "open", "")
}

// A close, then a delete, then a reopen: the close withdraws every ask, the delete makes the
// deleted document's asks document_deleted with ask.resolved events carrying thread_logins [],
// and the reopen opens the asks of the other document and none of the deleted one's; an ask of
// the deleted document a close by an earlier release left withdrawn stays closed too. The restore
// on the reopened issue opens the deleted document's ask.
func TestTheReopenOpensNoAskOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RPEN", "A reopen and a deleted document", "The spec.\n").Key
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", documentOf("The notes",
		askBlockText("notes_q", "Which store keeps the notes?"))).Artifact
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("design_q", "Which store keeps the design?"),
		askBlockText("earlier_q", "Which store keeps the earlier records?"))).Artifact
	awaitSettled(t, database, notes.ID, design.ID)
	notesAsk := requireBlockAsk(t, handler, issue, notes.ID, "notes_q")
	designAsk := requireBlockAsk(t, handler, issue, design.ID, "design_q")
	earlier := requireBlockAsk(t, handler, issue, design.ID, "earlier_q")
	closeArtifactIssue(t, handler, issue)
	requireAskReads(t, handler, designAsk, "design.md's ask after the close", "resolved", model.AskResolutionWithdrawn)
	resolvedBefore := askEventIDs(t, database, issue, "", "ask.resolved", "")

	removedDocument(t, handler, design.ID)
	requireDeleteWithdrawn(t, handler, designAsk, "design.md's ask, which the close withdrew", "design.md")
	if after := askEventIDs(t, database, issue, "", "ask.resolved", "")[len(resolvedBefore):]; !slices.Equal(sorted(after), sorted([]string{designAsk, earlier})) {
		t.Fatalf("the delete of a closed issue's document appended ask.resolved for %v, want %v", after, []string{designAsk, earlier})
	}
	withdrawByHand(t, database, earlier, issue)

	setIssueStatus(t, handler, issue, "backlog")
	requireAskReads(t, handler, notesAsk, "notes.md's ask after the reopen", "open", "")
	requireDeleteWithdrawn(t, handler, designAsk, "design.md's ask after the reopen", "design.md")
	requireAskReads(t, handler, earlier, "the deleted document's ask an earlier close left withdrawn", "resolved", model.AskResolutionWithdrawn)

	restoredDocument(t, handler, design.ID)
	requireAskReads(t, handler, designAsk, "design.md's ask after the restore", "open", "")
}

// The ask repair opens no ask of a deleted document: an issue reopened once, an ask of a deleted
// document and one of a live document each left withdrawn as an earlier release's close leaves
// one. The repair, run for the issue through its test hook, opens the live document's ask and
// answers it, leaves the deleted document's closed, and its candidates name the issue no more.
func TestTheAskRepairOpensNoAskOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "RPAR", "A repair and a deleted document", "The spec.\n").Key
	setIssueStatus(t, handler, issue, "done")
	setIssueStatus(t, handler, issue, "backlog")
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("repaired_q", "Which store keeps the repaired records?"))).Artifact
	live := uploadDocument(t, handler, "/api/v1/issues/"+issue, "live.md", documentOf("The live notes",
		askBlockText("control_q", "Which store keeps the control records?"))).Artifact
	awaitSettled(t, database, design.ID, live.ID)
	repaired := requireBlockAsk(t, handler, issue, design.ID, "repaired_q")
	control := requireBlockAsk(t, handler, issue, live.ID, "control_q")
	removedDocument(t, handler, design.ID)
	withdrawByHand(t, database, repaired, issue)
	withdrawByHand(t, database, control, issue)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/_test/ask-repair", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/issues/{key}/_test/ask-repair: status=%d body=%s", response.Code, response.Body.String())
	}
	if opened := decodeBody[askRepairHookAnswer](t, response).Opened; !slices.Equal(opened, []string{control}) {
		t.Fatalf("the repair opened %v, want the live document's ask %s alone", opened, control)
	}
	requireAskReads(t, handler, control, "the live document's ask", "open", "")
	requireAskReads(t, handler, repaired, "the deleted document's ask", "resolved", model.AskResolutionWithdrawn)
	var candidates []string
	var began time.Time
	if err := database.Pool.QueryRow(context.Background(), issueAskRepairCandidates, nil, nil).Scan(&began, &candidates); err != nil {
		t.Fatalf("list the repair's candidates: %v", err)
	}
	if slices.Contains(candidates, issue) {
		t.Fatalf("the repair's candidates %v name %s, whose one withdrawn ask is the deleted document's", candidates, issue)
	}
}

// An edit made before the delete that no settlement saved is in the document after the restore:
// the delete keeps the document's pending settlement, which no settlement of the deleted document
// takes - the issue's settlements leave it out and one of it ends saying nothing - and the
// restore marks it again and arms it, and its settlement versions the edit.
func TestAnEditTypedBeforeTheDeleteComesBackWithTheRestore(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which settles nothing on demand", deps.Docs)
	}
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "EDIT", "An edit before the delete", "The spec.\n").Key
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# The design\n\nThe first words.\n").Artifact
	const typed = "A line typed before the delete."
	if edit := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": typed}},
	}, "alice"); edit.Code != http.StatusOK {
		t.Fatalf("edit design.md: status=%d body=%s", edit.Code, edit.Body.String())
	}
	if !documentOwesSettlement(t, database, design.ID) {
		t.Fatal("design.md owes no settlement after the edit, which this test needs unsettled")
	}
	versions := specVersionCount(t, database, design.ID)

	removedDocument(t, handler, design.ID)
	if err := documents.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatalf("settle the issue's documents while design.md is deleted: %v", err)
	}
	if !documentOwesSettlement(t, database, design.ID) || specVersionCount(t, database, design.ID) != versions {
		t.Fatalf("while design.md is deleted it owes a settlement %t and holds %d versions, want its pending row kept and the %d versions it held",
			documentOwesSettlement(t, database, design.ID), specVersionCount(t, database, design.ID), versions)
	}

	restoredDocument(t, handler, design.ID)
	if err := documents.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatalf("settle the issue's documents after the restore: %v", err)
	}
	awaitSettled(t, database, design.ID)
	var latest string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, design.ID).Scan(&latest); err != nil {
		t.Fatalf("read design.md's latest version: %v", err)
	}
	if !strings.Contains(latest, typed) {
		t.Fatalf("design.md's latest version after the restore is\n%s\nwant it to hold the edit typed before the delete", latest)
	}
}

// requireAskMatchesAtCut takes a cut after settling served, reads askID both live and at that cut
// through GET /api/v1/asks/{id}, and fails the test unless the two answers agree in state and in
// every field of resolution.
func requireAskMatchesAtCut(t *testing.T, handler http.Handler, database *store.Store, served *server, askID, what string) model.Ask {
	t.Helper()
	settleServed(t, served)
	cut := databaseCut(t, database)
	live := readBlockAsk(t, handler, askID)
	response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/asks/"+askID, cut), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: GET /api/v1/asks/%s at cut %s: status=%d body=%s", what, askID, cut, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("%s: %s = %q, want %s", what, contracts.DispatchAsOfHeader, named, cut)
	}
	atCut := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, response).Ask
	if atCut.State != live.State {
		t.Fatalf("%s (ask %s): state at cut = %q, live = %q", what, askID, atCut.State, live.State)
	}
	if (atCut.Resolution == nil) != (live.Resolution == nil) {
		t.Fatalf("%s (ask %s): resolution at cut = %+v, live = %+v", what, askID, atCut.Resolution, live.Resolution)
	}
	if atCut.Resolution != nil && live.Resolution != nil {
		a, b := *atCut.Resolution, *live.Resolution
		if a.Kind != b.Kind || a.Reason != b.Reason || a.DispatchWords != b.DispatchWords || !reflect.DeepEqual(a.Actor, b.Actor) || !a.At.Equal(b.At) {
			t.Fatalf("%s (ask %s): resolution at cut = %+v, live = %+v", what, askID, a, b)
		}
	}
	return live
}

// requireNewestResolvedThreadLoginsEmpty fails the test unless the newest ask.resolved event for
// askID carries thread_logins as an explicit empty array ([]), naming nobody so the web refreshes
// no other viewer's Inbox Replies rows.
func requireNewestResolvedThreadLoginsEmpty(t *testing.T, database *store.Store, askID, what string) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload->'thread_logins' from events
		where type = 'ask.resolved' and payload->>'id' = $1
		order by id desc limit 1
	`, askID).Scan(&raw); err != nil {
		t.Fatalf("%s: read newest ask.resolved thread_logins for %s: %v", what, askID, err)
	}
	if len(raw) == 0 {
		t.Fatalf("%s (ask %s): newest ask.resolved omits thread_logins, want []", what, askID)
	}
	var logins []string
	if err := json.Unmarshal(raw, &logins); err != nil {
		t.Fatalf("%s (ask %s): decode thread_logins %s: %v", what, askID, raw, err)
	}
	if logins == nil || len(logins) != 0 {
		t.Fatalf("%s (ask %s): newest ask.resolved thread_logins = %#v, want []", what, askID, logins)
	}
}

// Across every order of an issue's close, a document's delete and its restore on a closed issue,
// the ask read at a cut after each write equals the live read in state and in every field of
// resolution, for both a block ask and an approval request; and each rewrite of an already-closed
// ask records thread_logins [] so no other viewer's Replies rows refresh.
func TestAnAskReadAtACutMatchesTheLiveReadAcrossDeleteAndRestore(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, project string) (http.Handler, *store.Store, *server, string, model.Artifact, string, string) {
		t.Helper()
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, handler, project, "As-of delete and restore asks", "The spec.\n").Key
		design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
			askBlockText("cut_q", "Which store keeps the cut records?"))).Artifact
		awaitSettled(t, database, design.ID)
		blockAsk := requireBlockAsk(t, handler, issue, design.ID, "cut_q")
		approval := requestApproval(t, handler, design.ID).ID
		// Give alice a Replies row on blockAsk's thread so an event naming thread logins would
		// name her, proving the closed-to-closed rewrites carry [] instead.
		createThreadComment(t, handler, issue, map[string]any{"body": "Noted.", "ask_id": blockAsk}, "alice")
		return handler, database, served, issue, design, blockAsk, approval
	}

	t.Run("close then delete", func(t *testing.T) {
		t.Parallel()
		handler, database, served, issue, design, blockAsk, approval := setup(t, "CUDL")
		closeArtifactIssue(t, handler, issue)
		time.Sleep(5 * time.Millisecond)
		if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+design.ID, nil, "bob"); response.Code != http.StatusNoContent {
			t.Fatalf("delete design.md as bob: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, ask := range []struct{ name, id string }{{"block ask", blockAsk}, {"approval request", approval}} {
			got := requireAskMatchesAtCut(t, handler, database, served, ask.id, "after close then delete, "+ask.name)
			if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != model.AskResolutionDocumentDeleted || got.Resolution.Actor.ID != "bob" {
				t.Fatalf("after close then delete, %s reads %s %+v, want document_deleted by bob", ask.name, got.State, got.Resolution)
			}
		}
		requireNewestResolvedThreadLoginsEmpty(t, database, blockAsk, "after close then delete")
	})

	t.Run("delete then close then restore", func(t *testing.T) {
		t.Parallel()
		handler, database, served, issue, design, blockAsk, approval := setup(t, "DCLR")
		removedDocument(t, handler, design.ID)
		closeArtifactIssue(t, handler, issue)
		time.Sleep(5 * time.Millisecond)
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/restores", nil, "bob"); response.Code != http.StatusOK {
			t.Fatalf("restore design.md as bob: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, ask := range []struct{ name, id string }{{"block ask", blockAsk}, {"approval request", approval}} {
			got := requireAskMatchesAtCut(t, handler, database, served, ask.id, "after delete then close then restore, "+ask.name)
			if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != model.AskResolutionWithdrawn || got.Resolution.Reason != withdrawnReason(issue) || got.Resolution.Actor.ID != "bob" {
				t.Fatalf("after delete then close then restore, %s reads %s %+v, want withdrawn by bob", ask.name, got.State, got.Resolution)
			}
		}
		requireNewestResolvedThreadLoginsEmpty(t, database, blockAsk, "after delete then close then restore")
	})

	t.Run("close then delete then restore", func(t *testing.T) {
		t.Parallel()
		handler, database, served, issue, design, blockAsk, approval := setup(t, "CDRS")
		closeArtifactIssue(t, handler, issue)
		time.Sleep(5 * time.Millisecond)
		if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+design.ID, nil, "bob"); response.Code != http.StatusNoContent {
			t.Fatalf("delete design.md as bob: status=%d body=%s", response.Code, response.Body.String())
		}
		time.Sleep(5 * time.Millisecond)
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/restores", nil, "carol"); response.Code != http.StatusOK {
			t.Fatalf("restore design.md as carol: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, ask := range []struct{ name, id string }{{"block ask", blockAsk}, {"approval request", approval}} {
			got := requireAskMatchesAtCut(t, handler, database, served, ask.id, "after close then delete then restore, "+ask.name)
			if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != model.AskResolutionWithdrawn || got.Resolution.Reason != withdrawnReason(issue) || got.Resolution.Actor.ID != "carol" {
				t.Fatalf("after close then delete then restore, %s reads %s %+v, want withdrawn by carol", ask.name, got.State, got.Resolution)
			}
		}
		requireNewestResolvedThreadLoginsEmpty(t, database, blockAsk, "after close then delete then restore")
	})
}

// Restoring a document with a withdrawn block ask on a two-process fleet must not ask the other
// room-sync member for a flush while holding the document's advisory lock, on an open issue or a
// closed one: the restore joins the document's live write before taking the room lock, so no ERROR
// line names a skipped flush and the restored block shows the ask's state as it now stands.
func TestTheRestoreAsksNoRoomFlushUnderTheDocumentsLock(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	for _, test := range []struct {
		name   string
		closed bool
	}{
		{name: "on an open issue"},
		{name: "on a closed issue", closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs := &storetest.LockedLog{}
			logtest.SetDefault(t, slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			handler, database, deps := newTestServer(t, testServerOptions{})
			documentService, ok := deps.Docs.(*docs.Service)
			if !ok {
				t.Fatalf("the test server's document service is %T, want *docs.Service", deps.Docs)
			}
			runDocumentRoomSync(t, database, documentService)
			// The second envoy-dispatch process: its own pool and room sync, so it is a room-sync
			// member of this database and every flush is asked of it.
			second := storetest.SecondProcess(t, database)
			other := docs.New(docs.Deps{Store: second, Identity: headerIdentity(second), Settle: time.Hour})
			t.Cleanup(func() { _ = other.Shutdown(context.Background()) })
			runDocumentRoomSync(t, second, other)

			issue := createInteractionIssue(t, handler, "FLSH", "Restore with a second room-sync member", "The spec.\n").Key
			design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
				askBlockText("restore_q", "Which store keeps the restored records?"))).Artifact
			awaitSettled(t, database, design.ID)
			askID := requireBlockAsk(t, handler, issue, design.ID, "restore_q")
			removedDocument(t, handler, design.ID)
			if test.closed {
				closeArtifactIssue(t, handler, issue)
			}

			restoredDocument(t, handler, design.ID)
			if logged := logs.String(); strings.Contains(logged, "flush was asked for while holding") || strings.Contains(logged, skippedFlushLog) {
				t.Fatalf("the restore asked for a room flush while holding the document's advisory lock:\n%s", logged)
			}
			if test.closed {
				requireAskReads(t, handler, askID, "the block ask on the closed issue after the restore", "resolved", model.AskResolutionWithdrawn)
				requireLiveText(t, handler, design.ID, `#restore_q urgency="med" multiple="false" state="resolved"`)
				return
			}
			requireAskReads(t, handler, askID, "the block ask on the open issue after the restore", "open", "")
			requireLiveText(t, handler, design.ID, `#restore_q urgency="med" multiple="false" state="open"`)
		})
	}
}
