//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type storedDeleteMark struct {
	Held                 bool
	DeletedAt, DeletedBy string
	Count                int64
}

func ReadDeleteMark(t *testing.T, database *store.Store, document string) storedDeleteMark {
	t.Helper()
	mark := storedDeleteMark{Held: true}
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(deleted_at::text, ''), coalesce(deleted_by->>'id', ''), delete_count
		from artifact_deletions where artifact_id = $1`, document,
	).Scan(&mark.DeletedAt, &mark.DeletedBy, &mark.Count)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedDeleteMark{}
	}
	if err != nil {
		t.Fatalf("read the delete mark of %s: %v", document, err)
	}
	return mark
}
