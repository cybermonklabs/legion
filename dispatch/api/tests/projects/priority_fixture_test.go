//go:build testhooks

package projects_test

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issuesLastEventAtFillMigration = "20261125144002_issues_last_event_at_backfill.up.sql"

func fillNewestEventPairs(t *testing.T, database *store.Store) {
	t.Helper()
	sql, err := os.ReadFile("../../../../packages/envoy/internal/dispatch/store/migrations/" + issuesLastEventAtFillMigration)
	if err != nil {
		t.Fatalf("read %s: %v", issuesLastEventAtFillMigration, err)
	}
	if _, err := database.Pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", issuesLastEventAtFillMigration, err)
	}
}
