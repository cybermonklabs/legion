package store

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

const serverOffersNoTextsearch = "the server does not offer pg_textsearch"

func requireServerWithoutTextsearch(t *testing.T, store *Store) {
	t.Helper()
	var offered bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from pg_available_extensions where name = 'pg_textsearch')`).Scan(&offered); err != nil {
		t.Fatalf("read whether the server offers pg_textsearch: %v", err)
	}
	if offered {
		testdb.SkipOutsideCI(t, "the server of DISPATCH_TEST_DATABASE_URL offers pg_textsearch, and this test needs one that does not")
	}
}

func TestANewDatabaseMigratesWithoutPgTextsearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	requireServerWithoutTextsearch(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate on a server without pg_textsearch: %v", err)
	}
	if version := pgTextsearchExtversion(t, store); version != "" {
		t.Errorf("pg_extension holds pg_textsearch %s", version)
	}
	ranking, err := store.SearchRanking(ctx, store.Pool)
	if err != nil || ranking.Ranker() != RankerBuiltin || ranking.Reason() != serverOffersNoTextsearch {
		t.Errorf("SearchRanking answered ranker %v, reason %q, %v; want the built-in ranker because %s",
			ranking.Ranker(), ranking.Reason(), err, serverOffersNoTextsearch)
	}
	built, err := store.BuildSearchIndexes(ctx)
	want := []SearchIndexBuildResult{
		{Name: "search_items_kind_written_at", Outcome: SearchIndexBuilt},
		{Name: "search_items_author", Outcome: SearchIndexBuilt},
		{Name: "search_items_search", Outcome: SearchIndexBuilt},
		{Name: "search_items_project_kind_author", Outcome: SearchIndexBuilt},
		{Name: "search_items_project_kind_written_at", Outcome: SearchIndexBuilt},
		{Name: "search_items_project_kind_issue_key", Outcome: SearchIndexBuilt},
	}
	if err != nil || !slices.Equal(built, want) {
		t.Errorf("BuildSearchIndexes built %+v, %v; want the six indexes that are no bm25 index, %+v", built, err, want)
	}
	requireSearchIndexesReady(t, store, true, "with the indexes of the built-in ranking built")
	applications := appliedMigrations(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("the second migrate: %v", err)
	}
	if again := appliedMigrations(t, store); again != applications {
		t.Errorf("the second migrate changed schema_migrations from %s to %s", applications, again)
	}
}

func appliedMigrations(t *testing.T, store *Store) string {
	t.Helper()
	var state string
	if err := store.Pool.QueryRow(context.Background(), `select count(*) || ' rows, digest ' || md5(string_agg(m::text, ',' order by version)) from schema_migrations m`).Scan(&state); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return state
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestTheRepackLineNamesOnlyVersionsBelow170(t *testing.T) {
	var recorder logtest.Recorder
	logtest.SetDefault(t, &recorder)
	for _, row := range []struct {
		version string
		logged  bool
	}{
		{"1.5.1", true},
		{"1.6.9", true},
		{"1.7.0", false},
		{"1.10.0", false},
		{"unreleased", true},
	} {
		before := len(recorder.Records())
		logBM25Repack(row.version, "search_items_bm25")
		lines := slices.DeleteFunc(recorder.Records()[before:], func(line slog.Record) bool { return line.Message != searchIndexBM25RepackLine })
		if logged := len(lines) == 1; logged != row.logged {
			t.Errorf("a bm25 index that pg_textsearch %s built over rows logged %d repack lines; want one: %t", row.version, len(lines), row.logged)
		}
	}
}
