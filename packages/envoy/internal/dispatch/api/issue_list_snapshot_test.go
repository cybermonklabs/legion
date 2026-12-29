package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

func TestAnIssueListSnapshotHoldsItsConnectionUntilItsLastBatch(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx, read, err := served.takeIssueListRead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer read.release(ctx)
	if err := read.begin(ctx, func(batch *pgx.Batch) { batch.Queue("select 1") }); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"first", "middle"} {
		if !poolguard.HoldsPooledConnection(ctx) {
			t.Errorf("after %s batch the stream holds no connection mark", stage)
		}
		if _, err := database.Pool.Acquire(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Fatalf("after %s batch a second acquire answers %v, want ErrNestedAcquire", stage, err)
		}
		if err := read.send(ctx, &pgx.Batch{}, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := read.send(ctx, &pgx.Batch{}, true); err != nil {
		t.Fatal(err)
	}
	if poolguard.HoldsPooledConnection(ctx) {
		t.Fatal("the last batch kept the stream's connection mark")
	}
	if conn, err := database.Pool.Acquire(ctx); err != nil {
		t.Fatal(err)
	} else {
		conn.Release()
	}
}
