package embedqueue

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

const (
	windowEmbeddedIndex   = "embeddings_window_embedded_since"
	windowUnembeddedIndex = "embeddings_window_unembedded_since"
)

func TestCoverageReadsNoWindowsTextWhileFewPagesOfEmbeddingsAreAllVisible(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRowsCorpus(t, database, "ROWS", 1, 400)

	url := database.Pool.Config().ConnString()
	config, err := store.PoolConfig(url)
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(pool.Close)
	single := &store.Store{Pool: store.NewPool(pool)}

	mustExec(t, single.Pool, `update embeddings e set pending_since = e.pending_since
		from (select distinct on ((ctid::text::point)[0]) ctid from embeddings
		      order by (ctid::text::point)[0], ctid) s
		where e.ctid = s.ctid`)
	mustMaintain(t, single.Pool, `analyze embeddings`)
	var visible, pages int64
	if err := single.Pool.QueryRow(ctx, `select relallvisible::bigint, relpages::bigint from pg_class where oid = 'embeddings'::regclass`).Scan(&visible, &pages); err != nil {
		t.Fatalf("read embeddings' statistics: %v", err)
	}
	if pages == 0 || visible*4 > pages {
		t.Fatalf("the statistics record %d of embeddings' %d pages all-visible; the test needs fewer than a quarter", visible, pages)
	}

	before := embeddingsScans(t, single)
	if _, err := Coverage(ctx, single, configuredIdentity); err != nil {
		t.Fatalf("coverage: %v", err)
	}
	after := embeddingsScans(t, single)
	if after.sequential != before.sequential {
		t.Errorf("the report read embeddings by %d sequential scans with %d of its %d pages all-visible, running the blank test over every window's text; want none",
			after.sequential-before.sequential, visible, pages)
	}
	if after.embedded == before.embedded {
		t.Errorf("the report read nothing from %s with %d of embeddings' %d pages all-visible", windowEmbeddedIndex, visible, pages)
	}
	if after.unembedded == before.unembedded {
		t.Errorf("the report read nothing from %s with %d of embeddings' %d pages all-visible", windowUnembeddedIndex, visible, pages)
	}
}

type embeddingScans struct {
	sequential, embedded, unembedded int64
}

func embeddingsScans(t *testing.T, single *store.Store) embeddingScans {
	t.Helper()
	ctx := context.Background()
	mustExec(t, single.Pool, `select pg_stat_force_next_flush()`)
	var scans embeddingScans
	if err := single.Pool.QueryRow(ctx, `select
		(select seq_scan from pg_stat_user_tables where relid = 'embeddings'::regclass),
		(select idx_scan from pg_stat_user_indexes where indexrelid = $1::regclass),
		(select idx_scan from pg_stat_user_indexes where indexrelid = $2::regclass)`, windowEmbeddedIndex, windowUnembeddedIndex).
		Scan(&scans.sequential, &scans.embedded, &scans.unembedded); err != nil {
		t.Fatalf("read embeddings' scans: %v", err)
	}
	return scans
}
