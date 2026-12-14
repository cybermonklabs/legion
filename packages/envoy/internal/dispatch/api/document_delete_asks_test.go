package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// specVersionCount is how many versions the document artifactID has.
func specVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return count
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
	if ask.Resolution.Reason != WithdrawnReason(issue) {
		t.Fatalf("the restore withdrew the ask with %q, want the close's reason %q", ask.Resolution.Reason, WithdrawnReason(issue))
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

// These fixtures run no settlement resumption, and one holds the debounce at an hour to keep
// another document malformed, so their setup must settle the intended issue explicitly.
func settleRepairDocuments(t *testing.T, database *store.Store, documents *docs.Service, issue string, ids ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	if err := documents.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatalf("settle %s before the next repair step: %v", issue, err)
	}
	testwait.Eventually(t, fmt.Sprintf("documents %v to owe no settlement", ids), func() bool {
		var pending int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])
		`, ids).Scan(&pending); err != nil {
			t.Fatalf("read pending settlements for %v: %v", ids, err)
		}
		return pending == 0
	})
}

// The ask repair opens no ask of a deleted document: an issue reopened once, an ask of a deleted
// document and one of a live document each left withdrawn as an earlier release's close leaves
// one. The repair, run for the issue through its test hook, opens the live document's ask and
// answers it, leaves the deleted document's closed, and its candidates name the issue no more.
func TestTheAskRepairOpensNoAskOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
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

	makeRLSPrivate(t, database, deps.Events, "RPAR")
	// Draining the first hook's work before rewinding the ask prevents a settlement from
	// satisfying the second hook's transition; this fixture starts no boot or interval repair.
	awaitBackgroundWrites(t, served)
	settleRepairDocuments(t, database, deps.Docs.(*docs.Service), issue, live.ID)
	hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue, nil, "bob")
	if hidden.Code != http.StatusNotFound {
		t.Fatalf("bob reads the hidden repair target: %d %s, want 404", hidden.Code, hidden.Body.String())
	}
	withdrawByHand(t, database, control, issue)
	requireAskReads(t, handler, control, "the hidden issue's live ask before the hook", "resolved", model.AskResolutionWithdrawn)
	seq := lastIssueSeq(t, database, issue)
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/_test/ask-repair", nil, "bob")
	requireAskReads(t, handler, control, "the hidden issue's live ask repaired by the test hook", "open", "")
	if response.Code != http.StatusOK {
		t.Fatalf("repair the hidden issue through the test hook: %d %s", response.Code, response.Body.String())
	}
	if opened := decodeBody[askRepairHookAnswer](t, response).Opened; !slices.Equal(opened, []string{control}) {
		t.Fatalf("hidden issue repair opened %v, want the live document's ask %s alone", opened, control)
	}
	requireAskReads(t, handler, repaired, "the hidden issue's deleted document ask after the hook", "resolved", model.AskResolutionWithdrawn)
	if got := askEventsAfter(t, database, issue, seq, control, "ask.opened"); got != 1 {
		t.Fatalf("the hidden issue's hook appended %d ask.opened events for its live ask, want 1", got)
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

// setupAsksAcrossDeleteAndRestore is an open issue of a new project named project whose design.md
// holds one block ask and one approval request a session opened, and alice's reply in the block
// ask's thread, which gives her a Replies row there: an event naming the thread's logins would
// name her. It answers the handler, the database, the server, the issue's key, the document and
// the two asks' ids.
func setupAsksAcrossDeleteAndRestore(t *testing.T, project string) (http.Handler, *store.Store, *server, string, model.Artifact, string, string) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, project, "As-of delete and restore asks", "The spec.\n").Key
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("cut_q", "Which store keeps the cut records?"))).Artifact
	awaitSettled(t, database, design.ID)
	blockAsk := requireBlockAsk(t, handler, issue, design.ID, "cut_q")
	approval := requestApproval(t, handler, design.ID).ID
	createThreadComment(t, handler, issue, map[string]any{"body": "Noted.", "ask_id": blockAsk}, "alice")
	return handler, database, served, issue, design, blockAsk, approval
}

// Across every order of an issue's close, a document's delete and its restore on a closed issue,
// the ask read at a cut after each write equals the live read in state and in every field of
// resolution, for both a block ask and an approval request; and each rewrite of an already-closed
// ask records thread_logins [] so no other viewer's Replies rows refresh.
func TestAnAskReadAtACutMatchesTheLiveReadAcrossDeleteAndRestore(t *testing.T) {
	t.Parallel()
	t.Run("close then delete", func(t *testing.T) {
		t.Parallel()
		handler, database, served, issue, design, blockAsk, approval := setupAsksAcrossDeleteAndRestore(t, "CUDL")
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
		handler, database, served, issue, design, blockAsk, approval := setupAsksAcrossDeleteAndRestore(t, "DCLR")
		removedDocument(t, handler, design.ID)
		closeArtifactIssue(t, handler, issue)
		time.Sleep(5 * time.Millisecond)
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/restores", nil, "bob"); response.Code != http.StatusOK {
			t.Fatalf("restore design.md as bob: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, ask := range []struct{ name, id string }{{"block ask", blockAsk}, {"approval request", approval}} {
			got := requireAskMatchesAtCut(t, handler, database, served, ask.id, "after delete then close then restore, "+ask.name)
			if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != model.AskResolutionWithdrawn || got.Resolution.Reason != WithdrawnReason(issue) || got.Resolution.Actor.ID != "bob" {
				t.Fatalf("after delete then close then restore, %s reads %s %+v, want withdrawn by bob", ask.name, got.State, got.Resolution)
			}
		}
		requireNewestResolvedThreadLoginsEmpty(t, database, blockAsk, "after delete then close then restore")
	})

	t.Run("close then delete then restore", func(t *testing.T) {
		t.Parallel()
		handler, database, served, issue, design, blockAsk, approval := setupAsksAcrossDeleteAndRestore(t, "CDRS")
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
			if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != model.AskResolutionWithdrawn || got.Resolution.Reason != WithdrawnReason(issue) || got.Resolution.Actor.ID != "carol" {
				t.Fatalf("after close then delete then restore, %s reads %s %+v, want withdrawn by carol", ask.name, got.State, got.Resolution)
			}
		}
		requireNewestResolvedThreadLoginsEmpty(t, database, blockAsk, "after close then delete then restore")
	})
}

// askResolution is one ask.resolved of an issue's history: its id, and what its payload says of
// the ask, as the events table holds it.
type askResolution struct {
	id      int64
	payload struct {
		ID           string               `json:"id"`
		Quiet        bool                 `json:"quiet"`
		ThreadLogins []string             `json:"thread_logins"`
		Resolution   *model.AskResolution `json:"resolution"`
	}
}

// askResolutionsBetween is every ask.resolved of issue's history whose id is above after and not
// above through, in log order.
func askResolutionsBetween(t *testing.T, database *store.Store, issue string, after, through int64) []askResolution {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload from events
		where issue_key = $1 and type = 'ask.resolved' and id > $2 and id <= $3
		order by id
	`, issue, after, through)
	if err != nil {
		t.Fatalf("read the ask.resolved events of %s: %v", issue, err)
	}
	defer rows.Close()
	var resolutions []askResolution
	for rows.Next() {
		var resolution askResolution
		var payload []byte
		if err := rows.Scan(&resolution.id, &payload); err != nil {
			t.Fatalf("scan an ask.resolved of %s: %v", issue, err)
		}
		if err := json.Unmarshal(payload, &resolution.payload); err != nil {
			t.Fatalf("decode ask.resolved %d of %s: %v", resolution.id, issue, err)
		}
		resolutions = append(resolutions, resolution)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask.resolved events of %s: %v", issue, err)
	}
	return resolutions
}

