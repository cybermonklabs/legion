package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

// partitionCatalogReads counts, on every connection of the pools it traces, the reads of
// text_trees' partitions from the catalog (store.TextTreePartitions).
type partitionCatalogReads struct{ count atomic.Int64 }

func (r *partitionCatalogReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_get_expr(c.relpartbound") {
		r.count.Add(1)
	}
	return ctx
}

func (*partitionCatalogReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// requireAStoreReadsNoCatalog stores a tree at this build's display-tree version through
// texttrees.For(database), as a request's store does, and fails where that store read the
// partitions of text_trees from the catalog: once a path given database's set has made or found
// the version's partition, a store that checks the same set trusts it.
func requireAStoreReadsNoCatalog(t *testing.T, database *store.Store, reads *partitionCatalogReads, after string) {
	t.Helper()
	before := reads.count.Load()
	if err := texttrees.For(database).Store(context.Background(), pmdoc.DisplayLatest, "A text a request stores after "+after+"."); err != nil {
		t.Fatalf("store a display tree after %s: %v", after, err)
	}
	if read := reads.count.Load() - before; read != 0 {
		t.Errorf("a request's store after %s read the partitions of text_trees from the catalog %d times, want none: "+
			"the store (texttrees.For) and %s check different sets of display-tree versions", after, read, after)
	}
}

// The three production paths that make or check text_trees' partition of this build's version -
// the boot's ensure (ensureTextTreePartitionAtBoot), the display tree fill as startStoreLoops
// starts it (runTextTreeFill) and a request's store (texttrees.For) - check one set, the Store's
// (store.TextTreeVersions), so once the boot or the fill has made or found the partition, a
// request's store at that version reads the catalog no more. Each path runs on a store of its own
// on one database, as one process each would, traced for the reads of the partitions from the
// catalog; a path given a set of its own leaves the request's store one read of the catalog.
func TestTheBootTheFillAndARequestCheckTheStoresOneSetOfDisplayTreeVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()

	filledReads := &partitionCatalogReads{}
	filled := storetest.TracedStore(t, database, filledReads)
	leases, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
	if err != nil {
		t.Fatalf("open the fill's lease pool: %v", err)
	}
	defer leases.Close()
	fillCtx, stop := context.WithCancel(ctx)
	defer stop()
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		runTextTreeFill(fillCtx, filled, store.Budget{}, leases)
	}()
	testwait.Until(t, "the display tree fill to record its pass at this build's version done", func() (bool, bool) {
		var done bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select done from text_tree_rebuild where version = $1), false)
		`, version).Scan(&done); err != nil {
			t.Fatalf("read the display tree fill's cursor: %v", err)
		}
		return done, done
	})
	stop()
	testwait.Returns(t, "the display tree fill to return once its context ends", func() { <-ran })
	if filledReads.count.Load() == 0 {
		t.Fatalf("control: the display tree fill read the partitions of text_trees from the catalog no time, so a store's read of none tells nothing")
	}
	requireAStoreReadsNoCatalog(t, filled, filledReads, "the display tree fill")

	bootedReads := &partitionCatalogReads{}
	booted := storetest.TracedStore(t, database, bootedReads)
	if err := ensureTextTreePartitionAtBoot(ctx, booted, version, textTreePartitionBootWindow); err != nil {
		t.Fatalf("the boot's ensure of the partition of version %d: %v", version, err)
	}
	if bootedReads.count.Load() == 0 {
		t.Fatalf("control: the boot's ensure read the partitions of text_trees from the catalog no time, so a store's read of none tells nothing")
	}
	requireAStoreReadsNoCatalog(t, booted, bootedReads, "the boot's ensure")
}
