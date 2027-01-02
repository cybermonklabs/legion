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

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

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

const copyScale = 0.001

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

func requireUpkeepTriggersEnabled(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select c.relname::text || '.' || t.tgname::text || ' ' || t.tgenabled::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relname in ('embeddings', 'embedding_queue') and t.tgname ~ '^search_upkeep_(embeddings|embedding_queue)_'
		order by 1`)
	if err != nil {
		t.Fatalf("read the search upkeep triggers: %v", err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the search upkeep triggers: %v", err)
	}
	if len(states) != 8 || slices.ContainsFunc(states, func(state string) bool { return !strings.HasSuffix(state, " O") }) {
		t.Fatalf("after the seed the search upkeep triggers stand %q; want all eight enabled, as their migrations made them", states)
	}
}

func vectorsAndCopies(t *testing.T, database *store.Store) (vectors, copies int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select
		(select count(*) from embeddings where embedding is not null),
		(select count(*) from meaning_vectors)`).Scan(&vectors, &copies); err != nil {
		t.Fatalf("count the vectors and their copies: %v", err)
	}
	return vectors, copies
}

func TestSeedWritesItsVectorsWithoutThePerRowCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	calls, statements := countPerRowCopies(t, database), countCopyStatements(t, database)
	if _, err := seed(ctx, seedStoreOf(t, database), newSizes(copyScale), io.Discard); err != nil {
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

	var kind, id string
	if err := database.Pool.QueryRow(ctx, `select kind, id from meaning_vectors order by kind, id limit 1`).Scan(&kind, &id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.025::real, array[1536])::vector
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

func TestSeedThatFailsInItsVectorsLeavesThePerRowCopyEnabled(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const check = "seed_test_refuses_a_thread_post_copy"
	sizes := newSizes(copyScale)
	refused := refs.ItemComment.WindowOwnerKey(newPlan(sizes, newLegionPlan(sizes)).messages[0].ID) + "#b1"
	if _, err := database.Pool.Exec(ctx,
		`alter table public.meaning_vectors add constraint `+check+` check (id <> `+store.QuoteLiteral(refused)+`)`); err != nil {
		t.Fatal(err)
	}
	if _, err := seed(ctx, seedStoreOf(t, database), newSizes(copyScale), io.Discard); err == nil || !strings.Contains(err.Error(), check) {
		t.Fatalf("the seed answered %v; want its vector step refused by %s", err, check)
	}
	requirePerRowCopyEnabled(t, database)
	requireUpkeepTriggersEnabled(t, database)
	vectors, copies := vectorsAndCopies(t, database)
	if vectors < embeddingBatch || copies != vectors {
		t.Fatalf("after the failed batch: %d vectors and %d copies; want the first batch's %d or more, each with its copy", vectors, copies, embeddingBatch)
	}
}

var unownedVectors = []struct{ kind, id string }{
	{"issue", "SEEDNOOWNER-1"},
	{"document_block", "00000000-0000-4000-8000-000000000001#b1"},
	{"comment_block", "comment/00000000-0000-4000-8000-000000000002#b1"},
	{"message_block", "message/00000000-0000-4000-8000-000000000003#b1"},
	{"ask_part", "ask/00000000-0000-4000-8000-000000000004#b1"},
	{"comment", "00000000-0000-4000-8000-000000000005"},
}

func TestTheBatchCopyQueuesTheRepairsThePerRowCopyQueues(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		present bool
	}{{"rows that the batch inserts", false}, {"rows that the batch updates", true}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			requireSameOwnerRepairs(t, storetest.Open(t), form.present)
		})
	}
}

func requireSameOwnerRepairs(t *testing.T, database *store.Store, present bool) {
	t.Helper()
	ctx := context.Background()
	kinds := make([]string, len(unownedVectors))
	ids := make([]string, len(unownedVectors))
	for i, vector := range unownedVectors {
		kinds[i], ids[i] = vector.kind, vector.id
	}
	if present {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash)
			select kind, id, 'a vector of no owner', md5(id) from unnest($1::text[], $2::text[]) as v (kind, id)`,
			kinds, ids); err != nil {
			t.Fatalf("write the rows of the vectors of no owner: %v", err)
		}
	}
	write := func(batched bool) (repairs []string, copies int) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if batched {
			if _, err := tx.Exec(ctx, `alter table public.embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
			select kind, id, 'a vector of no owner', md5(id), md5(id), 'seed-test', array_fill(0.01::real, array[1536])::vector
			  from unnest($1::text[], $2::text[]) as v (kind, id)
			on conflict (kind, id) do update set model = excluded.model, embedded_hash = excluded.embedded_hash, embedding = excluded.embedding`, kinds, ids); err != nil {
			t.Fatalf("write the vectors of no owner: %v", err)
		}
		if batched {
			if _, err := tx.Exec(ctx, meaningVectorCopies, kinds, ids); err != nil {
				t.Fatalf("copy the vectors of no owner as the seed does: %v", err)
			}
			if _, err := tx.Exec(ctx, `alter table public.embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`); err != nil {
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

var copyKinds = regexp.MustCompile(`\bkind in (\('[^)]*\))`)

var keyedByKindAndID = [2]*regexp.Regexp{regexp.MustCompile(`\(kind = `), regexp.MustCompile(`\(id = `)}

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

func readsEmbeddingsThrough(tb testing.TB, plan json.RawMessage, index string) bool {
	tb.Helper()
	for _, read := range explaintest.ScanReads(tb, plan) {
		if read.Relation == "embeddings" && read.Node.Index == index {
			return true
		}
	}
	return false
}

// If this test fails because it is brittle, delete it.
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
	if _, err := seed(ctx, seedStoreOf(t, database), sizes, steps); err != nil {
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
