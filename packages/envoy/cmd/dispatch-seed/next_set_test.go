package main

import (
	"bytes"
	"context"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// TestSeedWritesANextSetAtItsSizePartFilledWithAMove seeds a database with the step next-set at
// 1,024 dimensions, half filled and moved, and holds it to what the step promises: the next set
// is a set of the new store under the seed's next identity, at text version 1 and its size, that
// holds a row for every row of the embeddings store's set with the same text and hash; a vector,
// of its size and normalised, for half the rows the embeddings store's set holds one for and for
// no other row; its indexes valid; its counts folded and its fill recorded, with no owner owed;
// and one move to it from the embeddings store's set with the counts its rows give. The seed owes
// no background work, as without the step.
func TestSeedWritesANextSetAtItsSizePartFilledWithAMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := seed(ctx, database, newSizes(testScale), NextSet{Size: 1024, Filled: 0.5, Moved: true}, io.Discard); err != nil {
		t.Fatalf("seed at scale %v with a next set: %v", testScale, err)
	}

	var set vectorsets.Set
	var version int16
	var marked, issuesFilled, filled, dropped bool
	if err := database.Pool.QueryRow(ctx, `
		select id, identity, text_version, dimension, marked_at is not null, issues_filled_at is not null,
		       filled_at is not null, dropped_at is not null
		from embedding_sets where store = 'embedding_set_rows'`).Scan(&set.ID, &set.Identity, &version, &set.Dimension,
		&marked, &issuesFilled, &filled, &dropped); err != nil {
		t.Fatalf("read the one set of the new store: %v", err)
	}
	set.Store, set.TextVersion = vectorsets.SetRowsStore, itemblocks.TextOne
	if set.Identity != nextSetIdentity || version != 1 || set.Dimension != 1024 || !marked || !issuesFilled || !filled || dropped {
		t.Errorf("the next set is %+v at text version %d, marked %t, holding every issue %t, filled %t, dropped %t; want %s at text version 1 and 1,024 dimensions, marked, holding every issue, filled and live",
			set, version, marked, issuesFilled, filled, dropped, nextSetIdentity)
	}

	var missing, extra, differing int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from embeddings e
		         where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
		           and not exists (select 1 from embedding_set_rows r where r.set_id = $1 and r.kind = e.kind and r.id = e.id)),
		       (select count(*) from embedding_set_rows r where r.set_id = $1
		           and not exists (select 1 from embeddings e where e.kind = r.kind and e.id = r.id)),
		       (select count(*) from embedding_set_rows r join embeddings e on e.kind = r.kind and e.id = r.id
		         where r.set_id = $1 and (r.text_snapshot <> e.text_snapshot or r.content_hash <> e.content_hash
		                                  or r.covers is distinct from e.covers or r.project_key is distinct from e.project_key))`,
		set.ID).Scan(&missing, &extra, &differing); err != nil {
		t.Fatalf("compare the next set's rows with the embeddings store's: %v", err)
	}
	if missing+extra+differing != 0 {
		t.Errorf("the next set lacks %d of the embeddings store's rows, holds %d rows it does not, and %d of another text, hash, block list or project", missing, extra, differing)
	}

	var embeddedCurrent, embeddedNext, outside, notCurrent int
	var shortest, longest int
	var minNorm, maxNorm float64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from embeddings where embedding is not null),
		       count(*), count(*) filter (where not exists (
		         select 1 from embeddings e where e.kind = r.kind and e.id = r.id and e.embedding is not null)),
		       count(*) filter (where r.embedded_hash is distinct from r.content_hash),
		       coalesce(min(vector_dims(r.embedding)), 0), coalesce(max(vector_dims(r.embedding)), 0),
		       coalesce(min(vector_norm(r.embedding)), 0), coalesce(max(vector_norm(r.embedding)), 0)
		from embedding_set_rows r where r.set_id = $1 and r.embedding is not null`,
		set.ID).Scan(&embeddedCurrent, &embeddedNext, &outside, &notCurrent, &shortest, &longest, &minNorm, &maxNorm); err != nil {
		t.Fatalf("read the next set's vectors: %v", err)
	}
	if want := int(math.Round(0.5 * float64(embeddedCurrent))); embeddedNext != want || outside != 0 || notCurrent != 0 ||
		shortest != 1024 || longest != 1024 || minNorm < 0.999 || maxNorm > 1.001 {
		t.Errorf("the next set holds %d vectors (%d of rows with none in the embeddings store, %d not of their text), of %d to %d dimensions and norms %v to %v; want %d, half the embeddings store's %d, each current, of 1,024 dimensions and normalised",
			embeddedNext, outside, notCurrent, shortest, longest, minNorm, maxNorm, want, embeddedCurrent)
	}

	if indexed, err := vectorsets.Indexed(ctx, database, set); err != nil || !indexed {
		t.Errorf("the next set's indexes stand %t (%v), want every one valid", indexed, err)
	}
	var counted, rows, deltas, owed int64
	if err := database.Pool.QueryRow(ctx, `
		select (select coalesce(sum(items), 0) from embedding_set_counts where set_id = $1),
		       (select count(*) from embedding_set_rows where set_id = $1),
		       (select count(*) from embedding_set_count_deltas where set_id = $1),
		       (select count(*) from embedding_windows_owed where set_id = $1)`, set.ID).Scan(&counted, &rows, &deltas, &owed); err != nil {
		t.Fatalf("read the next set's counts: %v", err)
	}
	if counted != rows || deltas != 0 || owed != 0 {
		t.Errorf("the next set's counts hold %d items of its %d rows with %d deltas unfolded, and %d owners are owed; want its rows, folded, and none owed", counted, rows, deltas, owed)
	}

	var moves, lackingRecorded, lacking int64
	if err := database.Pool.QueryRow(ctx, `
		select count(*), coalesce(max(m.to_lacking), -1),
		       (select count(*) from embedding_set_rows r where r.set_id = $1 and r.text_snapshot ~ '[^[:space:]]' and not r.dead and r.embedding is null)
		from embedding_set_moves m join embedding_sets f on f.id = m.from_set_id and f.store = 'embeddings'
		where m.to_set_id = $1`, set.ID).Scan(&moves, &lackingRecorded, &lacking); err != nil {
		t.Fatalf("read the move to the next set: %v", err)
	}
	if moves != 1 || lackingRecorded != lacking {
		t.Errorf("%d moves from the embeddings store's set to the next set are recorded, the newest with %d rows lacking; want one, with the %d its rows lack", moves, lackingRecorded, lacking)
	}
	assertNoOwedWork(t, database, staleExcerptCounts)
}

