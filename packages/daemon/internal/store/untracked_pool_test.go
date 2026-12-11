package store

import (
	"context"
	"testing"
)

func TestAnUntrackedQueryNeedsNoRowsWrapper(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	rows, err := pool.Query(context.Background(), "select 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if _, wrapped := rows.(*trackedRows); wrapped {
		t.Fatal("untracked query allocated a tracked rows wrapper")
	}
}
