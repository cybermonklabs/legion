package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A rewrite deletes old vectors and embeds new windows for the same document.
// Each sync holds its owner's key, so the transaction holds one advisory lock.
// The control keys by window instead and holds 400 locks.
func TestMeaningVectorDocumentRewriteHoldsOneKey(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const document = "11111111-1111-4111-8111-111111111111"
	const windows = 200
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#old' || g, 'old ' || g, 'old' || g, 'old' || g,
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
		  from generate_series(1, $2::int) g`, document, windows)
	var copies int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1`, document).Scan(&copies); err != nil || copies != windows {
		t.Fatalf("the document has %d copies (%v), want %d", copies, err, windows)
	}
	// Rewrite the old windows, then embed the new ones in the same transaction;
	// answer how many advisory locks that transaction holds.
	rewrite := func() int {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `delete from embeddings where kind = 'document_block' and id like $1 || '#old%'`, document); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select embeddings_enqueue_window('document_block', $1 || '#new' || g, 'new ' || g, array[]::text[])
			from generate_series(1, $2::int) g`, document, windows); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, model = 'test'
			where kind = 'document_block' and id like $1 || '#new%'`, document); err != nil {
			t.Fatal(err)
		}
		var oldCopies, newCopies, locks int
		if err := tx.QueryRow(ctx, `select
			(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and id like $1 || '#old%'),
			(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and id like $1 || '#new%'),
			(select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory')`, document).Scan(&oldCopies, &newCopies, &locks); err != nil {
			t.Fatal(err)
		}
		if oldCopies != 0 || newCopies != windows {
			t.Fatalf("the rewrite left %d old copies and %d new copies, want 0 and %d", oldCopies, newCopies, windows)
		}
		return locks
	}
	if locks := rewrite(); locks != 1 {
		t.Fatalf("rewriting a document of %d windows held %d advisory locks, want one, its owner's", windows, locks)
	}

	// Control: the sync keyed by the window holds one lock for each window deleted or written.
	var definition string
	if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text, text, text)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, syncKeyLock) {
		t.Fatalf("meaning_vectors_sync does not take the key as syncKeyLock says:\n%s", definition)
	}
	exec(strings.Replace(definition, syncKeyLock, `perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || p_kind || '/' || p_id, 0));`, 1))
	// Also replace the statement-level delete trigger with a per-row trigger that uses per-window keys.
	exec(`create or replace function public.meaning_vectors_embedding_delete_per_window() returns trigger
		language plpgsql as $f$ begin perform public.meaning_vectors_sync(old.kind, old.id, old.project_key); return old; end; $f$`)
	exec(`drop trigger meaning_vectors_delete on public.embeddings`)
	exec(`create trigger meaning_vectors_delete after delete on public.embeddings
		for each row when (old.embedding is not null and old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
		execute function public.meaning_vectors_embedding_delete_per_window()`)
	if locks := rewrite(); locks != 2*windows {
		t.Fatalf("control: with the key by window, the rewrite held %d advisory locks, want %d", locks, 2*windows)
	}
}