// On a closed issue, the delete of a document rewrites each ask the close withdrew to
// document_deleted, and the restore rewrites each such ask back to withdrawn. Each rewrite appends
// one ask.resolved marked quiet, with thread_logins [] and the resolution the live read gives,
// and the read at a cut equals the live read. The outbox publishes each such event on the issue's
// own topic alone, once in each of its two subjects (the key-only one, then the project-keyed
// one), on an issue routed to a session and with a session following both asks: neither the route
// nor the follower is told again that an ask closed. The resolution before the rewrite
// in each order - the close's withdrawal, or the delete's of an ask still open - closed an open
// ask: it is not quiet, and reaches the route and the follower, so the issue is one where a
// resolution reaches both.
func TestAClosedIssuesAskRewritesAreQuietResolutions(t *testing.T) {
	t.Parallel()
	const routed = "session-routed"
	follower, _ := sessionActor()["id"].(string)
	for _, tc := range []struct {
		name    string
		project string
		// before closes the issue, with whatever comes first in this order.
		before func(t *testing.T, handler http.Handler, issue, document string)
		// rewrite is the write on the closed issue whose ask.resolved events are the rewrites, by
		// bob.
		rewrite func(t *testing.T, handler http.Handler, document string)
		// kind and reason are the resolution the rewrite leaves each ask with.
		kind   string
		reason func(issue string) string
	}{
		{
			name:    "close then delete",
			project: "QCDL",
			before: func(t *testing.T, handler http.Handler, issue, _ string) {
				closeArtifactIssue(t, handler, issue)
			},
			rewrite: func(t *testing.T, handler http.Handler, document string) {
				if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document, nil, "bob"); response.Code != http.StatusNoContent {
					t.Fatalf("delete design.md as bob: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			kind:   model.AskResolutionDocumentDeleted,
			reason: func(string) string { return deleteWithdrawnReason("design.md") },
		},
		{
			name:    "delete then close then restore",
			project: "QDCR",
			before: func(t *testing.T, handler http.Handler, issue, document string) {
				removedDocument(t, handler, document)
				closeArtifactIssue(t, handler, issue)
			},
			rewrite: func(t *testing.T, handler http.Handler, document string) {
				if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/restores", nil, "bob"); response.Code != http.StatusOK {
					t.Fatalf("restore design.md as bob: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			kind:   model.AskResolutionWithdrawn,
			reason: WithdrawnReason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, issue, design, blockAsk, approval := setupAsksAcrossDeleteAndRestore(t, tc.project)
			if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
				"route": "session:" + routed,
			}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("route %s to %s: status=%d body=%s", issue, routed, response.Code, response.Body.String())
			}
			// The session that opened the approval request follows it; its reply in the block
			// ask's thread makes it a follower of that ask too.
			if response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "Watching this one.", "ask_id": blockAsk, "actor": sessionActor(),
			}); response.Code != http.StatusCreated {
				t.Fatalf("a session's reply on the block ask: status=%d body=%s", response.Code, response.Body.String())
			}
			start := eventHead(t, database)
			tc.before(t, handler, issue, design.ID)
			time.Sleep(5 * time.Millisecond)
			head := eventHead(t, database)
			tc.rewrite(t, handler, design.ID)
			end := eventHead(t, database)

			closes := askResolutionsBetween(t, database, issue, start, head)
			rewrites := askResolutionsBetween(t, database, issue, head, end)
			for _, ask := range []struct{ name, id string }{{"block ask", blockAsk}, {"approval request", approval}} {
				what := tc.name + ", " + ask.name
				live := requireAskMatchesAtCut(t, handler, database, served, ask.id, what)
				if live.Resolution == nil || live.Resolution.Kind != tc.kind || live.Resolution.Reason != tc.reason(issue) || live.Resolution.Actor.ID != "bob" {
					t.Fatalf("%s reads %s %+v, want %s by bob", what, live.State, live.Resolution, tc.kind)
				}
				of := func(resolutions []askResolution) []askResolution {
					var mine []askResolution
					for _, resolution := range resolutions {
						if resolution.payload.ID == ask.id {
							mine = append(mine, resolution)
						}
					}
					return mine
				}
				if closed := of(closes); len(closed) != 1 || closed[0].payload.Quiet {
					t.Fatalf("%s: the writes before the rewrite appended %+v, want one ask.resolved not marked quiet", what, closed)
				}
				rewrite := of(rewrites)
				if len(rewrite) != 1 {
					t.Fatalf("%s: the rewrite appended %+v, want one ask.resolved", what, rewrite)
				}
				payload := rewrite[0].payload
				if !payload.Quiet || payload.ThreadLogins == nil || len(payload.ThreadLogins) != 0 {
					t.Fatalf("%s: the rewrite's ask.resolved has quiet %t and thread_logins %#v, want quiet true and []", what, payload.Quiet, payload.ThreadLogins)
				}
				if got := payload.Resolution; got == nil || got.Kind != live.Resolution.Kind || got.Reason != live.Resolution.Reason ||
					!reflect.DeepEqual(got.Actor, live.Resolution.Actor) || !got.At.Equal(live.Resolution.At) {
					t.Fatalf("%s: the rewrite's ask.resolved carries the resolution %+v, want the live read's %+v", what, got, live.Resolution)
				}
			}

			published := &recordingOutboxPublisher{}
			runOutboxBeside(t, served.deps, published)
			testwait.UntilPolling(t, 10*time.Millisecond, "the outbox to publish every event of the issue (the count still unpublished)", func() (int64, bool) {
				unpublished := countRows(t, database, `select count(*) from events where issue_key = $1 and published_at is null`, issue)
				return unpublished, unpublished == 0
			})
			issueTopics := []string{
				contracts.LegacyDispatchIssueSubject(issue, "ask.resolved"),
				contracts.DispatchIssueSubject(tc.project, issue, "ask.resolved"),
			}
			routeTopic, followerTopic := contracts.LegacyAgentSubject(routed), contracts.LegacyAgentSubject(follower)
			for _, closed := range closes {
				if destinations := publishedDestinations(t, database, closed.id); !slices.Contains(destinations, routeTopic) || !slices.Contains(destinations, followerTopic) {
					t.Fatalf("the close of ask %s before the rewrite was published to %v, want the route %s and the follower %s among them",
						closed.payload.ID, destinations, routeTopic, followerTopic)
				}
			}
			for _, rewrite := range rewrites {
				if destinations := publishedDestinations(t, database, rewrite.id); !slices.Equal(destinations, issueTopics) {
					t.Fatalf("the quiet rewrite of ask %s was published to %v, want %v and nothing else: the issue's own topic "+
						"once in each of its two subjects, and no session's", rewrite.payload.ID, destinations, issueTopics)
				}
			}
		})
	}
}

