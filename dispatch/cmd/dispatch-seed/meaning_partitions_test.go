package main

import (
	"context"
	"io"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestSeedPlacesMeaningVectorsBeforeTheFirstAttach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := seed(ctx, seedStoreOf(t, database), newSizes(minScale), io.Discard); err != nil {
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
