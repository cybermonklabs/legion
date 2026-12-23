package refs

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const resultFormsResult = "6f1d2c3b-4a5e-4f60-8172-93a4b5c6d7e8"

// settleResultFormsAsTheReleaseBeforeDoes runs the previous release's two settlement statements:
// it deletes the forms row, then clears the Decisions and store forms rows that delete relays.
// It knows nothing of the result forms queue.
func settleResultFormsAsTheReleaseBeforeDoes(t *testing.T, tx pgx.Tx, kind, id string) {
	t.Helper()
	execAll(t, tx, []any{kind, id}, `
		with grammar as (delete from refs_grammar_owed where kind = $1 and id = $2::uuid)
		delete from refs_forms_owed where kind = $1 and id = $2::uuid`, `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = $1 and id = $2::uuid),
		     decisions as (delete from refs_decisions_forms_owed where kind = $1 and id = $2::uuid)
		delete from refs_store_forms_owed where kind = $1 and id = $2::uuid`)
	for _, queue := range []OwedQueue{RefsFormsOwed, RefsDecisionsFormsOwed, RefsDecisionsFormsSeedOwed, RefsStoreFormsOwed} {
		if owed := queuedRows(t, tx, queue); len(owed) != 0 {
			t.Fatalf("%s holds %v after the previous release's settle, want it empty", queue.Table(), owed)
		}
	}
	if owed := resultFormsOwed(t, tx); !slices.Equal(owed, []string{kind + " " + id}) {
		t.Fatalf("the result forms queue holds %v after the previous release's settle, want the %s owed", owed, kind)
	}
}

// The previous release removes a result reference from a comment's blocks and settles every
// forms queue it knows. Only the result queue keeps the comment owed. Both a write of this build
// and that queue's drain restore the comment's reference and its block's reference.
func TestAnOlderBuildsSettleLeavesTheTextOwedInTheResultFormsQueue(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	body := "The result: dispatch://result/" + resultFormsResult + "."
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", body)
	cited := []string{"result " + resultFormsResult}
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, cited) {
		t.Fatalf("this build's index of the comment wrote the edges %v, want %v", edges, cited)
	}
	blocks := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment)
	if len(blocks) != 1 {
		t.Fatalf("this build's index of the comment wrote the block edges %v, want one", blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's write")

	indexAsTheReleaseBeforeDoes := func() {
		t.Helper()
		execAll(t, tx, []any{comment},
			`delete from refs where from_kind = 'comment' and from_id = $1`,
			`delete from comment_block_refs where comment_id = $1::uuid`)
		if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
			t.Fatalf("the previous release's deletes owe the forms queue %v, want the comment", owed)
		}
		settleResultFormsAsTheReleaseBeforeDoes(t, tx, "comment", comment)
		if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
			t.Fatalf("the comment holds the edges %v after the previous release indexed it, want none", edges)
		}
		if edges := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); len(edges) != 0 {
			t.Fatalf("the comment holds the block edges %v after the previous release indexed it, want none", edges)
		}
	}
	restored := func(by string) {
		t.Helper()
		if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, cited) {
			t.Fatalf("%s wrote the edges %v, want %v", by, edges, cited)
		}
		if after := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); !slices.Equal(after, blocks) {
			t.Fatalf("%s wrote the block edges %v, want %v", by, after, blocks)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after %s, want it empty", owed, by)
		}
		requireNoRelayedFormsOwed(t, tx, "after "+by)
	}

	indexAsTheReleaseBeforeDoes()
	indexItemAsAWriteDoes(t, tx, ItemComment, comment, body, testOrigins, time.Now())
	restored("a write of this build")

	indexAsTheReleaseBeforeDoes()
	drainOwedFrom(t, tx, RefsResultFormsOwed, "comment", comment)
	restored("the drain of the result forms queue")
}

// A previous build can keep the document's refs edge while deleting only its result block edge.
// Its settlement still leaves the document owed in the result queue, and the next version this
// build writes restores that block edge and settles every queue in the same transaction.
func TestThisBuildsDocumentWriteRestoresTheResultBlockEdge(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
	parts := []part{{"b1", "paragraph", "The result: dispatch://result/" + resultFormsResult + "."}}
	indexDocumentVersion(t, tx, document, 1, parts)
	cited := []string{"result " + resultFormsResult}
	if edges := edgesFrom(t, tx, "artifact", document); !slices.Equal(edges, cited) {
		t.Fatalf("this build's document write stored the edges %v, want %v", edges, cited)
	}
	blocks := blockEdgesOf(t, tx, "block_refs", "artifact_id", document)
	if !slices.Equal(blocks, []string{"b1 result " + resultFormsResult}) {
		t.Fatalf("this build's document write stored the block edges %v, want the result edge", blocks)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's document write")

	execAll(t, tx, []any{document}, `delete from block_refs where artifact_id = $1::uuid`)
	settleResultFormsAsTheReleaseBeforeDoes(t, tx, "artifact", document)
	if edges := blockEdgesOf(t, tx, "block_refs", "artifact_id", document); len(edges) != 0 {
		t.Fatalf("the document holds the block edges %v after the previous release's index, want none", edges)
	}
	if edges := edgesFrom(t, tx, "artifact", document); !slices.Equal(edges, cited) {
		t.Fatalf("the previous release changed the document's edges to %v, want %v kept", edges, cited)
	}

	indexDocumentVersion(t, tx, document, 2, parts)

	if edges := edgesFrom(t, tx, "artifact", document); !slices.Equal(edges, cited) {
		t.Fatalf("the new document version holds the edges %v, want %v", edges, cited)
	}
	if after := blockEdgesOf(t, tx, "block_refs", "artifact_id", document); !slices.Equal(after, blocks) {
		t.Fatalf("the new document version holds the block edges %v, want %v", after, blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's document write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build restored the document's result block edge")
}