// TestRunRefusesANextSetItCannotWrite holds the step's flags to their bounds: a size a set cannot
// hold, a share that is no share, a fill or a move with no next set, and any of them beside
// --plan, each refused by its flag's name before anything connects.
func TestRunRefusesANextSetItCannotWrite(t *testing.T) {
	t.Parallel()
	const url = "--database-url=postgres://seed@db.invalid/dispatch"
	for _, row := range []struct {
		args    []string
		refusal string
	}{
		{[]string{url, "--next-set-size", "2001"}, "--next-set-size must be 1 to 2000"},
		{[]string{url, "--next-set-size", "-1"}, "--next-set-size must be 1 to 2000"},
		{[]string{url, "--next-set-filled", "0.5"}, "--next-set-filled and --next-set-moved need --next-set-size"},
		{[]string{url, "--next-set-moved"}, "--next-set-filled and --next-set-moved need --next-set-size"},
		{[]string{url, "--next-set-size", "1024", "--next-set-filled", "1.5"}, "--next-set-filled must be a share from 0 to 1"},
		{[]string{url, "--next-set-size", "1024", "--next-set-filled", "NaN"}, "--next-set-filled must be a share from 0 to 1"},
		{[]string{"--plan", "--next-set-size", "1024"}, "--next-set-size cannot be used with --plan"},
		{[]string{"--plan", "--next-set-moved"}, "--next-set-moved cannot be used with --plan"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), row.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.refusal) {
			t.Errorf("run %v = %d, stdout %q, stderr %q; want 2 and the refusal %q", row.args, code, stdout.String(), stderr.String(), row.refusal)
		}
	}
}