// awaitRoomSyncMember waits until processID appears in pg_stat_activity under
// docs.ListenerApplicationPrefix on database, matching docs' roomQueryMembersStatement.
func awaitRoomSyncMember(t *testing.T, database *store.Store, processID string) {
	t.Helper()
	want := docs.ListenerApplicationPrefix + processID
	testwait.Until(t, fmt.Sprintf("room-sync member %s to appear in pg_stat_activity", processID), func() ([]string, bool) {
		rows, err := database.Pool.Query(context.Background(), `
			select application_name from pg_stat_activity
			where datname = current_database() and application_name like $1
			order by application_name
		`, docs.ListenerApplicationPrefix+"%")
		if err != nil {
			t.Fatalf("read room-sync members: %v", err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan room-sync member: %v", err)
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read room-sync members: %v", err)
		}
		return names, slices.Contains(names, want)
	})
}

// runDocumentRoomSyncWithFlushSpy is runDocumentRoomSync with an extra listener on
// dispatch_doc_query (the same pglisten.Hub as room sync) that appends every flush query the
// process receives once armed to the returned stream, so a test can observe positively that
// another process asked this member for a flush during the operation under test.
func runDocumentRoomSyncWithFlushSpy(t *testing.T, database *store.Store, documentService *docs.Service) (flushes *testwait.Stream[string], arm func()) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "dispatch test", Dial: documentListenerDial(database, documentService)}
	run := documentService.RegisterRoomSync(hub)
	flushes = &testwait.Stream[string]{}
	var armed atomic.Bool
	hub.Handle("dispatch_doc_query", func(payload string) {
		if !armed.Load() {
			return
		}
		var query struct {
			Sender string `json:"s"`
			Room   string `json:"room"`
			Kind   string `json:"kind"`
		}
		if json.Unmarshal([]byte(payload), &query) == nil && query.Kind == "flush" && query.Sender != documentService.ProcessID() {
			flushes.Add(query.Room)
		}
	})
	connected := make(chan struct{}, 1)
	hub.OnConnected(func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		run(ctx)
	}()
	go func() {
		defer running.Done()
		hub.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		running.Wait()
	})
	testwait.Receive(t, "the document service's listener hub to listen", connected)
	return flushes, func() { armed.Store(true) }
}

// Restoring a document with a withdrawn block ask on a two-process, two-build fleet must not ask
// the other room-sync member for a flush while holding the document's advisory lock, on an open
// issue or a closed one: the restore joins the document's live write before taking the room lock,
// so the second member receives the restore's flush query, no ERROR line names a skipped flush,
// and the restored block shows the ask's state as it now stands.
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
			// While two builds serve, WriteDocumentAskStates writes the ask blocks' attributes
			// into the document tree and therefore joins the live write and asks the other
			// room-sync member for a flush.
			registerTwoBuilds(t, database)
			runDocumentRoomSync(t, database, documentService)
			// The second envoy-dispatch process: its own pool and room sync, so it is a room-sync
			// member of this database and every flush is asked of it.
			second := storetest.SecondProcess(t, database)
			other := docs.New(docs.Deps{Store: second, Identity: headerIdentity(second), Settle: time.Hour})
			testcleanup.Add(t, func() { _ = other.Shutdown(context.Background()) })
			otherFlushes, recordFlushes := runDocumentRoomSyncWithFlushSpy(t, second, other)
			// Require both processes to be visible as room-sync members in pg_stat_activity before
			// the restore runs, so askMembers finds the second process and asks it for a flush.
			awaitRoomSyncMember(t, database, documentService.ProcessID())
			awaitRoomSyncMember(t, database, other.ProcessID())

			issue := createInteractionIssue(t, handler, "FLSH", "Restore with a second room-sync member", "The spec.\n").Key
			design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
				askBlockText("restore_q", "Which store keeps the restored records?"))).Artifact
			awaitSettled(t, database, design.ID)
			askID := requireBlockAsk(t, handler, issue, design.ID, "restore_q")
			removedDocument(t, handler, design.ID)
			if test.closed {
				closeArtifactIssue(t, handler, issue)
			}
			// Arm the flush spy right before the restore so earlier flushes from upload,
			// settlement or close cannot satisfy the check.
			recordFlushes()

			restoredDocument(t, handler, design.ID)
			if logged := logs.String(); strings.Contains(logged, "flush was asked for while holding") || strings.Contains(logged, skippedFlushLog) {
				t.Fatalf("the restore asked for a room flush while holding the document's advisory lock:\n%s", logged)
			}
			testwait.Next(t, "the second process to receive the restore's flush query for design.md", otherFlushes, func(room string) bool {
				return room == design.ID
			})
			if test.closed {
				requireAskReads(t, handler, askID, "the block ask on the closed issue after the restore", "resolved", model.AskResolutionWithdrawn)
				requireLiveTree(t, documentService, design.ID, `#restore_q urgency="med" multiple="false" state="resolved"`)
				return
			}
			requireAskReads(t, handler, askID, "the block ask on the open issue after the restore", "open", "")
			requireLiveTree(t, documentService, design.ID, `#restore_q urgency="med" multiple="false" state="open"`)
		})
	}
}

