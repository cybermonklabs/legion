// question_reference_create_test.go holds the `#id` edge of a source this transaction creates:
// a route writing a new ask, comment, reply, issue message, approval request or settled ask
// block has only queued that row's insert (INFRA-636), so the document its `#id`s resolve
// against cannot be read back from the row and is handed to the reader instead
// (refs.PendingDocument). Each test writes `#q1` against a settled question block of the issue's
// spec and reads the one edge it must store, or the event that must name the target it moved.
package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueRef is the issue createInteractionIssue answers with.
type issueRef = struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// settledQuestionFixture is an issue whose spec holds one settled question block, `#q1`, which
// is what a `#q1` written anywhere in that issue's scope names (refs.QuestionMap). It answers
// the handler, the store, the issue and the id of the ask settlement made for the block. The
// block is written through the document service rather than seeded, so a settlement running
// beside the test cannot replace the version that declares it.
func settledQuestionFixture(t *testing.T, title string) (http.Handler, *store.Store, issueRef, string) {
	t.Helper()
	handler, database := blockAskHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", title, "Context\n")
	addAskBlock(t, handler, issue.PrimaryArtifactID, "q1", "Which way?")
	return handler, database, issue, blockAskID(t, handler, issue.Key, "q1")
}

// addAskBlock writes one ask block at the end of the document and waits for settlement to index
// it, which is what gives the block its ask.
func addAskBlock(t *testing.T, handler http.Handler, artifactID, blockID, question string) {
	t.Helper()
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + blockID + "}\n" + question + "\n:::\n"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write the ask block %q: status=%d body=%s", blockID, written.Code, written.Body.String())
	}
	awaitIndexedAskBlock(t, handler, artifactID, blockID, question)
}

// questionEdges is how many edges one source stores to the settled question's ask.
func questionEdges(t *testing.T, database *store.Store, fromKind, fromID, askID string) int {
	t.Helper()
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = $1 and from_id = $2 and to_kind = 'ask' and to_id = $3
	`, fromKind, fromID, askID).Scan(&edges); err != nil {
		t.Fatalf("count the `#q1` edges of %s %s: %v", fromKind, fromID, err)
	}
	return edges
}

// A `#q1` in the question of an ask this route creates names the question block of the issue's
// spec, the document the ask belongs to once its queued row is written (refs.ScopeOf), and is
// stored as that ask's edge.
func TestANewAsksQuestionReferenceResolvesAgainstItsIssuesSpec(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "A new ask citing a question")

	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Does #q1 settle this?", "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	if edges := questionEdges(t, database, "ask", ask.ID, question); edges != 1 {
		t.Fatalf("the new ask's `#q1` edges to %s = %d, want 1", question, edges)
	}
}

// The same for a comment this route creates on the issue: its `#q1` resolves against the issue's
// spec, the document ScopeOf answers for a comment that names none itself.
func TestANewCommentsQuestionReferenceResolvesAgainstItsIssuesSpec(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "A new comment citing a question")

	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Answered by #q1.", "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	if edges := questionEdges(t, database, "comment", comment.ID, question); edges != 1 {
		t.Fatalf("the new comment's `#q1` edges to %s = %d, want 1", question, edges)
	}
}

// A reply names no document of its own: its scope is its parent's, which ScopeOf walks the
// thread for, and the reply's queued row cannot answer that walk.
func TestANewReplysQuestionReferenceResolvesAgainstItsThreadsDocument(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "A new reply citing a question")

	root := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The thread root.", "actor": sessionActor(),
	})
	if root.Code != http.StatusCreated {
		t.Fatalf("create the thread root: status=%d body=%s", root.Code, root.Body.String())
	}
	rootComment := decodeBody[struct {
		ID string `json:"id"`
	}](t, root)
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Answered by #q1.", "reply_to": rootComment.ID, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the reply: status=%d body=%s", created.Code, created.Body.String())
	}
	reply := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	if edges := questionEdges(t, database, "comment", reply.ID, question); edges != 1 {
		t.Fatalf("the new reply's `#q1` edges to %s = %d, want 1", question, edges)
	}
}

// An issue message belongs to its issue's spec, and its row's insert is queued with the rest of
// the write (createStoredMessage), so its `#q1` is resolved from what that row will hold.
func TestANewIssueMessagesQuestionReferenceResolvesAgainstItsIssuesSpec(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "A new message citing a question")

	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "Answered by #q1."}, "alice")
	if edges := questionEdges(t, database, "message", message.ID, question); edges != 1 {
		t.Fatalf("the new message's `#q1` edges to %s = %d, want 1", question, edges)
	}
}

