//go:build testhooks

package issuelists_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/lists"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

func TestAnIssueListSnapshotHoldsItsConnectionUntilReleased(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx, read, err := lists.ServerTakeIssueListReadForTest(&issues.Server{Server: served.Server}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lists.IssueListReadReleaseForTest(read, ctx)
	if !poolguard.HoldsPooledConnection(ctx) {
		t.Error("taking the stream's connection left no hold")
	}
	before := database.Pool.Stat().AcquiredConns()
	if before < 1 {
		t.Fatal("taking the stream's connection acquired none")
	}
	if err := lists.IssueListReadBeginForTest(read, ctx, func(batch *pgx.Batch) { batch.Queue("select 1") }); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"first", "middle"} {
		if !poolguard.HoldsPooledConnection(ctx) {
			t.Errorf("after %s batch the stream holds no connection mark", stage)
		}
		if _, err := database.Pool.Acquire(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Fatalf("after %s batch a second acquire answers %v, want ErrNestedAcquire", stage, err)
		}
		if err := lists.IssueListReadSendForTest(read, ctx, &pgx.Batch{}, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := lists.IssueListReadSendForTest(read, ctx, &pgx.Batch{}, true); err != nil {
		t.Fatal(err)
	}
	if !poolguard.HoldsPooledConnection(ctx) {
		t.Fatal("the last batch released the stream's connection before shaping its trees")
	}
	if got := database.Pool.Stat().AcquiredConns(); got != before {
		t.Fatalf("after the last batch acquired=%d, want the held %d", got, before)
	}
	if conn, err := database.Pool.Acquire(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		if conn != nil {
			conn.Release()
		}
		t.Fatalf("after the last batch a second acquire answers %v, want ErrNestedAcquire", err)
	}
	lists.IssueListReadReleaseForTest(read, ctx)
	if poolguard.HoldsPooledConnection(ctx) {
		t.Fatal("release kept the stream's connection mark")
	}
	if conn, err := database.Pool.Acquire(ctx); err != nil {
		t.Fatal(err)
	} else {
		conn.Release()
	}
}
