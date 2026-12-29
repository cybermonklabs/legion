package main

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The seed's block asks point to paragraphs, not ask blocks. Their own edges must agree with the
// server's rebuild, which reads their questions. The nonempty checks keep an empty seed from passing.
func TestSeedBlockAskEdgesMatchRebuild(t *testing.T) {
	db := storetest.Open(t)
	ctx := context.Background()
	sizes := newSizes(pairScale)
	sizes.leftOut = []string{"search table"}
	if _, err := seed(ctx, db, sizes, io.Discard); err != nil {
		t.Fatal(err)
	}
	var asks int
	if err := db.Pool.QueryRow(ctx, `select count(*) from asks where block_id is not null`).Scan(&asks); err != nil || asks == 0 {
		t.Fatalf("seed block asks: count %d, error %v", asks, err)
	}
	read := func() []string {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `select r.from_id || ' ' || r.to_kind || ' ' || r.to_id from refs r join asks a on a.id::text = r.from_id where r.from_kind = 'ask' and a.block_id is not null order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var edges []string
		for rows.Next() {
			var edge string
			if err := rows.Scan(&edge); err != nil {
				t.Fatal(err)
			}
			edges = append(edges, edge)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return edges
	}
	before := read()
	if _, err := refs.RebuildAll(ctx, db.Pool, seedOrigins); err != nil {
		t.Fatal(err)
	}
	after := read()
	if len(after) == 0 || !slices.Equal(before, after) {
		t.Fatalf("seed block ask edges %v; rebuild edges %v", before, after)
	}
}