// An approval request is an ask this route opens with its row's insert queued too, and the
// summary the requester wrote is part of its question: a `#q1` in that summary resolves against
// the issue's spec, the document the request belongs to.
func TestANewApprovalRequestsQuestionReferenceResolvesAgainstItsIssuesSpec(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "An approval request citing a question")

	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"actor": sessionActor(), "summary": "It settles #q1.",
	})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested)
	if edges := questionEdges(t, database, "ask", request.Ask.ID, question); edges != 1 {
		t.Fatalf("the approval request's `#q1` edges to %s = %d, want 1", question, edges)
	}
}

// Settlement opens the ask of a new question block with that ask's insert queued, and the
// document the block is on - the one that declares every question a `#q1` in it can name - is
// that question's one source (INFRA-7366 R2, refs.AskIndexedText): a second question block citing
// the first stores the edge as the document's, and the ask of the citing block, which its block
// holds, stores none of its own.
func TestANewAskBlocksQuestionReferenceResolvesAgainstItsOwnDocument(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "An ask block citing a question")

	addAskBlock(t, handler, issue.PrimaryArtifactID, "q2", "Does #q1 settle this?")
	citing := blockAskID(t, handler, issue.Key, "q2")
	if edges := questionEdges(t, database, "artifact", issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the spec's `#q1` edges to %s = %d, want 1: the block's question is the document's", question, edges)
	}
	if edges := questionEdges(t, database, "ask", citing, question); edges != 0 {
		t.Fatalf("the new ask block's `#q1` edges to %s = %d, want 0: its block holds its question, which the document indexes", question, edges)
	}
}

// sameEditQuestions writes, in one edit of a new issue's spec, two question blocks, the second
// citing the first, and answers the handler, the store, the document service, the issue, the ask
// of the first block and the ask of the second, once settlement has opened both.
func sameEditQuestions(t *testing.T, title string) (http.Handler, *store.Store, *docs.Service, issueRef, string, string) {
	t.Helper()
	handler, database, documentService := blockAskHandlerWithDocuments(t)
	issue := createInteractionIssue(t, handler, "TEST", title, "Context\n")
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "" +
			":::ask{#q2}\nWhich way?\n:::\n\n:::ask{#q3}\nDoes #q2 settle this?\n:::\n"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write the two ask blocks: status=%d body=%s", written.Code, written.Body.String())
	}
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q3", "Does #q2 settle this?")
	return handler, database, documentService, issue, blockAskID(t, handler, issue.Key, "q2"), blockAskID(t, handler, issue.Key, "q3")
}

// A `#q2` written in the question of a block that the same edit declares names the ask of that
// block, and the edge is the document's, the one source of a question its block holds (INFRA-7366
// R2). The edit's version is indexed before settlement opens either ask, so that version's index
// cannot resolve `#q2`; the ask's insert owes the document's scope a re-read (refs_grammar_owed),
// and the block index's own duty, with no command run, re-indexes the document in its next two
// passes (the scope, then the document), as it does a `#q2` the document writes in prose. The
// citing block's ask stores no edge of its own at any point.
func TestQuestionReferencesToABlockOfTheSameEditResolve(t *testing.T) {
	t.Parallel()
	_, database, documentService, issue, question, citing := sameEditQuestions(t, "Two question blocks in one edit")
	if edges := questionEdges(t, database, "ask", citing, question); edges != 0 {
		t.Fatalf("the second new ask block's `#q2` edges to %s = %d at its settlement, want 0: its block holds its question", question, edges)
	}
	drainBlockIndexes(t, database, documentService)
	if edges := questionEdges(t, database, "artifact", issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the spec's `#q2` edges to %s = %d after the block index drained the settlement's scope, want 1: the second block's question is the document's", question, edges)
	}
	if edges := questionEdges(t, database, "ask", citing, question); edges != 0 {
		t.Fatalf("the second new ask block's `#q2` edges to %s = %d after the drain, want 0: its block holds its question", question, edges)
	}
}

// The citing block's ask.opened names no reference: its ask moves no edge of its own, the `#q2`
// its block's question writes being the document's (INFRA-7366 R2). That edge is written by the
// block index's drain of the settlement's scope, which appends no event, as for a `#q2` the
// document writes in prose. So a reader holding batched backlink counts is not told to refresh
// the cited ask: the web client takes the new count when its query goes stale after 30 seconds
// and something asks again - the window focused, or the view mounted again
// (web/src/api/query-client.ts, defaultQueryOptions' staleTime and refetchOnWindowFocus) - and no
// timer of its own refetches. Before R2 the citing ask wrote the edge itself and its ask.opened
// named the cited ask, so the reader refreshed it by name.
func TestANewAskBlocksOpenedEventNamesNoReferenceItsBlockHolds(t *testing.T) {
	t.Parallel()
	handler, database, documentService, issue, question, citing := sameEditQuestions(t, "An event of a question citing one of the same edit")
	requireReferencesChanged(t, handler, issue.Key, "ask.opened", citing, nil)
	drainBlockIndexes(t, database, documentService)
	if edges := questionEdges(t, database, "artifact", issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the spec's `#q2` edges to %s = %d after the drain, want 1", question, edges)
	}
}