func TestDocumentMarkRepairsAForeignHiddenAskAtomically(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun, specRoots: "PRIV-1"})
	createTestProject(t, handler, "PUB", "PRIV")
	visibleIssue := issueIn(t, handler, "PUB", "The visible document")
	hiddenIssue := issueIn(t, handler, "PRIV", "The hidden linked ask")
	if hiddenIssue != "PRIV-1" {
		t.Fatalf("the first PRIV issue is %s, want PRIV-1, the spec root the server names", hiddenIssue)
	}
	closedIssue := issueIn(t, handler, "PRIV", "The closed foreign owner")
	fault := formFaults[0]
	brokenResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "PRIV", "parent": hiddenIssue, "title": "The covered broken document",
		"spec": fault.document(fault.broken), "force": true,
	}, "alice")
	if brokenResponse.Code != http.StatusCreated {
		t.Fatalf("create the covered broken document: %d %s", brokenResponse.Code, brokenResponse.Body.String())
	}
	broken := decodeBody[formIssue](t, brokenResponse)
	foreignIssue := issueIn(t, handler, "PUB", "The visible linked ask")
	documents := deps.Docs.(*docs.Service)
	registerTwoBuilds(t, database)
	document := uploadDocument(t, handler, "/api/v1/issues/"+visibleIssue, "linked.md", documentOf("Linked",
		askBlockText("closed_hidden_q", "Which store keeps the closed records?"))).Artifact
	settleRepairDocuments(t, database, documents, visibleIssue, document.ID)
	indexed := requireBlockAsk(t, handler, visibleIssue, document.ID, "closed_hidden_q")
	// Remove the temporary ask and its synthetic event together: under row security
	// openedEventIDsStatement joins asks by primary key, so an orphaned ask.opened fails event reads.
	if _, err := database.Pool.Exec(t.Context(), `delete from asks where id = $1`, indexed); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from events where issue_key = $1 and payload->>'id' = $2`, visibleIssue, indexed); err != nil {
		t.Fatal(err)
	}
	closedBlock := idOf(t, "the imported hidden block ask", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closedIssue+"/asks",
		map[string]any{"question": "Which store keeps the closed records?"}, "alice"))
	if _, err := database.Pool.Exec(t.Context(), `update asks set block_artifact_id = $1, block_id = 'closed_hidden_q' where id = $2`, document.ID, closedBlock); err != nil {
		t.Fatalf("link the foreign block ask to the document: %v", err)
	}
	privateDocument := uploadDocument(t, handler, "/api/v1/issues/"+hiddenIssue, "foreign-approval.md", "# Private approval\n\nThe retained text.\n").Artifact
	approval := requireAskReads(t, handler, requestApproval(t, handler, privateDocument.ID).ID, "the imported approval before its covered documents change", "open", "")
	approval.Approval.Documents = []model.AskApprovalDocument{
		{ArtifactID: document.ID, Name: document.Name, Version: 1, RequestedVersion: 1},
		{ArtifactID: broken.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1},
	}
	approvalJSON, err := json.Marshal(approval.Approval)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update asks set issue_key = $1, approval = $2::jsonb where id = $3`,
		hiddenIssue, approvalJSON, approval.ID); err != nil {
		t.Fatalf("seed the imported foreign approval's covered document: %v", err)
	}
	askID := idOf(t, "the foreign ask", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+hiddenIssue+"/asks",
		map[string]any{"question": "The private linked question."}, "alice"))
	visibleAskID := idOf(t, "the visible foreign ask", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+foreignIssue+"/asks",
		map[string]any{"question": "The public linked question."}, "alice"))
	for blockID, id := range map[string]string{"foreign-question": askID, "visible-foreign-question": visibleAskID} {
		if _, err := database.Pool.Exec(t.Context(), `update asks set block_artifact_id = $1, block_id = $2 where id = $3`, document.ID, blockID, id); err != nil {
			t.Fatalf("seed a foreign document link admitted by the schema: %v", err)
		}
	}
	visibleAskHistory := func(what string, wantResolved, wantOpened int) {
		t.Helper()
		for issue, want := range map[string][2]int{visibleIssue: {wantResolved, wantOpened}, foreignIssue: {0, 1}} {
			var resolved, opened int
			if err := database.Pool.QueryRow(t.Context(), `
				select count(*) filter (where type = 'ask.resolved'), count(*) filter (where type = 'ask.opened')
				from events where issue_key = $1 and payload->>'id' = $2`, issue, visibleAskID).Scan(&resolved, &opened); err != nil {
				t.Fatal(err)
			}
			if resolved != want[0] || opened != want[1] {
				t.Fatalf("%s: the visible foreign ask's events on %s resolved=%d opened=%d, want %d and %d as main appends them",
					what, issue, resolved, opened, want[0], want[1])
			}
		}
	}
	makeRLSPrivate(t, database, deps.Events, "PRIV")
	// The server holds settlement debounce past the run to keep the malformed document unsettled,
	// so only in-flight work and transactions can drain here; doc_settlements_pending stays populated.
	awaitQuietDatabase(t, database, false)
	before := documentMutationState(t, database, document.ID)
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_document_mark() returns trigger language plpgsql as $$
		begin raise exception 'the mark cannot commit'; end $$;
		create trigger refuse_document_mark before insert or update on artifact_deletions
			for each row execute function refuse_document_mark()`); err != nil {
		t.Fatal(err)
	}
	refused := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "bob")
	if refused.Code != http.StatusInternalServerError {
		t.Fatalf("failed mark = %d %s, want 500", refused.Code, refused.Body.String())
	}
	if after := documentMutationState(t, database, document.ID); after != before {
		t.Fatalf("failed mark committed a partial hidden repair: before=%s after=%s", before, after)
	}
	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_document_mark on artifact_deletions; drop function refuse_document_mark()`); err != nil {
		t.Fatal(err)
	}
	deleted := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "bob")
	if deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
		t.Fatalf("visible delete = %d %s, want empty 204", deleted.Code, deleted.Body.String())
	}
	ask := requireAskReads(t, handler, askID, "foreign hidden ask after delete", "resolved", model.AskResolutionDocumentDeleted)
	if ask.Resolution.Actor.ID != "bob" {
		t.Fatalf("foreign repair actor = %+v, want bob", ask.Resolution.Actor)
	}
	requireDeletedBy(t, database, document.ID, "user", "bob")
	requireAskReads(t, handler, visibleAskID, "visible foreign ask after delete", "resolved", model.AskResolutionDocumentDeleted)
	visibleAskHistory("after the delete", 1, 0)
	requireAskReads(t, handler, closedBlock, "the hidden block ask before its owner closes", "resolved", model.AskResolutionDocumentDeleted)
	requireAskReads(t, handler, approval.ID, "the hidden approval before its form is judged", "resolved", model.AskResolutionDocumentDeleted)
	for _, version := range []string{"v1", "v2"} {
		visibleLog := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues/"+visibleIssue+"/events", nil, "bob")
		if visibleLog.Code != http.StatusOK || strings.Contains(visibleLog.Body.String(), askID) ||
			strings.Contains(visibleLog.Body.String(), closedBlock) || strings.Contains(visibleLog.Body.String(), approval.ID) ||
			strings.Contains(visibleLog.Body.String(), "The private linked question.") {
			t.Fatalf("visible document log disclosed the hidden repair: %d %s", visibleLog.Code, visibleLog.Body.String())
		}
		if !strings.Contains(visibleLog.Body.String(), visibleAskID) {
			t.Fatalf("visible document log lacks the visible foreign ask's resolution: %s", visibleLog.Body.String())
		}
	}
	closeArtifactIssue(t, handler, closedIssue)
	seq := lastIssueSeq(t, database, hiddenIssue)
	restored := dispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/restores", nil, "bob")
	if restored.Code != http.StatusOK || strings.Contains(restored.Body.String(), askID) ||
		strings.Contains(restored.Body.String(), closedBlock) || strings.Contains(restored.Body.String(), approval.ID) ||
		strings.Contains(restored.Body.String(), "The private linked question.") {
		t.Fatalf("restore disclosed the hidden repair or failed: %d %s", restored.Code, restored.Body.String())
	}
	requireAskReads(t, handler, askID, "foreign hidden ask after restore", "open", "")
	requireAskReads(t, handler, visibleAskID, "visible foreign ask after restore", "open", "")
	visibleAskHistory("after the restore", 1, 1)
	closed := requireAskReads(t, handler, closedBlock, "the restored hidden block on its closed owner", "resolved", model.AskResolutionWithdrawn)
	if closed.Resolution.Reason != WithdrawnReason(closedIssue) {
		t.Fatalf("hidden closed owner's reason = %q, want %q", closed.Resolution.Reason, WithdrawnReason(closedIssue))
	}
	requireLiveTree(t, documents, document.ID, `#closed_hidden_q urgency="med" multiple="false" state="resolved"`)
	requireNewestResolvedThreadLoginsEmpty(t, database, closedBlock, "the hidden closed owner's restore")
	requireLeftResolved(t, handler, database, hiddenIssue, seq, approval.ID, strings.Join(fault.lines(1), "\n"), model.Actor{Kind: "user", ID: "bob"})
	var resolved, opened int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where type = 'ask.resolved'), count(*) filter (where type = 'ask.opened')
		from events where issue_key = $1 and payload->>'id' = $2`, hiddenIssue, askID).Scan(&resolved, &opened); err != nil || resolved != 1 || opened != 2 {
		t.Fatalf("foreign ask history resolved=%d opened=%d, %v; want one resolution and initial+restored openings", resolved, opened, err)
	}
	deleted = dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "bob")
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("second visible delete = %d %s, want 204", deleted.Code, deleted.Body.String())
	}
	setIssueStatus(t, handler, closedIssue, "backlog")
	requireAskReads(t, handler, closedBlock, "the hidden block after its owner reopens while the document is deleted", "resolved", model.AskResolutionDocumentDeleted)
	restored = dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/restores", nil, "bob")
	if restored.Code != http.StatusOK || strings.Contains(restored.Body.String(), closedBlock) || strings.Contains(restored.Body.String(), approval.ID) ||
		strings.Contains(restored.Body.String(), askID) || strings.Contains(restored.Body.String(), "The private linked question.") {
		t.Fatalf("second restore disclosed the hidden repair or failed: %d %s", restored.Code, restored.Body.String())
	}
	requireAskReads(t, handler, closedBlock, "the restored hidden block after its owner reopens", "open", "")
	requireLiveTree(t, documents, document.ID, `#closed_hidden_q urgency="med" multiple="false" state="open"`)
	requireAskReads(t, handler, approval.ID, "the invalid hidden approval after another restore", "resolved", specFormRestoreResolution)
	visibleAskHistory("after the second restore", 2, 2)
}

