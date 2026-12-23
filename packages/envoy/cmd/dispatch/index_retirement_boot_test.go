package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// bootRetiredGraph reads embeddings_cosine in database: whether it stands, and whether it is
// valid, ready and live.
func bootRetiredGraph(t *testing.T, database *store.Store) (stands, readable bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `select true, i.indisvalid and i.indisready and i.indislive
		from pg_index i where i.indexrelid = to_regclass('public.embeddings_cosine')`).Scan(&stands, &readable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read embeddings_cosine: %v", err)
	}
	return stands, readable
}

// bootHNSWIndexes is the name of each HNSW index of embeddings in database, in order.
func bootHNSWIndexes(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		where i.indrelid = 'public.embeddings'::regclass and am.amname = 'hnsw'
		  and i.indisvalid and i.indisready and i.indislive`).Scan(&names); err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	return names
}

// bootServesWithin bounds how long a boot may take to become healthy while maintenance holds
// embeddings: under half of pgmigrate.IndexBuildLockTimeout's five minutes, so a boot that waited
// for the retirement's drop, which waits up to that bound for the maintenance, fails it.
const bootServesWithin = 2 * time.Minute
