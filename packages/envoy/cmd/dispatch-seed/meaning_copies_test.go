package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// countPerRowCopies makes the store's per-row copy of a vector into meaning_vectors,
// meaning_vectors_sync (migration 20261212052520), which the triggers meaning_vectors_insert and
// meaning_vectors_update run for each vector written, count each of its calls in a table of the test's own, as the store's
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

// countCopyStatements makes each insert statement into meaning_vectors count itself in a table of
// the test's own, through a statement trigger of the test's own on the partitioned table, and
// answers a read of the count. A statement trigger fires once for each statement, however many
// rows the statement writes, so the count is of statements, not rows: meaning_vectors_sync makes
// one for each vector it copies, and the seed one for each batch (meaningVectorCopies).
func countCopyStatements(t *testing.T, database *store.Store) func() int {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.seed_test_copy_statements (n integer);
		create function public.seed_test_count_copy_statement() returns trigger language plpgsql as $$
		begin
		  insert into public.seed_test_copy_statements values (1);
		  return null;
		end $$;
		create trigger seed_test_count_copy_statement after insert on public.meaning_vectors
		  for each statement execute function public.seed_test_count_copy_statement()`); err != nil {
		t.Fatalf("count the insert statements into meaning_vectors: %v", err)
	}
	return func() int {
		t.Helper()
		var statements int
		if err := database.Pool.QueryRow(ctx, `select count(*) from public.seed_test_copy_statements`).Scan(&statements); err != nil {
			t.Fatalf("read the insert statements into meaning_vectors: %v", err)
		}
		return statements
	}
}

// deleteCommentAsWritten makes the comment id a deleted one from the moment the seed writes it: a
// trigger of the test's own sets the row's deleted_at and deleted_by as it goes in, and the seed
// writes the comment's windows as it writes any comment's. meaning_vectors_owner finds no owner for
// a window of a deleted comment, so a vector the seed writes on one is a vector whose owner does
// not resolve: meaning_vectors_sync writes it no copy and queues its owner's repair.
func deleteCommentAsWritten(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.seed_test_deleted_comments (id uuid primary key);
		create function public.seed_test_delete_comment() returns trigger language plpgsql as $$
		begin
		  if exists (select 1 from public.seed_test_deleted_comments d where d.id = new.id) then
		    new.deleted_at := new.created_at;
		    new.deleted_by := '{"kind": "user", "id": "seed-test"}';
		  end if;
		  return new;
		end $$;
		create trigger seed_test_delete_comment before insert on public.comments
		  for each row execute function public.seed_test_delete_comment()`); err != nil {
		t.Fatalf("delete comments as the seed writes them: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.seed_test_deleted_comments values ($1::uuid)`, id); err != nil {
		t.Fatalf("delete comment %s as the seed writes it: %v", id, err)
	}
}

// ownedRepairs answers how many queued owner repairs name an owner meaning_vectors_owner finds,
// probed as meaning_vectors_repair_owner probes it: an issue by its key, any other owner by the
// key its windows' ids begin with. Such a repair is work a server's repair pass would redo.
func ownedRepairs(t *testing.T, database *store.Store) int {
	t.Helper()
	var repairs int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from meaning_vectors_owner_repairs r
		 where exists (select 1 from meaning_vectors_owner(r.kind,
		   case when r.kind = 'issue' then r.owner_id else r.owner_id || '#' end))`).Scan(&repairs); err != nil {
		t.Fatalf("count the owner repairs of owners that resolve: %v", err)
	}
	return repairs
}

// defaultCopies is every row of the default partition of meaning_vectors in key order, each as
// JSON, every column in it.
func defaultCopies(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select to_jsonb(v)::text from meaning_vectors_default v order by project_key, kind, id`)
	if err != nil {
		t.Fatalf("read the default partition of meaning_vectors: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the default partition of meaning_vectors: %v", err)
	}
	return lines
}

// copyScale is the scale the seeds of these tests run at: more vectors than embeddingBatch, so
// the vector step writes them in more than one batch, and a later batch that does not do as the
// first does fails them. At minScale the step writes 29 vectors, one batch.
const copyScale = 0.001

