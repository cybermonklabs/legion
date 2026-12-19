package main

import (
	"context"
	"io"
	"io/fs"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The seed creates named meaning-vector partitions before writing vectors. A server's first
// partition pass therefore moves no seeded vectors and queues no owner repairs.
func TestSeedPlacesMeaningVectorsBeforeTheFirstAttach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := seed(ctx, database, newSizes(minScale), embeddingShare{}, defaultEmbeddingModel, io.Discard); err != nil {
		t.Fatal(err)
	}
	var sources, copies, defaults int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from embeddings where embedding is not null),
		(select count(*) from meaning_vectors),
		(select count(*) from meaning_vectors_default)`).Scan(&sources, &copies, &defaults); err != nil {
		t.Fatal(err)
	}
	if sources == 0 || copies != sources || defaults != 0 {
		t.Fatalf("after seed: sources=%d copies=%d in default=%d, want matching nonzero sources and copies, none in default", sources, copies, defaults)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("the first partition pass queued %d owner repairs, want 0", queued)
	}
}

// A database migrated by an earlier release has no meaning-vector table. The same seed path must
// still work there, as it does when the command is run with --no-migrate.
func TestSeedSkipsMeaningPartitionsOnAnOlderSchema(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, name := range []string{
		"20261212052526_meaning_vectors_asks",
		"20261212052525_meaning_vectors_messages",
		"20261212052524_meaning_vectors_comments",
		"20261212052523_meaning_vectors_artifacts",
		"20261212052522_meaning_vectors_issues",
		"20261212052521_meaning_vectors_embeddings",
		"20261212052520_meaning_vectors",
	} {
		sql, err := fs.ReadFile(store.Migrations(), "migrations/"+name+".down.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("roll back %s: %v", name, err)
		}
	}
	var absent bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors') is null`).Scan(&absent); err != nil || !absent {
		t.Fatalf("older schema has no meaning_vectors: %t (%v)", absent, err)
	}
	if _, err := seed(ctx, database, newSizes(minScale), embeddingShare{}, defaultEmbeddingModel, io.Discard); err != nil {
		t.Fatal(err)
	}
	var sources int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where embedding is not null`).Scan(&sources); err != nil || sources == 0 {
		t.Fatalf("older schema has %d embedded sources (%v), want some", sources, err)
	}
}
