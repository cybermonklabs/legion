//go:build testhooks

// Package searchresults writes the data set that the tests comparing the search's answers with main's read. It is a
// package of its own because the build of its snapshot (//bazel/postgres:dispatch_search_results_snapshot) writes
// it too, once for all of those tests: each would else spend some 14 CPU seconds of its time limit on it.
package searchresults

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Template names the snapshot's database that holds the data set (cmd/buildsearchresults).
const Template = "dispatch_search_results"

// InSnapshot reports whether the test server holds Template, as //bazel/postgres:server_dispatch_search_results does.
// A server that Bazel did not start holds none, and each test binary writes the data set itself there.
func InSnapshot() bool {
	return os.Getenv("DISPATCH_TEST_SEARCH_RESULTS_TEMPLATE") == "1" && !storetest.WithoutOwableIndexes()
}

const Items = 1500

var Kinds = []struct{ Kind, Word string }{
	{"issue", "wombat"}, {"document", "ibex"}, {"comment", "okapi"}, {"ask", "quokka"}, {"message", "tapir"},
}

var Base = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

var Projects = [2]string{"ANSA", "BETA"}

const itemSQL = `
			from generate_series(1, $4::int) n
			cross join lateral (
			  select case when n % 2 = 1 then $1::text else $2::text end as key,
			         jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end) as author,
			         $3::timestamptz + make_interval(mins => n) as at
			) item`

func vectorSQL(dimension, n string) string {
	return apitest.PairVectorSQL("("+dimension+") + 1",
		fmt.Sprintf("%d + (%d * (%s) + (%s)) %% %d", len(Kinds)+1, len(Kinds), n, dimension, embed.Dimension-len(Kinds)),
		"0.9 - 0.0002 * ("+n+")")
}

func Embedder() *apitest.FakeEmbedder {
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	for dimension, kind := range Kinds {
		vector := make([]float32, embed.Dimension)
		vector[dimension] = 1
		embedder.Vectors[kind.Word] = vector
	}
	return embedder
}

func Write(t testing.TB, database *store.Store, embedder *apitest.FakeEmbedder) {
	t.Helper()
	handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: embedder})
	defer stop()
	apitest.CreateTestProject(t, handler, Projects[:]...)
	ctx := context.Background()
	items := []any{Projects[0], Projects[1], Base, Items}
	type corpusStep struct {
		what, statement string
		arguments       []any
		rows            int64
	}
	write := func(steps []corpusStep, exec func(statement string, arguments ...any) (int64, error)) error {
		for _, step := range steps {
			written, err := exec(step.statement, step.arguments...)
			if err != nil {
				return fmt.Errorf("write %s: %w", step.what, err)
			}
			if written != step.rows {
				return fmt.Errorf("writing %s wrote %d rows, want %d", step.what, written, step.rows)
			}
		}
		return nil
	}
	rows := func(statement string, arguments ...any) (int64, error) {
		var written pgconn.CommandTag
		err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			var err error
			written, err = tx.Exec(ctx, statement, arguments...)
			return err
		})
		return written.RowsAffected(), err
	}
	if err := write([]corpusStep{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
			itemSQL, items, Items},
	}, rows); err != nil {
		t.Fatal(err)
	}
	messages := make(chan error, 1)
	go func() {
		messages <- write([]corpusStep{
			{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
				itemSQL, items, Items},
		}, rows)
	}()
	err := write([]corpusStep{
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
			itemSQL, items, Items},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, 1, case when a.slug = 'ibex-notes-1' then E'# Ibex notes\n\nIbex ibex ibex.\n'
			                     else '# Notes ' || split_part(a.slug, '-', 3) || E'\n\nAn ibex sighting.\n' end,
			       '[]', a.created_at
			from artifacts a where a.slug like 'ibex-notes-%'
		`, nil, Items},
		{"the comments", `
			insert into comments (issue_key, artifact_id, author, body, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Okapi okapi okapi.' else 'An okapi sighting, ' || n || '.' end, item.at` +
			itemSQL + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, Items},
		{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
			itemSQL + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, Items},
	}, rows)
	if err := errors.Join(err, <-messages); err != nil {
		t.Fatal(err)
	}
	apitest.WithEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the windows' write: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
			t.Fatalf("turn the windows' write's statement_timeout off: %v", err)
		}
		if err := write([]corpusStep{
			{"the per-row copies off", `alter table embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`, nil, 0},
			{"the issues' windows", `
			update embeddings e
			   set embedded_hash = e.content_hash, model = $1, embedded_at = now(),
			       embedding = ` + vectorSQL("0", "i.number") + `
			  from issues i
			 where e.kind = 'issue' and e.id = i.key
		`, []any{embedder.Identity()}, Items},
			{"the other kinds' windows", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select w.kind, w.id, 'A window of ' || w.id, md5(w.id), md5(w.id), $1,
			       ` + vectorSQL("w.dimension", "w.n") + `, now(), array['b1']
			from (
			  select item.kind, item.dimension, item.id, (extract(epoch from item.at - $2::timestamptz) / 60)::int as n
			  from (
			    select 'document_block' as kind, 1 as dimension, a.id::text || '#b1' as id, a.created_at as at
			      from artifacts a where a.slug like 'ibex-notes-%'
			    union all select 'comment_block', 2, 'comment/' || c.id || '#b1', c.created_at from comments c
			    union all select 'ask_part', 3, 'ask/' || k.id || '#b1', k.created_at from asks k
			    union all select 'message_block', 4, 'message/' || m.id || '#b1', m.created_at from messages m
			  ) item
			) w
		`, []any{embedder.Identity(), Base}, 5 * Items},
			{"the per-row copies on", `alter table embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`, nil, 0},
		}, func(statement string, arguments ...any) (int64, error) {
			written, err := tx.Exec(ctx, statement, arguments...)
			return written.RowsAffected(), err
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the windows' write: %v", err)
		}
	})
	stop()
	apitest.FillMeaningVectors(t, ctx, database)
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
		t.Fatalf("count the windows' copies: %v", err)
	}
	if copies != 6*Items {
		t.Fatalf("the fill copied %d windows into meaning_vectors, want %d: the five kinds' windows and those of the messages' comments", copies, 6*Items)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "analyze")
}