// requirePerRowCopyEnabled fails t unless the triggers meaning_vectors_insert and
// meaning_vectors_update stand on embeddings as migration 20261212052521 made them, enabled for
// every ordinary session (pg_trigger's 'O'): the seed turns both off for each batch.
func requirePerRowCopyEnabled(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select tgname::text, tgenabled::text from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname in ('meaning_vectors_insert', 'meaning_vectors_update')
		order by tgname`)
	if err != nil {
		t.Fatalf("read the triggers meaning_vectors_insert and meaning_vectors_update: %v", err)
	}
	var states []string
	var name, enabled string
	if _, err := pgx.ForEachRow(rows, []any{&name, &enabled}, func() error {
		states = append(states, name+" "+enabled)
		return nil
	}); err != nil {
		t.Fatalf("read the triggers meaning_vectors_insert and meaning_vectors_update: %v", err)
	}
	if want := []string{"meaning_vectors_insert O", "meaning_vectors_update O"}; !slices.Equal(states, want) {
		t.Fatalf("after the seed the triggers stand %q; want %q, enabled as their migration made them", states, want)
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
// than through the triggers meaning_vectors_insert and meaning_vectors_update, which run the per-row copy
// meaning_vectors_sync once for each vector and plan each of that function's statements again on
// each call (plan_cache_mode = force_custom_plan): at scale 0.05 the vector step took 1m43.8s
// through it and 13.1s with this copy's first form (writeEmbeddings). The seed writes more than
// one batch here (copyScale). It runs that copy no time in any batch, makes one insert into
// meaning_vectors for each batch, leaves nothing of the copies for a server to redo, and leaves
// the triggers enabled behind it: a vector written after the seed, as the embedding queue writes
// one, runs the copy once and replaces the row's copy, in one insert the count sees.
func TestSeedWritesItsVectorsWithoutThePerRowCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	calls, statements := countPerRowCopies(t, database), countCopyStatements(t, database)
	if _, err := seed(ctx, database, newSizes(copyScale), io.Discard); err != nil {
		t.Fatal(err)
	}
	vectors, copies := vectorsAndCopies(t, database)
	if vectors <= embeddingBatch || copies != vectors {
		t.Fatalf("after the seed: %d vectors and %d copies; want more than one batch of %d vectors, each with its copy", vectors, copies, embeddingBatch)
	}
	if n := calls(); n != 0 {
		t.Fatalf("the seed ran the per-row copy %d times for its %d vectors; want none", n, vectors)
	}
	batches := (vectors + embeddingBatch - 1) / embeddingBatch
	if n := statements(); n != batches {
		t.Fatalf("the seed copied its %d vectors in %d insert statements into meaning_vectors; want one for each of its %d batches of up to %d", vectors, n, batches, embeddingBatch)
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
	if n := statements() - batches; n != 1 {
		t.Fatalf("a vector written after the seed made %d insert statements into meaning_vectors; want one, the per-row copy's", n)
	}
}

// meaningCopies is every row of meaning_vectors in key order, each as the partition that holds it
// and the row as JSON, every column in it, then every queued owner repair by kind and owner key,
// duplicates kept. The order is the outer statement's, since an ORDER BY inside an operand of a
// UNION ALL binds no order to what the union answers.
func meaningCopies(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select line from (
		  select 0 as part, project_key as k1, kind as k2, id as k3,
		         tableoid::regclass::text || ' ' || to_jsonb(v)::text as line
		    from meaning_vectors v
		  union all
		  select 1, '', kind, owner_id, 'repair ' || kind || ' ' || owner_id
		    from meaning_vectors_owner_repairs) lines
		 order by part, k1, k2, k3, line`)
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
// meaning_vectors_update writes a vector at a time, and so are the owner repairs it queues. The
// control is a second database in which that trigger stands under another name, its definition
// otherwise unchanged: the seed finds no meaning_vectors_update there, so it writes each vector
// with the trigger firing, and each copy is the per-row copy's (the control counts its calls).
// The two seeds draw the same rows, more than one batch of them (copyScale), so every row of
// meaning_vectors, every column and the partition holding it, and every queued owner repair must
// be the same in both. In both, the first comment the seed embeds a window of is deleted as it is
// written (deleteCommentAsWritten), so one vector of the seed has an owner meaning_vectors_owner
// does not find: the per-row copy writes it no copy and queues its owner's repair, and the seed
// must do the same.
//
// After the whole seed, the vector step leaves nothing owed that the control does not: no owner
// repair queued for an owner that resolves, and in the default partition, whose rows a server's
// partition pass would move, only the control's rows.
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
	sizes := newSizes(copyScale)
	deleted := newPlan(sizes, newLegionPlan(sizes)).comments[0].ID
	deleteCommentAsWritten(t, batched, deleted)
	deleteCommentAsWritten(t, control, deleted)
	batchedCalls, controlCalls := countPerRowCopies(t, batched), countPerRowCopies(t, control)
	seedAtOnce(t, copyScale, batched, control)
	vectors, _ := vectorsAndCopies(t, control)
	if vectors <= embeddingBatch {
		t.Fatalf("the control holds %d vectors; want more than one batch of %d", vectors, embeddingBatch)
	}
	if n := controlCalls(); n != vectors {
		t.Fatalf("the control ran the per-row copy %d times for its %d vectors; want once for each, so that its copies are the trigger's", n, vectors)
	}
	if n := batchedCalls(); n != 0 {
		t.Fatalf("the seed ran the per-row copy %d times; want none, so that its copies are the batch statement's", n)
	}
	if n := ownedRepairs(t, batched); n != 0 {
		t.Fatalf("after the seed %d owner repairs are queued for owners meaning_vectors_owner finds; want none", n)
	}
	if got, want := defaultCopies(t, batched), defaultCopies(t, control); !slices.Equal(got, want) {
		t.Fatalf("after the seed the default partition of meaning_vectors holds %d rows; want the control's %d, the same rows", len(got), len(want))
	}
	want, got := meaningCopies(t, control), meaningCopies(t, batched)
	if repair := "repair comment_block comment/" + deleted; !slices.Contains(want, repair) {
		t.Fatalf("the control queued no %q, so no vector of the seed had an owner that does not resolve", repair)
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
// a message window's copy. The message windows are embedded last (embeddedRows), and at copyScale
// more than embeddingBatch vectors come before the first of them, so the first batch commits and a
// later one fails.
func TestSeedThatFailsInItsVectorsLeavesThePerRowCopyEnabled(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const check = "seed_test_refuses_message_copies"
	if _, err := database.Pool.Exec(ctx,
		`alter table public.meaning_vectors add constraint `+check+` check (kind <> 'message_block')`); err != nil {
		t.Fatal(err)
	}
	if _, err := seed(ctx, database, newSizes(copyScale), io.Discard); err == nil || !strings.Contains(err.Error(), check) {
		t.Fatalf("the seed answered %v; want its vector step refused by %s", err, check)
	}
	requirePerRowCopyEnabled(t, database)
	vectors, copies := vectorsAndCopies(t, database)
	if vectors < embeddingBatch || copies != vectors {
		t.Fatalf("after the failed batch: %d vectors and %d copies; want the first batch's %d or more, each with its copy", vectors, copies, embeddingBatch)
	}
}

// unownedVectors are one vector of each kind meaning_vectors_sync copies, each naming an owner no
// row holds (an issue key no issue has, a window of a document, a comment, a message or an ask
// that does not exist), and one of a kind it copies none of. meaning_vectors_owner finds no owner
// for any of them, so the per-row copy writes none of them a copy, queues the owner repair of each
// of the five kinds, by the issue's key or the owner key the window's id begins with, and returns
// at once for the sixth.
var unownedVectors = []struct{ kind, id string }{
	{"issue", "SEEDNOOWNER-1"},
	{"document_block", "00000000-0000-4000-8000-000000000001#b1"},
	{"comment_block", "comment/00000000-0000-4000-8000-000000000002#b1"},
	{"message_block", "message/00000000-0000-4000-8000-000000000003#b1"},
	{"ask_part", "ask/00000000-0000-4000-8000-000000000004#b1"},
	{"comment", "00000000-0000-4000-8000-000000000005"},
}

// For a vector whose owner does not resolve, the batch copy queues the owner repair the per-row
// copy queues, for each of the five kinds meaning_vectors_sync copies, and none for a kind it
// copies none of. The seed's own fixture (TestSeedCopiesItsVectorsAsThePerRowCopyDoes) makes an
// owner of one kind unresolvable, so it cannot tell a batch copy that forgets another kind from
// one that does not. Here each of unownedVectors is written twice over one database, in a
// transaction rolled back each time: once by the update the seed makes, with meaning_vectors_update
// running the per-row copy for each row, and once as the seed's batch writes it, with the trigger
// turned off and meaningVectorCopies run over the rows. Both must leave the same owner repairs, by
// kind and owner key, duplicates kept, and no copy. The control is the per-row write itself: it
// must queue one repair for each of the five kinds, or the fixture reaches fewer kinds than it
// says.
func TestTheBatchCopyQueuesTheRepairsThePerRowCopyQueues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	kinds := make([]string, len(unownedVectors))
	ids := make([]string, len(unownedVectors))
	for i, vector := range unownedVectors {
		kinds[i], ids[i] = vector.kind, vector.id
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash)
		select kind, id, 'a vector of no owner', md5(id) from unnest($1::text[], $2::text[]) as v (kind, id)`,
		kinds, ids); err != nil {
		t.Fatalf("write the rows of the vectors of no owner: %v", err)
	}
	write := func(batched bool) (repairs []string, copies int) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if batched {
			if _, err := tx.Exec(ctx, `alter table public.embeddings disable trigger meaning_vectors_update`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, `
			update embeddings e set embedding = array_fill(0.01::real, array[1536])::vector, model = 'seed-test'
			  from unnest($1::text[], $2::text[]) as v (kind, id)
			 where e.kind = v.kind and e.id = v.id`, kinds, ids); err != nil {
			t.Fatalf("write the vectors of no owner: %v", err)
		}
		if batched {
			if _, err := tx.Exec(ctx, meaningVectorCopies, kinds, ids); err != nil {
				t.Fatalf("copy the vectors of no owner as the seed does: %v", err)
			}
			if _, err := tx.Exec(ctx, `alter table public.embeddings enable trigger meaning_vectors_update`); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := tx.Query(ctx, `select kind || ' ' || owner_id from meaning_vectors_owner_repairs order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		if repairs, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
			t.Fatal(err)
		}
		return repairs, copies
	}
	want, wantCopies := write(false)
	got, gotCopies := write(true)
	queued := map[string]bool{}
	for _, repair := range want {
		kind, _, _ := strings.Cut(repair, " ")
		queued[kind] = true
	}
	for _, vector := range unownedVectors[:5] {
		if !queued[vector.kind] {
			t.Fatalf("the per-row copy queued no repair for the %s of no owner, so the fixture does not reach that kind: %q", vector.kind, want)
		}
	}
	if queued["comment"] {
		t.Fatalf("the per-row copy queued a repair for a kind it copies none of: %q", want)
	}
	if wantCopies != 0 || gotCopies != 0 {
		t.Fatalf("the vectors of no owner left %d copies through the per-row copy and %d through the batch; want none", wantCopies, gotCopies)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the batch copy queued the owner repairs\n  %q\nwhere the per-row copy queues\n  %q", got, want)
	}
	t.Logf("both copies queued %q and wrote no copy", want)
}

