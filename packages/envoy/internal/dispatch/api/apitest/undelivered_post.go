//go:build testhooks

package apitest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func UndeliveredComments(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select coalesce(issue_key, artifact_id::text) || ': ' || body
		from comments where author ->> 'kind' = 'system' order by created_at, id
	`)
	if err != nil {
		t.Fatalf("read the undelivered comments: %v", err)
	}
	comments, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the undelivered comments: %v", err)
	}
	return comments
}
