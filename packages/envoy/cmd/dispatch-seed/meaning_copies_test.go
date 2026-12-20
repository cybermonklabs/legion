package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// countPerRowCopies makes the store's per-row copy of a vector into meaning_vectors,
// meaning_vectors_sync (migration 20261212052520), which the trigger meaning_vectors_update runs
// for each vector written, count each of its calls in a table of the test's own, as the store's
// bulk removal tests count them (internal/dispatch/store/meaning_vectors_bulk_delete_test.go), and
// answers a read of the count.
func countPerRowCopies(t *testing.T, database *store.Store) func() int {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table public.seed_test_copy_calls (n integer)`); err != nil {
		t.Fatalf("create the count of the per-row copy's calls: %v", err)
	}
	var definition string
	if err := database.Pool.QueryRow(ctx,
		`select pg_get_functiondef('public.meaning_vectors_sync(text,text,text)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatalf("read meaning_vectors_sync: %v", err)
	}
	const entry = "begin\n  if p_kind"
	if !strings.Contains(definition, entry) {
		t.Fatalf("cannot count the calls of meaning_vectors_sync: its body does not begin %q", entry)
	}
	counted := strings.Replace(definition, entry, "begin\n  insert into public.seed_test_copy_calls values (1);\n  if p_kind", 1)
	if _, err := database.Pool.Exec(ctx, counted); err != nil {
		t.Fatalf("count the calls of meaning_vectors_sync: %v", err)
	}
	return func() int {
		t.Helper()
		var calls int
		if err := database.Pool.QueryRow(ctx, `select count(*) from public.seed_test_copy_calls`).Scan(&calls); err != nil {
			t.Fatalf("read the calls of meaning_vectors_sync: %v", err)
		}
		return calls
	}
}

// requirePerRowCopyEnabled fails t unless the trigger meaning_vectors_update stands on embeddings
// as migration 20261212052521 made it, enabled for every ordinary session (pg_trigger's 'O').
func requirePerRowCopyEnabled(t *testing.T, database *store.Store) {
	t.Helper()
	var enabled string
	if err := database.Pool.QueryRow(context.Background(), `select tgenabled::text from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname = 'meaning_vectors_update'`).Scan(&enabled); err != nil {
		t.Fatalf("read the trigger meaning_vectors_update: %v", err)
	}
	if enabled != "O" {
		t.Fatalf("the trigger meaning_vectors_update is in state %q after the seed; want %q, enabled as its migration made it", enabled, "O")
	}
}

// vectorsAndCopies answers how many rows of embeddings hold a vector and how many rows
// meaning_vectors holds.
func vectorsAndCopies(t *testing.T, database *store.Store) (vectors, copies int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select
		(select count(*) from embeddings where embedding is not null),
		(select count(*) from meaning_vectors)`).Scan(&vectors, &copies); err != nil {
		t.Fatalf("count the vectors and their copies: %v", err)
	}
	return vectors, copies
}

// The seed copies its vectors into meaning_vectors a batch at a time, in one statement, rather
// than through the trigger meaning_vectors_update, which runs the per-row copy
// meaning_vectors_sync once for each vector and plans each of that function's statements again on
// each call (plan_cache_mode = force_custom_plan): at scale 0.05 the vector step took 1m43.8s
// through it and takes 13.1s without it (writeEmbeddings). The seed runs that copy no time, leaves
// nothing of the copies for a server to redo, and leaves the trigger enabled behind it: a vector
// written after the seed, as the embedding queue writes one, runs it once and replaces the row's
// copy.
func TestSeedWritesItsVectorsWithoutThePerRowCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	calls := countPerRowCopies(t, database)
	if _, err := seed(ctx, database, newSizes(minScale), io.Discard); err != nil {
		t.Fatal(err)
	}
	vectors, copies := vectorsAndCopies(t, database)
	if vectors == 0 || copies != vectors {
		t.Fatalf("after the seed: %d vectors and %d copies; want as many copies as vectors, some", vectors, copies)
	}
	if n := calls(); n != 0 {
		t.Fatalf("the seed ran the per-row copy %d times for its %d vectors; want none", n, vectors)
	}
	// Nothing of the copies is left for a server to redo: its fill reads done, no owner repair is
	// queued, and the default partition, whose rows a partition pass would move, holds none.
	var filled bool
	var repairs, unplaced int
	if err := database.Pool.QueryRow(ctx, `select
		(select done and not paused from meaning_vectors_fill where singleton),
		(select count(*) from meaning_vectors_owner_repairs),
		(select count(*) from meaning_vectors_default)`).Scan(&filled, &repairs, &unplaced); err != nil {
		t.Fatal(err)
	}
	if !filled || repairs != 0 || unplaced != 0 {
		t.Fatalf("after the seed: fill done and not paused %t, %d owner repairs queued, %d copies in the default partition; want true, none and none", filled, repairs, unplaced)
	}
	requirePerRowCopyEnabled(t, database)

	// A vector written after the seed goes through the trigger and replaces its row's copy.
	var kind, id string
	if err := database.Pool.QueryRow(ctx, `select kind, id from meaning_vectors order by kind, id limit 1`).Scan(&kind, &id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update embeddings set embedding = array_fill(0.025::real, array[1536])::vector
		where kind = $1 and id = $2`, kind, id); err != nil {
		t.Fatal(err)
	}
	var replaced bool
	if err := database.Pool.QueryRow(ctx, `select v.embedding = array_fill(0.025::real, array[1536])::vector::halfvec(1536)
		from meaning_vectors v where v.kind = $1 and v.id = $2`, kind, id).Scan(&replaced); err != nil {
		t.Fatalf("read the copy of %s %s: %v", kind, id, err)
	}
	if n := calls(); n != 1 || !replaced {
		t.Fatalf("a vector written after the seed ran the per-row copy %d times and replaced its copy: %t; want once, and replaced", n, replaced)
	}
}