func TestHiddenDocumentAskRepairKeepsSessionSight(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ person, closedOwner bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("person_%t/closed_owner_%t", row.person, row.closedOwner), func(t *testing.T) {
			t.Parallel()
			w := newActsWorld(t, true)
			document := uploadDocument(t, w.handler, "/api/v1/issues/"+w.issue[rlsOpen], "linked.md", "# Linked\n").Artifact
			askID := idOf(t, "the hidden linked ask", w.asOK(t, rlsOwner, http.MethodPost,
				"/api/v1/issues/"+w.issue[rlsHush]+"/asks", map[string]any{"question": "The hidden question."}, http.StatusCreated))
			if _, err := w.database.Pool.Exec(t.Context(), `update asks set block_artifact_id = $1, block_id = 'foreign' where id = $2`, document.ID, askID); err != nil {
				t.Fatal(err)
			}
			w.act(t, actsPublic, rlsOpen)
			actsFill(t, w.database)
			viewer := personViewer(t, w.database, rlsMember)
			viewerJSON := access.VisibilityArgument(viewer)
			requireSight := func(what string) {
				t.Helper()
				if pairs := w.pairs(t, actsPublic); pairs != rlsOpen {
					t.Errorf("%s: the document writer reached %q, want only %s", what, pairs, rlsOpen)
				}
				var reachedHidden bool
				if err := w.database.Pool.QueryRow(t.Context(), `select exists (select 1 from session_reached_projects
					where session_id = $1 and project_key = $2)`, actsPublic, rlsHush).Scan(&reachedHidden); err != nil || reachedHidden {
					t.Errorf("%s: the document writer reached the hidden project = %t, %v; want false", what, reachedHidden, err)
				}
				for _, version := range []string{"v1", "v2"} {
					w.requireAgents(t, version, what, []string{actsPublic}, nil)
				}
				w.requireKnown(t, what, []string{actsPublic}, nil)
				for _, rule := range []string{access.SessionClause("$2", "$1"), access.SessionContentClause("$2", "$1")} {
					var sees bool
					if err := w.database.Pool.QueryRow(t.Context(), `select `+rule, string(viewerJSON), actsPublic).Scan(&sees); err != nil || !sees {
						t.Errorf("%s: the public coworker sees the document writer = %t, %v; want true", what, sees, err)
					}
				}
			}
			call := func(method, path string) *httptest.ResponseRecorder {
				t.Helper()
				if !row.person {
					token := w.token("the-document-writers-token", actsPublic, rlsMember, rlsOpen)
					return w.serve(t, w.caller.presenting(t, method, path, token, nil))
				}
				actor := model.Actor{Kind: "user", ID: rlsMember, Proven: true,
					Credential: &model.Credential{Session: actsPublic, Scopes: []string{model.ScopePerson}}}
				ctx := store.WithViewer(t.Context(), viewer)
				ctx = context.WithValue(ctx, resolvedCallerKey{}, resolvedCaller{actor: actor})
				request := httptest.NewRequest(method, path, nil).WithContext(ctx)
				response := httptest.NewRecorder()
				w.handler.ServeHTTP(response, request)
				return response
			}
			refill := func() {
				t.Helper()
				if _, err := w.database.Pool.Exec(t.Context(), `delete from session_projects_filled`); err != nil {
					t.Fatal(err)
				}
				actsFill(t, w.database)
			}
			requireWriter := func(what string, writer model.Actor) {
				t.Helper()
				if row.person {
					if writer.Kind != "user" || writer.ID != rlsMember || writer.Act == nil || writer.Act.Session != actsPublic || !writer.Act.SessionProven {
						t.Errorf("%s lost the proven person's act: %+v", what, writer)
					}
				} else if writer.Kind != "session" || writer.ID != actsPublic || !writer.Proven {
					t.Errorf("%s lost the proven session: %+v", what, writer)
				}
			}
			restoreEvent := "ask.opened"
			if row.closedOwner {
				restoreEvent = "ask.resolved"
			}
			requireSight("before the mark")
			for _, step := range []struct {
				method, path, event string
				status              int
			}{
				{http.MethodDelete, "/api/v1/artifacts/" + document.ID, "ask.resolved", http.StatusNoContent},
				{http.MethodPost, "/api/v2/artifacts/" + document.ID + "/restores", restoreEvent, http.StatusOK},
			} {
				if step.method == http.MethodPost && row.closedOwner {
					closeArtifactIssue(t, w.handler, w.issue[rlsHush])
				}
				answer := call(step.method, step.path)
				if answer.Code != step.status {
					t.Fatalf("%s = %d %s, want %d", step.method, answer.Code, answer.Body.String(), step.status)
				}
				actor := latestAskEventActor(t, w.database, askID, step.event)
				if !actor.SameAs(docs.SettlementActor) || actor.Act != nil {
					t.Errorf("%s: hidden bookkeeping actor = %+v, want the non-session settlement actor", step.method, actor)
				}
				var raw []byte
				if err := w.database.Pool.QueryRow(t.Context(), `select history.who from graph_tuples history
					join events e on e.id = history.source_event
					where history.from_kind = 'ask' and history.from_id = $1 and history.kind = 'answer_state'
						and e.type = $2 order by e.id desc, history.seq desc limit 1`, askID, step.event).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var recorded model.Actor
				if err := json.Unmarshal(raw, &recorded); err != nil {
					t.Fatal(err)
				}
				requireWriter(step.method+" history", recorded)
				if step.method == http.MethodDelete {
					ask := requireAskReads(t, w.handler, askID, "the real writer of the hidden resolution", "resolved", model.AskResolutionDocumentDeleted)
					requireWriter("resolution", ask.Resolution.Actor)
				} else if row.closedOwner {
					ask := requireAskReads(t, w.handler, askID, "the hidden ask restored on its closed owner", "resolved", model.AskResolutionWithdrawn)
					requireWriter("restore resolution", ask.Resolution.Actor)
					if ask.Resolution.Reason != WithdrawnReason(w.issue[rlsHush]) {
						t.Errorf("the hidden ask's restored resolution = %q, want %q", ask.Resolution.Reason, WithdrawnReason(w.issue[rlsHush]))
					}
					if count := askEventCount(t, w.database, askID, "ask.resolved"); count != 2 {
						t.Errorf("the hidden ask has %d resolutions, want the delete and closed-owner restore", count)
					}
					if count := askEventCount(t, w.database, askID, "ask.opened"); count != 1 {
						t.Errorf("the hidden ask has %d openings, want only its creation", count)
					}
					var quiet bool
					if err := w.database.Pool.QueryRow(t.Context(), `select coalesce((payload->>'quiet')::boolean, false) from events
						where type = 'ask.resolved' and payload->>'id' = $1 order by id desc limit 1`, askID).Scan(&quiet); err != nil || !quiet {
						t.Errorf("the hidden ask's closed-owner restore is quiet=%t, %v; want true", quiet, err)
					}
					requireNewestResolvedThreadLoginsEmpty(t, w.database, askID, "the hidden ask's closed-owner restore")
				} else {
					requireAskReads(t, w.handler, askID, "the hidden ask after restore", "open", "")
				}
				requireSight("after " + step.method)
				refill()
				requireSight("after " + step.method + " and the backfill")
			}
		})
	}
}