// afterSteps is a writer a seed prints its progress to (seedRun.out) that runs a hook at the end
// of a step of seedRun.do: as the seed prints the line "<step>: done in …" that ends the step, it
// runs the hook named for that step, before the next step starts, and records the step. The steps
// of a seed run one after another, and the seed prints each line in one Write.
type afterSteps struct {
	hooks map[string]func()
	ran   []string
}

func (a *afterSteps) Write(line []byte) (int, error) {
	if step, _, ended := strings.Cut(string(line), ": done in "); ended {
		if hook, ok := a.hooks[step]; ok {
			a.ran = append(a.ran, step)
			hook()
		}
	}
	return len(line), nil
}

// copyKinds matches the list of the kinds meaningVectorCopies tests, the five meaning_vectors_sync
// copies, wherever the statement tests it, so the control tests the statement's own list.
var copyKinds = regexp.MustCompile(`\bkind in (\('[^)]*\))`)

// keyedByKindAndID matches an index condition that keys both columns of embeddings_pkey, as a
// probe of one row of the batch spells it: `((kind = k.kind) AND (id = k.id))`.
var keyedByKindAndID = [2]*regexp.Regexp{regexp.MustCompile(`\(kind = `), regexp.MustCompile(`\(id = `)}

// requireEmbeddingsProbedByTheBatch fails tb unless plan, one "Plan" node of EXPLAIN (ANALYZE,
// FORMAT JSON), reads embeddings, and reads it only by probes of embeddings_pkey keyed on both its
// columns by a row of the batch: each read of embeddings an index scan or index-only scan of
// embeddings_pkey, or a bitmap heap scan whose bitmap is one bitmap index scan of it, whose index
// condition names kind and id, and the batch's arrays (the function scan of unnest) read once. A
// read of any other index, a scan of embeddings_pkey whose condition keys kind alone or nothing and
// leaves the rest to a filter or a join filter, a sequential scan, and a batch read again for each
// row of what drives it all fail, each named with its condition, as does a plan that reads
// embeddings nowhere, which says nothing of how the statement reads it.
func requireEmbeddingsProbedByTheBatch(tb testing.TB, subject string, plan json.RawMessage) {
	tb.Helper()
	var reads int
	var astray []string
	bitmaps := explaintest.BitmapHeapScans(tb, plan, "embeddings")
	for _, node := range explaintest.Nodes(tb, plan) {
		switch {
		case node.Type == "Function Scan" && (node.FunctionName == "" || node.FunctionName == "unnest"):
			if node.Loops > 1 {
				astray = append(astray, fmt.Sprintf("%s ran %.0f times: the batch is read again for each row of what drives it", node, node.Loops))
			}
		case node.Relation == "embeddings" && node.Type != "ModifyTable":
			reads++
			index, cond := node.Index, node.IndexCond
			probe := node.Type == "Index Scan" || node.Type == "Index Only Scan"
			if node.Type == "Bitmap Heap Scan" && len(bitmaps) > 0 {
				scan := bitmaps[0]
				bitmaps = bitmaps[1:]
				if probe = scan.Bitmap.Type == "Bitmap Index Scan" && len(scan.BitmapIndexScans) == 1; probe {
					index, cond = scan.BitmapIndexScans[0].Index, scan.BitmapIndexScans[0].IndexCond
				}
			}
			if !probe || index != "embeddings_pkey" || !keyedByKindAndID[0].MatchString(cond) || !keyedByKindAndID[1].MatchString(cond) {
				astray = append(astray, fmt.Sprintf("%s under %q", node, cond))
			}
		}
	}
	switch {
	case reads == 0:
		tb.Errorf("%s reads embeddings nowhere:\n%s", subject, explaintest.Outline(tb, plan))
	case len(astray) > 0:
		tb.Errorf("%s reads embeddings other than by a probe of embeddings_pkey keyed on kind and id by a row of the batch: %s\n%s",
			subject, strings.Join(astray, "; "), explaintest.Outline(tb, plan))
	}
}

