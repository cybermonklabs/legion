//go:build twobuild

// The meaning codes half of the two-build suite: a document's removal by the build before this one,
// which writes no meaning code and clears no window row, removes the document's windows and their
// codes all the same, through the trigger this tree's migration 20261210033016 puts on artifacts
// (twobuild_harness_test.go holds the harness every half starts its builds with).

package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// T29. While both builds serve, a document this build made, whose windows hold vectors and so
// codes, is removed through the previous build: no window, code or half-precision row of it is
// left, though that build's removal route clears no window row and knows no code table, because
// meaning_owner_removed, a trigger of the database, deletes a removed document's windows whoever
// removes it, and their triggers delete the codes.
//
// Negative control: with meaning_owner_removed dropped on the pair's database, a second document
// removed the same way keeps its windows and its codes.
func TestARemovalByTheOldBuildRemovesItsCodes(t *testing.T) {
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "MCOD")
	current.createProject(t, project, "Two builds' meaning codes")
	issue, _ := createDocument(t, current, project, "Documents with windows the previous build removes", "The spec.\n")
	ctx := context.Background()
	rowsOf := func(t *testing.T, document string) (windows, codes, halves int64) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(ctx, `
			select (select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
			       (select count(*) from meaning_codes_document where owner_id = $1::uuid),
			       (select count(*) from meaning_halfvecs where kind = 'document_block' and split_part(id, '#', 1) = $1)`,
			document).Scan(&windows, &codes, &halves); err != nil {
			t.Fatalf("count %s's windows and codes: %v", document, err)
		}
		return windows, codes, halves
	}
	// codedDocument makes an untouched document through this build - the removal route removes only
	// a document that holds nothing - and, once this build's block-index tick has settled the
	// windows its version is owed, gives its owner key three windows with vectors, as a writer that
	// left them behind and the queue's embed would, whose triggers code them.
	codedDocument := func(t *testing.T, name string) typedDocument {
		t.Helper()
		document := makeTypedDocument(t, current, builds.currentName(), issue, name)
		testwait.Until(t, "the document's windows settled by a block-index tick", func() (bool, bool) {
			var settled bool
			if err := builds.database.Pool.QueryRow(ctx, `
				select exists (select 1 from document_block_versions where artifact_id = $1::uuid)
				   and not exists (select 1 from document_block_versions where artifact_id = $1::uuid and windows_owed_at is not null)`,
				document.id).Scan(&settled); err != nil {
				t.Fatalf("read whether %s's windows are settled: %v", document.id, err)
			}
			return settled, settled
		})
		if _, err := builds.database.Pool.Exec(ctx, `
			select embeddings_enqueue_window('document_block', $1 || '#' || s, 'A window left behind', array[s])
			  from unnest(array['b-1', 'b-2', 'b-3']) s`, document.id); err != nil {
			t.Fatalf("give %s windows: %v", document.id, err)
		}
		if _, err := builds.database.Pool.Exec(ctx, `
			update embeddings e
			   set embedding = (select array_agg(sin(length(e.id) * 0.731 + i * 1.3)::real order by i) from generate_series(1, 1536) i)::vector,
			       model = 'twobuild-embed', embedded_hash = e.content_hash, embedded_at = now()
			 where kind = 'document_block' and split_part(id, '#', 1) = $1`, document.id); err != nil {
			t.Fatalf("embed %s's windows: %v", document.id, err)
		}
		if windows, codes, halves := rowsOf(t, document.id); codes != 3 || windows != 3 || halves != 3 {
			t.Fatalf("%s's %d windows hold %d codes and %d half-precision rows; want three of each", document.id, windows, codes, halves)
		}
		return document
	}
	removeThroughPrevious := func(t *testing.T, document typedDocument) {
		t.Helper()
		removeTypedDocument(t, previous, builds.previousName(), document)
	}

	removed := codedDocument(t, "Removed by the previous build")
	removeThroughPrevious(t, removed)
	if windows, codes, halves := rowsOf(t, removed.id); windows != 0 || codes != 0 || halves != 0 {
		t.Errorf("after the %s removed %s, %d windows, %d codes and %d half-precision rows are left; want none",
			builds.previousName(), removed.id, windows, codes, halves)
	}

	// The control.
	if _, err := builds.database.Pool.Exec(ctx, `drop trigger meaning_owner_removed on artifacts`); err != nil {
		t.Fatalf("drop the removal trigger: %v", err)
	}
	kept := codedDocument(t, "Removed with the trigger dropped")
	removeThroughPrevious(t, kept)
	windows, codes, halves := rowsOf(t, kept.id)
	if codes == 0 {
		t.Errorf("control: with meaning_owner_removed dropped the %s's removal still left no code, so this test proves nothing", builds.previousName())
	} else {
		t.Logf("control: with meaning_owner_removed dropped the %s's removal left %d windows, %d codes and %d half-precision rows",
			builds.previousName(), windows, codes, halves)
	}
}
