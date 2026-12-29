//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
	if edges := questionEdges(t, database, "artifact", issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the spec's `#q2` edges to %s = %d once the settlement opened the asks, want 1: the second block's question is the document's", question, edges)
	}
	drainBlockIndexes(t, database, documentService)
	if edges := questionEdges(t, database, "artifact", issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the spec's `#q2` edges to %s = %d after the block index drained the settlement's scope, want 1: the second block's question is the document's", question, edges)
	}
	if edges := questionEdges(t, database, "ask", citing, question); edges != 0 {
		t.Fatalf("the second new ask block's `#q2` edges to %s = %d after the drain, want 0: its block holds its question", question, edges)
	}
}

func TestANewAskBlocksOpenedEventNamesNoReferenceItsBlockHolds(t *testing.T) {
	t.Parallel()
	handler, database, documentService, issue, question, citing := sameEditQuestions(t, "An event of a question citing one of the same edit")
	requireReferencesChanged(t, handler, issue.Key, "ask.opened", citing, nil)
	drainBlockIndexes(t, database, documentService)
	if edges := questionEdges(t, database, "artifact", issue.PrimaryArtifactID, question); edges != 1 {
		t.Fatalf("the spec's `#q2` edges to %s = %d after the drain, want 1", question, edges)
	}
}