// meaningCopies is every row of meaning_vectors in key order, each as the partition that holds it
// and the row as JSON, every column in it, then every queued owner repair.
func meaningCopies(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select * from (
		  select tableoid::regclass::text || ' ' || to_jsonb(v)::text
		    from meaning_vectors v order by project_key, kind, id) copies
		union all
		select * from (
		  select 'repair ' || kind || ' ' || owner_id
		    from meaning_vectors_owner_repairs order by kind, owner_id) repairs`)
	if err != nil {
		t.Fatalf("read meaning_vectors: %v", err)
	}
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("read meaning_vectors: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read meaning_vectors: %v", err)
	}
	return lines
}

// The copies the seed writes a batch at a time are, column for column, the ones the trigger
// meaning_vectors_update writes a vector at a time. The control is a second database in which that
// trigger stands under another name, its definition otherwise unchanged: the seed finds no
// meaning_vectors_update there, so it writes each vector with the trigger firing, and each copy is
// the per-row copy's (the control counts its calls). The two seeds draw the same rows, so every
// row of meaning_vectors, every column and the partition holding it, and every queued owner
// repair must be the same in both.
func TestSeedCopiesItsVectorsAsThePerRowCopyDoes(t *testing.T) {
	t.Parallel()
	batched, control := storetest.Open(t), storetest.Open(t)
	ctx := context.Background()
	var trigger string
	if err := control.Pool.QueryRow(ctx, `select pg_get_triggerdef(oid) from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname = 'meaning_vectors_update'`).Scan(&trigger); err != nil {
		t.Fatalf("read the trigger meaning_vectors_update: %v", err)
	}
	renamed := strings.Replace(trigger, "CREATE TRIGGER meaning_vectors_update ", "CREATE TRIGGER meaning_vectors_update_control ", 1)
	if renamed == trigger {
		t.Fatalf("cannot rename the trigger in %q", trigger)
	}
	if _, err := control.Pool.Exec(ctx, `drop trigger meaning_vectors_update on public.embeddings`); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Pool.Exec(ctx, renamed); err != nil {
		t.Fatalf("create the control's trigger: %v", err)
	}
	batchedCalls, controlCalls := countPerRowCopies(t, batched), countPerRowCopies(t, control)
	seedAtOnce(t, minScale, batched, control)
	vectors, _ := vectorsAndCopies(t, control)
	if n := controlCalls(); n != vectors || n == 0 {
		t.Fatalf("the control ran the per-row copy %d times for its %d vectors; want once for each, so that its copies are the trigger's", n, vectors)
	}
	if n := batchedCalls(); n != 0 {
		t.Fatalf("the seed ran the per-row copy %d times; want none, so that its copies are the batch statement's", n)
	}
	want, got := meaningCopies(t, control), meaningCopies(t, batched)
	if len(want) == 0 {
		t.Fatal("the control holds no copy to compare")
	}
	if !slices.Equal(got, want) {
		for index := range max(len(got), len(want)) {
			var g, w string
			if index < len(got) {
				g = got[index]
			}
			if index < len(want) {
				w = want[index]
			}
			if g != w {
				// A line holds a 1,536-dimension vector, so it is quoted from a little before
				// the first byte the two lines differ in.
				at := 0
				for at < min(len(g), len(w)) && g[at] == w[at] {
					at++
				}
				from := max(at-80, 0)
				t.Fatalf("meaning_vectors differs from the per-row copy's at line %d of %d (want %d lines), from byte %d:\n got  …%.240s\n want …%.240s",
					index+1, len(got), len(want), at, g[from:], w[from:])
			}
		}
	}
	t.Logf("%d lines of meaning_vectors and its owner repairs are the per-row copy's", len(want))
}

// A batch that fails rolls back with its turn-off of the trigger, so the trigger stands enabled
// after a seed that failed in its vector step, and every vector the seed committed before the
// failure has its copy. The failure is a check of the test's own on meaning_vectors that refuses
// a message window's copy. The message windows are embedded last (embeddedRows), and at scale
// 0.001 more than embeddingBatch vectors come before the first of them, so the first batch
// commits and a later one fails.
func TestSeedThatFailsInItsVectorsLeavesThePerRowCopyEnabled(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const check = "seed_test_refuses_message_copies"
	if _, err := database.Pool.Exec(ctx,
		`alter table public.meaning_vectors add constraint `+check+` check (kind <> 'message_block')`); err != nil {
		t.Fatal(err)
	}
	if _, err := seed(ctx, database, newSizes(0.001), io.Discard); err == nil || !strings.Contains(err.Error(), check) {
		t.Fatalf("the seed answered %v; want its vector step refused by %s", err, check)
	}
	requirePerRowCopyEnabled(t, database)
	vectors, copies := vectorsAndCopies(t, database)
	if vectors < embeddingBatch || copies != vectors {
		t.Fatalf("after the failed batch: %d vectors and %d copies; want the first batch's %d or more, each with its copy", vectors, copies, embeddingBatch)
	}
}