// readsEmbeddingsThrough reports whether plan reads embeddings through index anywhere, a bitmap
// index scan of it included (explaintest.ScanReads).
func readsEmbeddingsThrough(tb testing.TB, plan json.RawMessage, index string) bool {
	tb.Helper()
	for _, read := range explaintest.ScanReads(tb, plan) {
		if read.Relation == "embeddings" && read.Node.Index == index {
			return true
		}
	}
	return false
}

// The seed's copy of a batch reads the batch's rows of embeddings by probes of embeddings_pkey on
// the statement's generic plan, with embedding's column statistics as they stood before the vector
// step's first vector, in which every row's embedding is null. PostgreSQL may move a prepared
// statement to its generic plan after five executions; in a measured run of the scale 0.05 seed's
// 72 batches it had (pg_prepared_statements: 74 generic plans, 5 custom). Those statistics price
// the partial index embeddings_vector_model at one row while it holds every vector the step has
// written so far. A read of embeddings whose conditions imply that index's predicate, the five
// kinds tested beside embedding is not null, takes the index on the outer side of a nested loop
// over the batch, and so reads every vector written so far again for each batch
// (meaningVectorCopies says what that cost). The seeds of the tests above write two batches, which
// do not reach the generic plan, and passed on that statement. This test forces the generic plan
// rather than measuring when the seed takes it.
//
// The seed runs whole here, at copyScale, with autovacuum off on embeddings, and with a hook at
// the end of two of its steps (afterSteps). At the end of the owed work, the step before the
// vectors, embeddings is analyzed, so its statistics stand as they do when autovacuum analyzes
// the table while a longer seed's earlier steps write its rows. At the end of the vector step,
// before the seed's vacuum (analyze) brings the statistics up to date, the copy of the step's last
// batch, with the arguments the seed binds, is prepared, run under plan_cache_mode =
// force_generic_plan and rolled back (explaintest.ExplainBuffered). By then the step has rebuilt
// the HNSW indexes, which refreshes the table's page and row counts, so the plan is read with
// embedding's column statistics from before the first vector, not with every statistic of that
// moment; the null_frac check pins the column statistics, the part the regression turns on. Every
// read of embeddings in the plan must be a probe of embeddings_pkey keyed on kind and id by a row
// of the batch (requireEmbeddingsProbedByTheBatch).
//
// Control: the statement with its five kinds tested on embeddings as well, as the statement first
// tested them, explained the same way under the same statistics. It must read embeddings through
// embeddings_vector_model, so it is the regression and not some other plan, and it must fail the
// check. Both are checked before the plan under test. The kinds are added after the conditions the
// read of embeddings tests, so the control is a statement other than the one under test whatever
// that one tests.
func TestTheBatchCopyReadsEmbeddingsByItsKeyOnTheGenericPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `alter table public.embeddings set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("turn autovacuum off on embeddings: %v", err)
	}
	kinds := copyKinds.FindStringSubmatch(meaningVectorCopies)
	if kinds == nil {
		t.Fatalf("meaningVectorCopies tests no list of kinds %s matches:\n%s", copyKinds, meaningVectorCopies)
	}
	kindsOnEmbeddings := explaintest.Spliced(t, meaningVectorCopies, explaintest.Part{
		Name:   "the kinds tested on embeddings",
		Opens:  "where e.embedding is not null and e.model is not null",
		Closes: "\n",
		Text:   "where e.embedding is not null and e.model is not null\n\t     and e.kind in " + kinds[1],
	})
	sizes := newSizes(copyScale)
	var plan, control json.RawMessage
	var rowKinds, ids []string
	steps := &afterSteps{hooks: map[string]func(){
		"owed work": func() {
			if _, err := database.Pool.Exec(ctx, `analyze public.embeddings`); err != nil {
				t.Fatalf("analyze embeddings before the vector step: %v", err)
			}
			// The rows the vector step writes, read before it: each of its batches deletes its
			// windows from embedding_queue, where embeddedRows reads them.
			run := &seedRun{database: database, sizes: sizes, plan: newPlan(sizes, newLegionPlan(sizes))}
			var err error
			if rowKinds, ids, err = run.embeddedRows(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"embeddings": func() {
			var nulls float64
			if err := database.Pool.QueryRow(ctx, `select null_frac::float8 from pg_stats
				where schemaname = 'public' and tablename = 'embeddings' and attname = 'embedding'`).Scan(&nulls); err != nil {
				t.Fatalf("read the statistics of embeddings.embedding after the vector step: %v", err)
			}
			if nulls != 1 {
				t.Fatalf("after the vector step the statistics of embeddings hold embedding null in a fraction %g of rows; want 1, as they stood before its first vector", nulls)
			}
			last := (len(ids) - 1) / embeddingBatch * embeddingBatch
			arguments := []any{rowKinds[last:], ids[last:]}
			plan = explaintest.ExplainBuffered(t, ctx, database.Pool,
				explaintest.Statement{SQL: meaningVectorCopies, Args: arguments}, "force_generic_plan", "json")
			control = explaintest.ExplainBuffered(t, ctx, database.Pool,
				explaintest.Statement{SQL: kindsOnEmbeddings, Args: arguments}, "force_generic_plan", "json")
		},
	}}
	if _, err := seed(ctx, database, sizes, steps); err != nil {
		t.Fatal(err)
	}
	if want := []string{"owed work", "embeddings"}; !slices.Equal(steps.ran, want) {
		t.Fatalf("the seed ran the hooks at the ends of the steps %q; want %q, in that order, so that the copy is planned under the statistics from before the vector step", steps.ran, want)
	}
	if !readsEmbeddingsThrough(t, control, "embeddings_vector_model") {
		t.Fatalf("the control, the batch copy with its kinds tested on embeddings, reads embeddings through no embeddings_vector_model, so it is not the regression the check is for:\n%s",
			explaintest.Outline(t, control))
	}
	explaintest.RequireControlFails(t, "the batch copy with its kinds tested on embeddings, on the generic plan", "the control",
		"a probe of embeddings_pkey by the batch from a read through an index the statistics price at one row", control,
		func(tb testing.TB) {
			requireEmbeddingsProbedByTheBatch(tb, "the batch copy with its kinds tested on embeddings, on the generic plan", control)
		})
	requireEmbeddingsProbedByTheBatch(t, "the batch copy's generic plan", plan)
	explaintest.LogPlan(t, "the batch copy's generic plan", plan)
}
