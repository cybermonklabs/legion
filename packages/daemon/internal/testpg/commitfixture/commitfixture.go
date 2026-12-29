package commitfixture

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
)

func Open(t *testing.T) (raw, observer *pgxpool.Pool, fault *testdb.CommitFault) {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.Database(t, "legion_commit_test")
	observer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open the observer: %v", err)
	}
	t.Cleanup(observer.Close)
	if _, err := observer.Exec(ctx, "create table commit_probe (id int primary key)"); err != nil {
		t.Fatalf("create commit_probe: %v", err)
	}
	proxied, fault := testdb.CommitFaults(t, dsn)
	raw, err = pgxpool.New(ctx, proxied)
	if err != nil {
		t.Fatalf("open the pool through the fault proxy: %v", err)
	}
	return raw, observer, fault
}

func CloseAtEnd(t *testing.T, closePool func()) {
	t.Helper()
	t.Cleanup(func() {
		closed := make(chan struct{})
		go func() { closePool(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			t.Error("the pool did not close within 10 seconds: a connection was not returned")
		}
	})
}
