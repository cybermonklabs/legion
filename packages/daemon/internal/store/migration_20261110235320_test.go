package store

import (
	"context"
	"strings"
	"testing"
)

// designGatesPublishVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const designGatesPublishVersion = 20261110235320

// 20261110235320's partial index holds one design-gates publish row per issue
// (record.DesignGatesPublish, which writes the documents an issue's design-gate steps record onto
// its Dispatch row), which is what lets the enqueue replace the pending row's payload rather than
// queue beside it (record.Postgres.EnqueueDesignGates). It holds this kind's rows alone, so another
// issue's publish and another kind's second row of the same issue are both untouched by it.
func TestTheOutboxHoldsOneDesignGatesPublishOfAnIssueWith20261110235320(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, designGatesPublishVersion-1)
	queue := func(kind, issue string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, '{}', 0, now(), '')`, kind, issue)
		return err
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the design-gates publish kind: %v", err)
	}
	for _, kind := range []string{"design_gates_publish", "notice"} {
		if err := queue(kind, "LEGION-208"); err != nil {
			t.Fatalf("queue the first %s row of LEGION-208: %v", kind, err)
		}
	}

	err := queue("design_gates_publish", "LEGION-208")
	if err == nil || !strings.Contains(err.Error(), "outbox_design_gates_publish_issue_unique") {
		t.Fatalf("a second design-gates publish of one issue = %v, want the partial index to refuse it", err)
	}
	t.Logf("the second publish of one issue is refused: %v", err)
	if err := queue("design_gates_publish", "LEGION-209"); err != nil {
		t.Fatalf("queue the design-gates publish of another issue: %v", err)
	}
	if err := queue("notice", "LEGION-208"); err != nil {
		t.Fatalf("queue a second notice of the issue that has a publish pending: %v", err)
	}
}