func TestDocumentMarkLocksEveryDependentOwnerBeforeTheRoom(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ documentFirst, restoring bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("document_first_%t_restore_%t", row.documentFirst, row.restoring), func(t *testing.T) {
			t.Parallel()
			handler, database, deps, document, hiddenIssue, askID := hiddenDocumentDependency(t, row.documentFirst)
			method, path, status := http.MethodDelete, "/api/v1/artifacts/"+document.ID, http.StatusNoContent
			if row.restoring {
				removedDocument(t, handler, document.ID)
				method, path, status = http.MethodPost, path+"/restores", http.StatusOK
			}
			call, pid := oneConnectionHandler(t, deps)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(hiddenIssue)); err != nil {
				t.Fatal(err)
			}
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				finished <- dispatchRequest(t, call, method, path, nil, "bob")
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, finished); early {
				t.Fatalf("delete did not wait for the hidden owner: %d %s", answer.Code, answer.Body.String())
			}
			var room, laterOwner bool
			if err := holder.QueryRow(t.Context(), `
				select exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory'
					and database = (select oid from pg_database where datname = current_database())
					and classid = case when hashtext($2) < 0 then 4294967295::oid else 0::oid end
					and objid = hashtext($2)::oid and objsubid = 1 and granted),
					exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory'
					and database = (select oid from pg_database where datname = current_database())
					and classid = $3::oid and objid = hashtext($4)::oid and objsubid = 2 and granted)
			`, pid, document.ID, store.OwnerLockNamespace, store.IssueOwner(*document.IssueKey).LockKey()).Scan(&room, &laterOwner); err != nil {
				t.Fatal(err)
			}
			if room || (!row.documentFirst && laterOwner) {
				t.Errorf("waiting for the hidden owner holds room=%t document owner=%t; want no room or later-order owner", room, laterOwner)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			answer := testwait.Receive(t, "the delete after the hidden owner is released", finished)
			if answer.Code != status {
				t.Fatalf("%s = %d %s, want %d", method, answer.Code, answer.Body.String(), status)
			}
			if row.restoring {
				requireAskReads(t, handler, askID, "the restored hidden dependent", "open", "")
			} else {
				requireAskReads(t, handler, askID, "the hidden dependent", "resolved", model.AskResolutionDocumentDeleted)
			}
		})
	}
}

