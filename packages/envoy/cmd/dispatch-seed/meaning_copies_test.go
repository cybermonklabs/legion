package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

const copyScale = 0.001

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

func embeddedAndVectors(t *testing.T, database *store.Store) (embedded, vectors int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select
		(select count(*) from embeddings where embedded_hash is not null),
		(select count(*) from meaning_vectors)`).Scan(&embedded, &vectors); err != nil {
		t.Fatalf("count the embedded texts and their vectors: %v", err)
	}
	return embedded, vectors
}

func TestSeedWritesItsVectorsInOneStatementForEachBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	statements := countCopyStatements(t, database)
	if _, err := seed(ctx, seedStoreOf(t, database), newSizes(copyScale), io.Discard); err != nil {
		t.Fatal(err)
	}
	embedded, vectors := embeddedAndVectors(t, database)
	if embedded <= embeddingBatch || vectors != embedded {
		t.Fatalf("after the seed: %d embedded texts and %d vectors; want more than one batch of %d texts, each with its vector", embedded, vectors, embeddingBatch)
	}
	batches := (embedded + embeddingBatch - 1) / embeddingBatch
	if n := statements(); n != batches {
		t.Fatalf("the seed wrote its %d vectors in %d insert statements into meaning_vectors; want one for each of its %d batches of up to %d", vectors, n, batches, embeddingBatch)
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
		t.Fatalf("after the seed: fill done and not paused %t, %d owner repairs queued, %d vectors in the default partition; want true, none and none", filled, repairs, unplaced)
	}
}

func meaningVectorRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select tableoid::regclass::text || ' ' || to_jsonb(v)::text
		  from meaning_vectors v order by project_key, kind, id`)
	if err != nil {
		t.Fatalf("read meaning_vectors: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read meaning_vectors: %v", err)
	}
	return lines
}

func ownerRepairs(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind || ' ' || owner_id from meaning_vectors_owner_repairs order by kind, owner_id`)
	if err != nil {
		t.Fatalf("read the owner repairs: %v", err)
	}
	repairs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the owner repairs: %v", err)
	}
	return repairs
}

func TestSeedWritesItsVectorsAsEmbeddingsStoreDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	sizes := newSizes(copyScale)
	deleted := newPlan(sizes, newLegionPlan(sizes)).comments[0].ID
	deleteCommentAsWritten(t, database, deleted)
	if _, err := seed(ctx, seedStoreOf(t, database), sizes, io.Discard); err != nil {
		t.Fatal(err)
	}
	embedded, vectors := embeddedAndVectors(t, database)
	if embedded <= embeddingBatch || vectors != embedded-1 {
		t.Fatalf("after the seed: %d embedded texts and %d vectors; want more than one batch of %d texts, and a vector for each but the deleted comment's", embedded, vectors, embeddingBatch)
	}
	if got, want := ownerRepairs(t, database), []string{"comment_block comment/" + deleted}; !slices.Equal(got, want) {
		t.Fatalf("after the seed the owner repairs are %q; want %q, the deleted comment's alone", got, want)
	}
	got := meaningVectorRows(t, database)

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			create temporary table seeded on commit drop as
			select e.kind, e.id, e.model, coalesce(v.embedding::text, array_fill(0.01::real, array[1536])::vector::text) as vector
			  from embeddings e left join meaning_vectors v using (kind, id)
			 where e.embedded_hash is not null`); err != nil {
			return fmt.Errorf("keep the seed's vectors: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from meaning_vectors`); err != nil {
			return fmt.Errorf("clear meaning_vectors: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key, pending_since)
			select e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.project_key, e.pending_since
			  from embeddings e join seeded using (kind, id)`); err != nil {
			return fmt.Errorf("queue the seed's embedded texts again: %w", err)
		}
		var stored int
		if err := tx.QueryRow(ctx, `
			select count(*) from (select array_agg(kind) as kinds, array_agg(id) as ids, array_agg(vector) as vectors, min(model) as model from seeded) s
			 cross join lateral embeddings_store(s.kinds, s.ids, s.vectors, s.model)`).Scan(&stored); err != nil {
			return fmt.Errorf("store the seed's vectors through embeddings_store: %w", err)
		}
		if stored != embedded {
			return fmt.Errorf("embeddings_store stored %d texts, want the seed's %d", stored, embedded)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := meaningVectorRows(t, database)
	if slices.Equal(got, want) {
		return
	}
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
			t.Fatalf("meaning_vectors differs from what embeddings_store writes at row %d of %d (want %d rows), from byte %d:\n got  …%.240s\n want …%.240s",
				index+1, len(got), len(want), at, g[from:], w[from:])
		}
	}
}

func TestSeedThatFailsInItsVectorsKeepsOnlyWholeBatches(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const check = "seed_test_refuses_a_thread_post_vector"
	sizes := newSizes(copyScale)
	refused := refs.ItemComment.WindowOwnerKey(newPlan(sizes, newLegionPlan(sizes)).messages[0].ID) + "#b1"
	if _, err := database.Pool.Exec(ctx,
		`alter table public.meaning_vectors add constraint `+check+` check (id <> `+store.QuoteLiteral(refused)+`)`); err != nil {
		t.Fatal(err)
	}
	if _, err := seed(ctx, seedStoreOf(t, database), sizes, io.Discard); err == nil || !strings.Contains(err.Error(), check) {
		t.Fatalf("the seed answered %v; want its vector step refused by %s", err, check)
	}
	requireUpkeepTriggersEnabled(t, database)
	embedded, vectors := embeddedAndVectors(t, database)
	if embedded < embeddingBatch || vectors != embedded {
		t.Fatalf("after the failed batch: %d embedded texts and %d vectors; want the first batch's %d or more, each with its vector", embedded, vectors, embeddingBatch)
	}
}

func TestTheSeedsBatchQueuesARepairOfEachOwnerWithoutAProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	kinds := []string{"issue", "document_block", "comment_block", "message_block", "ask_part", "comment"}
	ids := []string{
		"SEEDNOOWNER-1",
		"00000000-0000-4000-8000-000000000001#b1",
		"comment/00000000-0000-4000-8000-000000000002#b1",
		"message/00000000-0000-4000-8000-000000000003#b1",
		"ask/00000000-0000-4000-8000-000000000004#b1",
		"00000000-0000-4000-8000-000000000005",
	}
	vectors := slices.Repeat([]string{vectorLiteral(newEmbeddingCentres()[0])}, len(ids))
	if _, err := database.Pool.Exec(context.Background(), meaningVectorsOfBatch, kinds, ids, vectors, "seed-test"); err != nil {
		t.Fatalf("write the vectors of no owner as the seed does: %v", err)
	}
	want := []string{
		"ask_part ask/00000000-0000-4000-8000-000000000004",
		"comment_block comment/00000000-0000-4000-8000-000000000002",
		"document_block 00000000-0000-4000-8000-000000000001",
		"issue SEEDNOOWNER-1",
		"message_block message/00000000-0000-4000-8000-000000000003",
	}
	if got := ownerRepairs(t, database); !slices.Equal(got, want) {
		t.Errorf("the batch queued the owner repairs %q; want %q, and none of a kind that no search reads by meaning", got, want)
	}
	if rows := meaningVectorRows(t, database); len(rows) != 0 {
		t.Errorf("the batch wrote %d vectors of no owner; want none", len(rows))
	}
}
