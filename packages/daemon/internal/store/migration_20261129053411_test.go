package store

import (
	"context"
	"strings"
	"testing"
)

// 20261129053411 builds the base push's index again on the expression its lookup compares,
// lower(repo), so the lookup of the open pull requests of a base under every name of a repository
// (record.Store.OpenPullRequestsOnBase) stays one indexed read. The index keeps its name, so the
// name alone says nothing of which build stands: this reads its definition.
func TestTheBasePushIndexIsOnTheLowerCaseRepository(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var definition string
	if err := store.Pool().QueryRow(ctx,
		`select indexdef from pg_indexes where tablename = 'pull_requests' and indexname = 'pull_requests_open_on_base'`).
		Scan(&definition); err != nil {
		t.Fatalf("read pull_requests_open_on_base after 20261129053411: %v", err)
	}
	if !strings.Contains(definition, "lower(repo)") || !strings.Contains(definition, "base") ||
		!strings.Contains(definition, "WHERE (state = 'open'::text)") {
		t.Fatalf("pull_requests_open_on_base after 20261129053411 is %q; want it on lower(repo) and base, of the open rows", definition)
	}
}