func hiddenDocumentDependency(t *testing.T, documentFirst bool) (http.Handler, *store.Store, Deps, model.Artifact, string, string) {
	t.Helper()
	settles := clocktest.New(time.Now())
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: settles})
	createTestProject(t, handler, "LEFT", "RIGHT")
	left, right := issueIn(t, handler, "LEFT", "Left"), issueIn(t, handler, "RIGHT", "Right")
	var leftFirst bool
	if err := database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2)`,
		store.IssueOwner(left).LockKey(), store.IssueOwner(right).LockKey()).Scan(&leftFirst); err != nil {
		t.Fatal(err)
	}
	visible, hidden, private := left, right, "RIGHT"
	if leftFirst != documentFirst {
		visible, hidden, private = right, left, "LEFT"
	}
	document := uploadDocument(t, handler, "/api/v1/issues/"+visible, "linked.md", "# Linked\n").Artifact
	settleArmed(t, "the documents before importing the foreign ask link", settles)
	askID := idOf(t, "the hidden dependent", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+hidden+"/asks",
		map[string]any{"question": "The hidden linked question."}, "alice"))
	if _, err := database.Pool.Exec(t.Context(), `update asks set block_artifact_id = $1, block_id = 'foreign' where id = $2`, document.ID, askID); err != nil {
		t.Fatal(err)
	}
	makeRLSPrivate(t, database, deps.Events, private)
	awaitQuietDatabase(t, database, true)
	return handler, database, deps, document, hidden, askID
}

func TestDocumentMarkReadsHiddenDependentsAfterTheirOwnerLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ moved, restoring bool }{{false, false}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("unlinked_%t_restore_%t", row.moved, row.restoring), func(t *testing.T) {
			t.Parallel()
			handler, database, deps, document, hiddenIssue, askID := hiddenDocumentDependency(t, false)
			method, path, status := http.MethodDelete, "/api/v1/artifacts/"+document.ID, http.StatusNoContent
			if row.restoring {
				removedDocument(t, handler, document.ID)
				method, path, status = http.MethodPost, path+"/restores", http.StatusOK
			}
			call, pid := oneConnectionHandler(t, deps)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(hiddenIssue)); err != nil {
				t.Fatal(err)
			}
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				finished <- dispatchRequest(t, call, method, path, nil, "bob")
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, finished); early {
				t.Fatalf("delete did not wait for the hidden owner: %d %s", answer.Code, answer.Body.String())
			}
			requireDocumentOwnerWait(t, holder, pid, store.IssueOwner(hiddenIssue))
			if row.moved {
				if _, err := holder.Exec(t.Context(), `update asks set block_artifact_id = null, block_id = null where id = $1`, askID); err != nil {
					t.Fatal(err)
				}
			} else {
				ctx, ledger := deps.Docs.Join(t.Context(), holder)
				defer ledger.Discard()
				var held graphstore.Uncaused
				ask, err := scanAskRow(holder.QueryRow(t.Context(), `select `+askRowColumns+` `+askRowFrom+` where a.id = $1`, askID))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := docs.WriteAskResolution(ctx, holder, ask, model.AskResolutionWithdrawn, WithdrawnReason(hiddenIssue), model.Actor{Kind: "user", ID: "alice"}, &held); err != nil {
					t.Fatal(err)
				}
				if err := ledger.Queue(func(batch *store.WriteBatch) error {
					graphstore.QueueCaused(batch, held, graphstore.NoEvent)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := ledger.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if row.moved {
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			answer := testwait.Receive(t, "the mark after the concurrent dependency change", finished)
			if answer.Code != status {
				t.Fatalf("%s = %d %s, want %d", method, answer.Code, answer.Body.String(), status)
			}
			if row.moved {
				if row.restoring {
					requireAskReads(t, handler, askID, "the unlinked hidden ask during restore", "resolved", model.AskResolutionDocumentDeleted)
					if events := askEventIDs(t, database, hiddenIssue, "", "ask.opened", ""); len(events) != 1 {
						t.Errorf("restore reopened a no-longer-linked ask: %v", events)
					}
				} else {
					requireAskReads(t, handler, askID, "the unlinked hidden ask", "open", "")
					if events := askEventIDs(t, database, hiddenIssue, "", "ask.resolved", model.AskResolutionDocumentDeleted); len(events) != 0 {
						t.Errorf("delete repaired a no-longer-linked ask: %v", events)
					}
				}
			} else {
				requireAskReads(t, handler, askID, "the already withdrawn hidden ask", "resolved", model.AskResolutionDocumentDeleted)
				var quiet bool
				if err := database.Pool.QueryRow(t.Context(), `select coalesce((payload->>'quiet')::boolean, false) from events
					where type = 'ask.resolved' and payload->>'id' = $1 order by id desc limit 1`, askID).Scan(&quiet); err != nil || !quiet {
					t.Errorf("the already withdrawn hidden ask's rewrite is quiet=%t, %v; want true", quiet, err)
				}
				requireNewestResolvedThreadLoginsEmpty(t, database, askID, "the already withdrawn hidden ask")
			}
		})
	}
}

func TestDocumentMarkReleasesStaleDependencyLocks(t *testing.T) {
	t.Parallel()
	handler, database, deps, document, hiddenIssue, askID := hiddenDocumentDependency(t, true)
	owner, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), owner, store.IssueOwner(hiddenIssue)); err != nil {
		t.Fatal(err)
	}
	room, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer room.Rollback(t.Context())
	if err := docs.LockDocumentRoom(t.Context(), room, document.ID); err != nil {
		t.Fatal(err)
	}
	call, pid := oneConnectionHandler(t, deps)
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		finished <- dispatchRequest(t, call, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "bob")
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, owner, pid, finished); early {
		t.Fatalf("delete did not wait for the original dependency: %d %s", answer.Code, answer.Body.String())
	}
	if _, err := owner.Exec(t.Context(), `update asks set block_artifact_id = null, block_id = null where id = $1`, askID); err != nil {
		t.Fatal(err)
	}
	if err := owner.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if answer, early := storetest.WaitForQueuedBehind(t, room, pid, finished); early {
		t.Fatalf("delete did not wait for the document room: %d %s", answer.Code, answer.Body.String())
	}
	var stale bool
	if err := room.QueryRow(t.Context(), `select exists (select 1 from pg_locks
		where pid = $1 and locktype = 'advisory' and granted
			and database = (select oid from pg_database where datname = current_database())
			and classid = $2::oid and objid = hashtext($3)::oid and objsubid = 2)`,
		pid, store.OwnerLockNamespace, store.IssueOwner(hiddenIssue).LockKey()).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if stale {
		t.Error("the retried mark retained an owner lock from its stale dependency set")
	}
	if err := room.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the mark with its revalidated dependency set", finished)
	if answer.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s, want 204", answer.Code, answer.Body.String())
	}
	requireAskReads(t, handler, askID, "the unlinked dependent after the retry", "open", "")
}

func requireDocumentOwnerWait(t *testing.T, observer pgx.Tx, pid uint32, owner store.Owner) {
	t.Helper()
	var waiting bool
	if err := observer.QueryRow(t.Context(), `select exists (select 1 from pg_locks
		where pid = $1 and locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())
			and classid = $2::oid and objid = hashtext($3)::oid and objsubid = 2)`,
		pid, store.OwnerLockNamespace, owner.LockKey()).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if !waiting {
		t.Fatalf("backend %d has no ungranted lock on %s before the competing write commits", pid, owner.LockKey())
	}
	t.Logf("backend %d: pg_locks granted=false on %s", pid, owner.LockKey())
}

func TestCrossLinkedHiddenDocumentDeletesTakeOneOwnerOrder(t *testing.T) {
	// Not parallel: it captures the default error log for deadlock/lock-timeout control evidence.
	for _, first := range []int{0, 1} {
		t.Run(fmt.Sprintf("first_%d", first), func(t *testing.T) {
			logs := &storetest.LockedLog{}
			logtest.SetDefault(t, slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			settles := clocktest.New(time.Now())
			handler, database, deps := newTestServer(t, testServerOptions{documentClock: settles})
			seedPeople(t, database, "bob", "carol")
			projects, people := []string{"LEFT", "RIGHT"}, []string{"bob", "carol"}
			createTestProject(t, handler, projects...)
			issues := []string{issueIn(t, handler, projects[0], "Left"), issueIn(t, handler, projects[1], "Right")}
			documents := []model.Artifact{
				uploadDocument(t, handler, "/api/v1/issues/"+issues[0], "linked.md", "# Left\n").Artifact,
				uploadDocument(t, handler, "/api/v1/issues/"+issues[1], "linked.md", "# Right\n").Artifact,
			}
			settleArmed(t, "the documents before importing the cross-linked asks", settles)
			asks := make([]string, 2)
			for index := range projects {
				asks[index] = idOf(t, "the cross-linked ask", dispatchRequest(t, handler, http.MethodPost,
					"/api/v1/issues/"+issues[index]+"/asks", map[string]any{"question": "The opposite document's hidden ask."}, "alice"))
				if _, err := database.Pool.Exec(t.Context(), `update asks set block_artifact_id = $1, block_id = 'foreign' where id = $2`,
					documents[1-index].ID, asks[index]); err != nil {
					t.Fatal(err)
				}
				if err := access.WriteWithBucket(t.Context(), database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
					by := model.Actor{Kind: "user", ID: "alice"}
					if _, _, err := access.SetOwner(t.Context(), tx, bucket, deps.Events, projects[index], people[index], by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, bucket, deps.Events, projects[index], model.ProjectPrivate, by)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			awaitQuietDatabase(t, database, true)
			calls := make([]http.Handler, 2)
			pids := make([]uint32, 2)
			for index := range calls {
				calls[index], pids[index] = oneConnectionHandler(t, deps)
			}
			gate, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), gate, store.IssueOwner(issues[first])); err != nil {
				t.Fatal(err)
			}
			finished := []chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
			launch := func(index int) {
				go func() {
					finished[index] <- dispatchRequest(t, calls[index], http.MethodDelete,
						"/api/v1/artifacts/"+documents[index].ID, nil, people[index])
				}()
			}
			launch(first)
			if answer, early := storetest.WaitForQueuedBehind(t, gate, pids[first], finished[first]); early {
				t.Fatalf("first delete answered before the owner gate: %d %s", answer.Code, answer.Body.String())
			}
			requireDocumentOwnerWait(t, gate, pids[first], store.IssueOwner(issues[first]))
			launch(1 - first)
			if answer, early := storetest.WaitForQueuedBehind(t, gate, pids[1-first], finished[1-first]); early {
				t.Fatalf("second delete answered before the owner gate: %d %s\n%s", answer.Code, answer.Body.String(), logs.String())
			}
			var common string
			var distinct bool
			if err := gate.QueryRow(t.Context(), `select case when hashtext($1) < hashtext($2) then $1 else $2 end,
				hashtext($1) <> hashtext($2)`, store.IssueOwner(issues[0]).LockKey(), store.IssueOwner(issues[1]).LockKey()).Scan(&common, &distinct); err != nil {
				t.Fatal(err)
			}
			if !distinct {
				t.Fatal("the cross-linked fixture's owner keys collide")
			}
			var waitingCommon, oppositeHeld, secondWaiting bool
			if err := gate.QueryRow(t.Context(), `select
				exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory' and not granted
					and database = (select oid from pg_database where datname = current_database())
					and classid = $2::oid and objid = hashtext($3)::oid and objsubid = 2),
				exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory' and granted
					and database = (select oid from pg_database where datname = current_database())
					and classid = $2::oid and objid = hashtext($4)::oid and objsubid = 2),
				exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory' and not granted
					and database = (select oid from pg_database where datname = current_database())
					and classid = $2::oid and objsubid = 2)`,
				pids[1-first], store.OwnerLockNamespace, common, store.IssueOwner(issues[1-first]).LockKey()).Scan(&waitingCommon, &oppositeHeld, &secondWaiting); err != nil {
				t.Fatal(err)
			}
			if !secondWaiting {
				t.Fatal("the second delete has no ungranted owner lock before the gate release")
			}
			t.Logf("before gate release: second delete common-first=%s granted=false:%t; opposite-document-owner=%s granted=true:%t",
				common, waitingCommon, issues[1-first], oppositeHeld)
			for _, pid := range pids {
				var locks []string
				if err := gate.QueryRow(t.Context(), `select array(select format('%s granted=%s', objid, granted)
					from pg_locks where pid = $1 and locktype = 'advisory'
						and database = (select oid from pg_database where datname = current_database())
						and classid = $2::oid and objsubid = 2 order by objid, granted)`,
					pid, store.OwnerLockNamespace).Scan(&locks); err != nil {
					t.Fatal(err)
				}
				t.Logf("before gate release: backend %d owner locks %v", pid, locks)
			}
			if err := gate.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			completed := true
			for index := range finished {
				answer := testwait.Receive(t, "the cross-linked delete after its owner gate", finished[index])
				if answer.Code != http.StatusNoContent || answer.Body.Len() != 0 {
					completed = false
					t.Errorf("delete %d in launch order %d,%d = %d %s, want empty 204\n%s", index, first, 1-first,
						answer.Code, answer.Body.String(), logs.String())
				}
			}
			if !waitingCommon || oppositeHeld {
				t.Errorf("before gate release the second delete waited on the common first owner=%t and held its opposite document owner=%t; want true and false",
					waitingCommon, oppositeHeld)
			}
			if !completed {
				return
			}
			for index, askID := range asks {
				read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, people[index])
				if read.Code != http.StatusOK {
					t.Fatalf("read the cross-linked ask as its own project owner: %d %s", read.Code, read.Body.String())
				}
				ask := decodeBody[askRead](t, read).Ask
				if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != model.AskResolutionDocumentDeleted || ask.Resolution.Actor.ID != people[1-index] {
					t.Errorf("cross-linked ask %d = %+v, want document_deleted by %s", index, ask, people[1-index])
				}
				if actor := latestAskEventActor(t, database, askID, "ask.resolved"); !actor.SameAs(docs.SettlementActor) {
					t.Errorf("ask %d was not repaired as hidden bookkeeping: %+v", index, actor)
				}
			}
		})
	}
}
