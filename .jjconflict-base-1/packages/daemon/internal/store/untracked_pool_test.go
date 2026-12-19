package store

import (
	"context"
	"testing"
	"time"
)

func TestAnUntrackedQueryReturnsItsConnectionWhenClosed(t *testing.T) {
	t.Parallel()
	pool := storeWith(t, map[string]string{"pool_max_conns": "1"}).Pool()
	rows, err := pool.Query(context.Background(), "select 1")
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pool.QueryRow(ctx, "select 1").Scan(new(int)); err != nil {
		rows.Next() // A control that withholds Close's release still lets teardown return.
		t.Fatalf("query after closing an untracked cursor: %v", err)
	}
}
