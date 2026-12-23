package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// The tests of this file hold what a removal of an untouched document does beyond its own rows:
// it closes the document's room on every process, takes every lens on it to gone, and leaves no
// embedding window or meaning_vectors copy of it. The removal's helpers are in
// artifact_removal_whole_test.go.

// Removing a document takes every lens on it to gone, and all that stands under each, in the
// transaction that deletes the document's row: a lens on a document that is no more would read
// live with nothing to stand on. On the settle rig, alice makes a document of the spec's issue by
// typing a title and writes nothing in it, invokes a trade-off analysis LD on it with one finding
// FD, and the second agent invokes a lens LH on FD, reserved for itself, which alice may not see.
// Her DELETE /api/v1/artifacts/{id} answers 204, and the row of each of LD, FD and LH reads gone,
// written by the transaction that deleted the document's row (each row's xmin is that
// transaction's). Her reads of LD, and the second agent's of LH, each answer what the read of a
// lens nobody wrote answers, 404 NOT_FOUND.
func TestRemovingADocumentTakesEveryLensOnItGone(t *testing.T) {
	t.Parallel()
	settle := newSettleRig(t)
	document := emptyDocument(t, settle.handler, settle.issue.Key, "Notes nobody wrote.md")
	address := "dispatch://" + settle.issue.Key + "/artifact/" + document.Slug
	ld := settle.invoke(t, "alice's trade-off analysis LD on the document", settle.asAlice, map[string]any{
		"on": address, "kind": "trade-off", "findings": []string{"FD, the one finding of LD."},
	})
	fd := ld.Findings[0]
	lh := settle.invoke(t, "the second agent's lens LH on FD", settle.asSecond, map[string]any{
		"on": fd.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})

	removedDocument(t, settle.handler, document.ID)
	removal := rowWriter(t, settle.database, address)
	for _, node := range []string{ld.Address, fd.Address, lh.Address} {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateGone {
			t.Errorf("after DELETE /api/v1/artifacts/%s, %s reads %s, want gone with the document it stood on", document.ID, node, state)
		}
		if writer := rowWriter(t, settle.database, node); writer != removal {
			t.Errorf("after DELETE /api/v1/artifacts/%s, the row of %s was last written by transaction %s, and the document's node %s by %s: want both by the removal's one transaction",
				document.ID, node, writer, address, removal)
		}
	}
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after DELETE /api/v1/artifacts/%s, %s answers %s to %s, want 404 NOT_FOUND as for a lens nobody wrote",
			document.ID, read, status, login)
	}, lensReader{"alice", settle.asAlice, ld}, lensReader{"the second agent", settle.asSecond, lh})
}

// A removal of an untouched document that holds embedded windows leaves no window of it and no
// meaning_vectors copy of one. A document made by typing a title holds no block, so its windows
// are written here as the embedding queue writes a document's: two document_block rows keyed by
// the document's id, each with a vector, which the store's own triggers copy into meaning_vectors.
// The removal clears the document's windows in its transaction, and the statement-level delete
// trigger of embeddings (meaning_vectors_delete) takes each copy with its window. The control runs
// the same removal with that trigger disabled: the windows go and their copies stay, so a copy the
// trigger did not take would fail the first case.
func TestARemovalLeavesNoMeaningVectorCopyOfTheDocumentsWindows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		disable         bool
		windows, copies int
	}{
		{name: "the removal", windows: 0, copies: 0},
		{name: "the removal with meaning_vectors_delete disabled", disable: true, windows: 0, copies: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "MEAN", "Windows of a removed document", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Windowed notes")
			seedExec(t, database, "two embedded windows of the document", `
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'document_block', $1 || '#b' || g, 'text ' || g, 'h' || g, 'h' || g,
				       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
				  from generate_series(1, 2) g
			`, document.ID)
			held := func() (windows, copies int) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `
					select (select count(*)::int from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
					       (select count(*)::int from meaning_vectors where kind = 'document_block' and owner_id = $1)
				`, document.ID).Scan(&windows, &copies); err != nil {
					t.Fatalf("count the windows and copies of %s: %v", document.ID, err)
				}
				return windows, copies
			}
			if windows, copies := held(); windows != 2 || copies != 2 {
				t.Fatalf("before the removal %s holds %d windows and %d meaning_vectors copies, want 2 and 2", document.ID, windows, copies)
			}
			if row.disable {
				seedExec(t, database, "meaning_vectors_delete disabled", `alter table embeddings disable trigger meaning_vectors_delete`)
			}

			removedDocument(t, handler, document.ID)

			if windows, copies := held(); windows != row.windows || copies != row.copies {
				t.Fatalf("after %s %s holds %d windows and %d meaning_vectors copies, want %d and %d",
					row.name, document.ID, windows, copies, row.windows, row.copies)
			}
		})
	}
}
