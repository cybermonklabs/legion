package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	// conflictNoticeVersion is main's pull request conflict notice migration (20261129140936), the
	// newest migration main at 73fb109d embeds.
	conflictNoticeVersion = 20261129140936
	// claimReviewLaunchVersion is main's claim review launch migration (20261130050204, #6377),
	// the newest migration main at a4e7a55b embeds.
	claimReviewLaunchVersion = 20261130050204
	// controllerPublicationRevisionVersion is main's controller publication revision migration
	// (20261201022640, #6622), the newest migration main at 5da5c22c embeds.
	controllerPublicationRevisionVersion = 20261201022640
	// kindsAfterTheMergeHoldsVersion is newer than main's recorded stacked merge migration.
	// It distinguishes the first boot's schema version and adds retention_end to the final check.
	kindsAfterTheMergeHoldsVersion = 20261203033814
)

// The final migration advances the schema version past main's recorded stacked merge migration.
// That migration writes no kind check. Main's task copies check still admits task_branch but not
// retention_end.
// Every pending row survives it, and afterward the check adds retention_end and still
// refuses merge_holds_changed and unknown kinds.
func TestTheOutboxKindsAfterTheMergeHoldsMovesTheSchemaVersionAboveConflictNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, kindsAfterTheMergeHoldsVersion-1)
	if version, err := store.SchemaVersion(ctx); err != nil || version != mergedIntoIssueBaseVersion {
		t.Fatalf("the schema version before the migration = %d, %v; want main's recorded stacked merge %d", version, err, mergedIntoIssueBaseVersion)
	}
	var lanes []string
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			lanes = append(lanes, string(kind))
		}
	}
	slices.Sort(lanes)
	if len(lanes) != 39 {
		t.Fatalf("OutboxLanes() names %d kinds, want 39", len(lanes))
	}
	queue := func(kind string) error {
		issue := "LEGION-208"
		if strings.HasPrefix(kind, "state_") {
			issue = "LEGION"
		}
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, '{}', 0, now(), '')`, kind, issue)
		return err
	}
	retentionEnd := string(record.OutboxKindRetentionEnd)
	if err := queue(retentionEnd); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a %s row before the migration = %v, want main's task copies list to refuse it", retentionEnd, err)
	}
	mains := slices.DeleteFunc(slices.Clone(lanes), func(kind string) bool { return kind == retentionEnd })
	for _, kind := range verifyingOutboxKinds {
		mains = append(mains, string(kind))
	}
	for _, kind := range mains {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row before the migration: %v", kind, err)
		}
	}
	migrateThrough(t, store, kindsAfterTheMergeHoldsVersion)
	if version, err := store.SchemaVersion(ctx); err != nil || version != kindsAfterTheMergeHoldsVersion {
		t.Fatalf("the schema version after the migration = %d, %v; want %d, above main's recorded stacked merge", version, err, kindsAfterTheMergeHoldsVersion)
	}
	for _, kind := range mains {
		var pending int
		if err := store.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1`, kind).Scan(&pending); err != nil {
			t.Fatalf("count the %s rows the migration left: %v", kind, err)
		}
		if pending != 1 {
			t.Fatalf("%s rows after the migration = %d, want the one queued before it kept", kind, pending)
		}
	}
	if _, err := store.Pool().Exec(ctx, `delete from outbox`); err != nil {
		t.Fatalf("clear the rows kept through the migration: %v", err)
	}
	admitted := admittedOutboxKinds(t, store)
	slices.Sort(admitted)
	want := append(slices.Clone(mains), retentionEnd)
	slices.Sort(want)
	if !slices.Equal(admitted, want) {
		t.Fatalf("after the migration the kind check admits %v, want %v", admitted, want)
	}
	for _, refused := range []string{"merge_holds_changed", "quiesce"} {
		if err := queue(refused); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
			t.Fatalf("queueing a %s row after the migration = %v, want outbox_kind_check to refuse it", refused, err)
		}
	}
}
