package store

import (
	"context"
	"strings"
	"testing"
)

// roleHoldersPublishVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const roleHoldersPublishVersion = 20261116165926

// 20261116165926's partial index holds one role-holders publish row per issue
// (record.RoleHoldersPublish), which is what lets the enqueue make the pending row due again rather
// than queue beside it (EnqueueRoleHolders). It holds this kind's rows alone, so another issue's
// publish and another kind's second row of the same issue are both untouched by it.
func TestTheOutboxHoldsOneRoleHoldersPublishOfAnIssueWith20261116165926(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, roleHoldersPublishVersion-1)
	queue := func(kind, issue string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, '{}', 0, now(), '')`, kind, issue)
		return err
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the role-holders publish kind: %v", err)
	}
	for _, kind := range []string{"role_holders_publish", "notice"} {
		if err := queue(kind, "LEGION-208"); err != nil {
			t.Fatalf("queue the first %s row of LEGION-208: %v", kind, err)
		}
	}

	err := queue("role_holders_publish", "LEGION-208")
	if err == nil || !strings.Contains(err.Error(), "outbox_role_holders_publish_issue_unique") {
		t.Fatalf("a second role-holders publish of one issue = %v, want the partial index to refuse it", err)
	}
	t.Logf("the second publish of one issue is refused: %v", err)
	if err := queue("role_holders_publish", "LEGION-209"); err != nil {
		t.Fatalf("queue the role-holders publish of another issue: %v", err)
	}
	if err := queue("notice", "LEGION-208"); err != nil {
		t.Fatalf("queue a second notice of the issue that has a publish pending: %v", err)
	}
}
