package main

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestHNSWIndexesNamesEveryHNSWIndexTheBootLeaves holds hnswIndexes to the HNSW indexes of
// embeddings that a database carrying every migration and the boot's build holds (storetest's
// template builds what store.BuildSearchIndexes builds, the binary meaning graphs among them), in
// both directions and by definition. A built index the list leaves out stands while
// writeEmbeddings writes, so each vector is one per-row insertion into it. A listed index the
// database does not hold is one the seed would build that a deployment does not have. And a listed
// statement that builds an index unlike the database's, which the test builds in a transaction
// after it drops the database's own, leaves a seeded database whose graph a deployment does not
// hold. A database with no HNSW index fails rather than passing.
func TestHNSWIndexesNamesEveryHNSWIndexTheBootLeaves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx,
		`select indexname, indexdef from pg_indexes where tablename = 'embeddings' and indexdef ilike '%using hnsw%' order by indexname`)
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	type built struct{ Name, Definition string }
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[built])
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	if len(held) == 0 {
		t.Fatal("the database holds no HNSW index of embeddings, so the comparison would decide nothing")
	}
	listed := make([]string, 0, len(hnswIndexes))
	for _, index := range hnswIndexes {
		listed = append(listed, index.name)
	}
	definitions := map[string]string{}
	for _, index := range held {
		definitions[index.Name] = index.Definition
		if !slices.Contains(listed, index.Name) {
			t.Errorf("the database holds the HNSW index %s, which hnswIndexes does not name: the seed's writes insert into it one row at a time", index.Name)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, index := range hnswIndexes {
		want, found := definitions[index.name]
		if !found {
			t.Errorf("hnswIndexes names %s, which the database does not hold: the seed would build an index a deployment does not have", index.name)
			continue
		}
		if _, err := tx.Exec(ctx, "drop index "+index.name); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, index.create); err != nil {
			t.Fatalf("build %s as hnswIndexes writes it: %v", index.name, err)
		}
		var got string
		if err := tx.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1))`, index.name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("hnswIndexes builds %s as %s; the database holds %s", index.name, got, want)
		}
	}
}
