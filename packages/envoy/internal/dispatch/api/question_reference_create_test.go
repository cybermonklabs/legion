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
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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

// questionBlockEdges is how many of the document's blocks hold an edge to the settled
// question's ask: where a `#q1` written inside an ask block of that document is indexed, the
// block being the one source of a mention it holds (refs.AskIndexedText).
func questionBlockEdges(t *testing.T, database *store.Store, artifactID, askID string) int {
	t.Helper()
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from block_refs
		where artifact_id = $1::uuid and to_kind = 'ask' and to_id = $2
	`, artifactID, askID).Scan(&edges); err != nil {
		t.Fatalf("count the `#q1` edges of the blocks of document %s: %v", artifactID, err)
	}
	return edges
}

// askEdgeRows is every stored edge pointing at the ask, each as "<table> <source>", so a
// failure names what holds the `#id` edge rather than only how many do.
func askEdgeRows(t *testing.T, database *store.Store, askID string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'refs ' || from_kind || ' ' || from_id from refs where to_kind = 'ask' and to_id = $1
		union all
		select 'block_refs ' || artifact_id::text || '#' || block_id from block_refs where to_kind = 'ask' and to_id = $1
		union all
		select 'comment_block_refs ' || comment_id::text || '#' || block_id
		from comment_block_refs where to_kind = 'ask' and to_id = $1
		union all
		select 'ask_block_refs ' || ask_id::text || '#' || block_id from ask_block_refs where to_kind = 'ask' and to_id = $1
		order by 1
	`, askID)
	if err != nil {
		t.Fatalf("read the edges pointing at ask %s: %v", askID, err)
	}
	defer rows.Close()
	listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the edges pointing at ask %s: %v", askID, err)
	}
	if len(listed) == 0 {
		return "no stored edge"
	}
	return strings.Join(listed, "; ")
}

// documentEdgeRows is every edge the document writes, its own and its blocks', with the number
// of versions it holds: what a failure of a `#id` edge needs to say which version was indexed.
func documentEdgeRows(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'refs -> ' || to_kind || ' ' || to_id from refs where from_kind = 'artifact' and from_id = $1
		union all
		select 'block_refs ' || block_id || ' -> ' || to_kind || ' ' || to_id
		from block_refs where artifact_id = $1::uuid
		union all
		select 'version ' || number::text from artifact_versions where artifact_id = $1::uuid
		order by 1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the edges of document %s: %v", artifactID, err)
	}
	defer rows.Close()
	listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the edges of document %s: %v", artifactID, err)
	}
	return strings.Join(listed, "; ")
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
// the ask's own scope. The `#q1` a second question block writes is the document's edge, from
// the block holding it: the document is the one source of a mention inside an ask block, and
// the ask's own refs rows hold nothing (refs.AskIndexedText).
func TestANewAskBlocksQuestionReferenceResolvesAgainstItsOwnDocument(t *testing.T) {
	t.Parallel()
	handler, database, issue, question := settledQuestionFixture(t, "An ask block citing a question")

	addAskBlock(t, handler, issue.PrimaryArtifactID, "q2", "Does #q1 settle this?")
	citing := blockAskID(t, handler, issue.Key, "q2")
	if edges := questionEdges(t, database, "ask", citing, question); edges != 0 {
		t.Fatalf("the new ask block's own `#q1` edges to %s = %d, want none: the document holds them", question, edges)
	}
	if edges := questionBlockEdges(t, database, issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the blocks of the document hold %d `#q1` edges to %s, want the one the ask block writes", edges, question)
	}
}

// Settlement opens the ask of every new question block of one edit in one transaction, each
// insert queued and no read of the asks table answering for it. A `#q2` written in the question
// of a block that same edit declares names the ask of that block, and the edges are the
// document's, from the two blocks writing them - the paragraph and the second ask block - while
// the citing ask's own refs rows hold none (refs.AskIndexedText).
//
// The version that declares the block was written before this settlement opened the block's
// ask, and a settlement that opens one writes no version of its own where the stored markdown
// is unchanged, so the edge is the scope queue's to write: the ask's insert owes the document's
// whole scope a re-index with the whole grammar (trigger asks_refs_grammar_scope_insert), the
// drain of that scope owes the document a block index where its own text writes a `#id` (docs'
// reindexScope), and the reconciliation that drains that mark writes those edges, reading the
// latest version with the ask stored.
func TestQuestionReferencesToABlockOfTheSameEditResolve(t *testing.T) {
	t.Parallel()
	handler, database, documentService := blockAskHandlerWithDocuments(t)
	issue := createInteractionIssue(t, handler, "TEST", "Two question blocks in one edit", "Context\n")
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "" +
			":::ask{#q2}\nWhich way?\n:::\n\nSettled by #q2.\n\n:::ask{#q3}\nDoes #q2 settle this?\n:::\n"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write the two ask blocks: status=%d body=%s", written.Code, written.Body.String())
	}
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q3", "Does #q2 settle this?")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	drainBlockIndexes(t, database, documentService)
	question := blockAskID(t, handler, issue.Key, "q2")
	citing := blockAskID(t, handler, issue.Key, "q3")
	if edges := questionEdges(t, database, "ask", citing, question); edges != 0 {
		t.Fatalf("the second new ask block's own `#q2` edges to %s = %d, want none: the document holds them", question, edges)
	}
	if edges := questionBlockEdges(t, database, issue.PrimaryArtifactID, question); edges != 2 {
		t.Fatalf("the blocks of the document hold %d `#q2` edges to %s, want the paragraph's and the ask block's; the edges at that ask are %s; the document holds %s",
			edges, question, askEdgeRows(t, database, question), documentEdgeRows(t, database, issue.PrimaryArtifactID))
	}
}

// The edge the document holds is written by the reconciliation that drains the block index the
// scope queue owed, not by a write of the citing ask: the ask.opened of that block names no
// target at all, since an ask a document block holds writes no reference of its own
// (refs.AskIndexedText), and the drain appends no event, as refs.RebuildAll's re-index appends
// none. The target's row is one the settlement's transaction queued, and a read of the asks
// table answers for none of it (refs.Pending).
func TestNoEventNamesTheAskASameEditIDCitesAndTheDrainWritesItsEdge(t *testing.T) {
	t.Parallel()
	handler, database, documentService := blockAskHandlerWithDocuments(t)
	issue := createInteractionIssue(t, handler, "TEST", "No event naming a question of the same edit", "Context\n")
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "" +
			":::ask{#q2}\nWhich way?\n:::\n\nSettled by #q2.\n\n:::ask{#q3}\nDoes #q2 settle this?\n:::\n"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write the two ask blocks: status=%d body=%s", written.Code, written.Body.String())
	}
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q3", "Does #q2 settle this?")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	question := blockAskID(t, handler, issue.Key, "q2")
	citing := blockAskID(t, handler, issue.Key, "q3")
	requireReferencesChanged(t, handler, issue.Key, "ask.opened", citing, nil)
	drainBlockIndexes(t, database, documentService)
	if edges := questionBlockEdges(t, database, issue.PrimaryArtifactID, question); edges != 2 {
		t.Fatalf("after the drain the blocks of the document hold %d `#q2` edges to %s, want the paragraph's and the ask block's; the document holds %s",
			edges, question, documentEdgeRows(t, database, issue.PrimaryArtifactID))
	}
}
