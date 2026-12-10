package api

import (
	"context"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// T6. A document's removal takes its windows and their codes with it: the removal route clears no
// window row, and the trigger on artifacts (meaning_owner_removed, store migration 20261210033016)
// deletes the removed document's windows, whose own triggers delete their code and half-precision
// rows. The route removes only a document that holds nothing, so the windows here are ones a
// writer left the document's owner key holding, embedded as the queue embeds them; nothing of the
// document is left for a later search to read, and every other window stays coded as its source
// says.
//
// Negative control: a window whose owner does not exist - a document id no artifact has - is
// stored with a vector and gets no code, so the codes read here are the owners' and not every
// window's.
func TestADocumentRemovalDeletesItsWindowsAndCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "RMCD", "A document to remove", "The spec.")
	document := emptyDocument(t, handler, issue.Key, "Draft notes")
	windowOwedOwners(t, deps)
	for _, suffix := range []string{"b-1", "b-2", "b-3"} {
		if _, err := database.Pool.Exec(ctx, `select embeddings_enqueue_window('document_block', $1, 'A window of the draft', array[$2])`,
			document.ID+"#"+suffix, suffix); err != nil {
			t.Fatal(err)
		}
	}
	processAllPending(t, database, embedder)
	of := func(statement string) int64 { return countRows(t, database, statement, document.ID) }
	const (
		windowsOf = `select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`
		codesOf   = `select count(*) from meaning_codes_document where owner_id = $1::uuid`
		halvesOf  = `select count(*) from meaning_halfvecs where kind = 'document_block' and split_part(id, '#', 1) = $1`
	)
	if windows, codes := of(windowsOf), of(codesOf); windows != 3 || codes != windows || of(halvesOf) != windows {
		t.Fatalf("before the removal the document holds %d windows and %d codes; the test needs its three windows coded", windows, codes)
	}
	removedDocument(t, handler, document.ID)
	if windows, codes, halves := of(windowsOf), of(codesOf), of(halvesOf); windows != 0 || codes != 0 || halves != 0 {
		t.Errorf("after the removal %d windows, %d codes and %d half-precision rows of the document are left; want none", windows, codes, halves)
	}
	if differences, err := database.MeaningCodesDifferences(ctx, currentMeaningCodes); err != nil || len(differences) != 0 {
		t.Errorf("after the removal the codes differ from their source: %v (%v)", differences, err)
	}
	if spec := countRows(t, database, `select count(*) from meaning_codes_document`); spec == 0 {
		t.Error("no other document's window is coded, so the comparison above reads nothing")
	}

	// The control.
	const orphan = "00000000-0000-4000-8000-0000000000aa#b1"
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		values ('document_block', $1, 'An orphan window', 'h', 'h', 'seed-embed',
		        (select array_agg(0.5::real) from generate_series(1, 1536))::vector, now())`, orphan); err != nil {
		t.Fatal(err)
	}
	if coded := countRows(t, database, `select count(*) from meaning_halfvecs where id = $1`, orphan); coded != 0 {
		t.Errorf("control: a window of no document got %d half-precision rows; want none", coded)
	} else {
		t.Logf("control: a window of no document, stored with a vector, holds %d code", coded)
	}
}

// T29b. Removals of documents and stores of their windows' vectors, interleaved, all commit. The
// removal trigger (meaning_owner_removed) takes a document's windows all or none and never waits
// for one, so it closes no cycle with a store, whatever order the store's statement takes a batch
// in. 200 documents of three windows each, their windows pending again, are removed one
// transaction each in a random order while two workers drain the queue (embedqueue.ProcessBatch,
// the store's own path) beside them, once with each document's windows stored in key order and
// once in the opposite order, since the order a statement takes rows in follows the heap where it
// does not follow a key.
//
// Negative control (run by hand, its lines in the PR): the trigger that locked a document's windows
// in key order and waited for them deadlocks here, 40P01, with the windows stored in the opposite
// order: the store's commit takes them in heap order on a table this small.
func TestARemovalBesideAStoreDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"w", "w desc"} {
		t.Run("windows stored by "+order, func(t *testing.T) {
			t.Parallel()
			removalsBesideStores(t, order)
		})
	}
}

// removalsBesideStores is TestARemovalBesideAStoreDoesNotDeadlock over one database whose
// documents' windows are stored in order (an order by of the window's number w).
func removalsBesideStores(t *testing.T, order string) {
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('RACE', 'Race', 'alice@d.example')`,
		`insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
		 select 'RACE', 'doc-' || n, 'doc-' || n || '.md', 'doc', '{"kind":"user","id":"dora"}', 'RACE/doc-' || n
		   from generate_series(1, 200) n`,
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		 select 'document_block', a.id || '#b-' || w, 'window ' || w || ' of ' || a.slug, 'old', 'old', 'seed-embed',
		        (select array_agg(sin(w + i * 1.3)::real order by i) from generate_series(1, 1536) i)::vector, now()
		   from artifacts a, generate_series(1, 3) w where a.project_key = 'RACE' order by a.id, ` + order,
		// Their texts changed, so the queue claims each window again and commits a new vector.
		`update embeddings set content_hash = md5(id), next_attempt_at = now() where kind = 'document_block'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if coded := countRows(t, database, `select count(*) from meaning_halfvecs`); coded != 600 {
		t.Fatalf("the fixture holds %d coded windows; want 600", coded)
	}
	ids := make([]string, 0, 200)
	rows, err := database.Pool.Query(ctx, `select id::text from artifacts where project_key = 'RACE'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	wg.Go(func() {
		for _, id := range ids {
			if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = $1::uuid`, id); err != nil {
				errs <- err
				return
			}
		}
	})
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	for range 2 {
		wg.Go(func() {
			deps := embedqueue.Deps{Store: database, Embedder: embedder}
			for {
				succeeded, failed, _, _, err := embedqueue.ProcessBatch(ctx, deps)
				if err != nil {
					errs <- err
					return
				}
				if succeeded+failed == 0 {
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a removal or a store failed beside the other: %v", err)
	}
	if left := countRows(t, database, `select count(*) from embeddings where kind = 'document_block'`); left != 0 {
		t.Errorf("%d windows of the removed documents are left; want none", left)
	}
	if left := countRows(t, database, `select (select count(*) from meaning_codes_document) + (select count(*) from meaning_halfvecs)`); left != 0 {
		t.Errorf("%d code rows of the removed documents are left; want none", left)
	}
}
