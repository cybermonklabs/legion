package store

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const taskPullRequestRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`

const (
	idleReleaseRemovedVersion = 20261225235258
	idleReleaseRemovedRelease = "the release with no idle pod release"
)

func queueHistoricalTaskAndWaitKinds(t *testing.T, st *Store) {
	t.Helper()
	tag, err := st.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('task_pull_requests_close', 'LEGION-208', '{"generation":1,"numbers":[42],"comment":"Merged in #43."}', 0, now(), ''),
		('task_copy_remove', 'LEGION-208', '{"task":"removed","branch":"legion/LEGION-208.removed"}', 0, now(), ''),
		('wait_due', 'LEGION-208', '{"id":"a5984ee7-c342-4250-a534-cd58d340ef16"}', 0, now(), '')`)
	if err != nil || tag.RowsAffected() != 3 {
		t.Fatalf("queue the historical task and wait rows: inserted %d, error %v; want all three", tag.RowsAffected(), err)
	}
}

const taskWriteFixtureEnd = daemonTaskWritesRemovedVersion - 1

func TestMainWithoutTheSQLKindCatalogTakesTaskAndWaitKinds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	feature := []int{20261128145835, 20261128145838, 20261204062900, 20261204104442,
		20261204140411, 20261204223521, 20261205170634, 20261206214137, 20261207052831}
	baseline := make([]migrations.Migration, 0, len(all))
	for _, migration := range all {
		if migration.Version <= dropOutboxKindsVersion && !slices.Contains(feature, migration.Version) {
			baseline = append(baseline, migration)
		}
	}
	applied, err := st.migrate(ctx, baseline)
	if err != nil {
		t.Fatalf("migrate main's baseline: %v", err)
	}
	if tableExists(t, st, "outbox_kinds") || timesRecorded(t, st, dropOutboxKindsVersion) != 1 {
		t.Fatal("the baseline must hold main's recorded catalog drop and no outbox_kinds table")
	}
	for _, version := range feature {
		if timesRecorded(t, st, version) != 0 {
			t.Fatalf("the main-only baseline recorded feature migration %d", version)
		}
	}
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('issue_branch', 'LEGION-208', '{"generation":1}', 3, now(), 'a retained failure')`)
	pending := rowsAsText(t, st, taskPullRequestRows)
	historical := 0
	for _, migration := range all {
		if migration.Version <= taskWriteFixtureEnd {
			historical++
		}
	}
	if count := migrateThrough(t, st, taskWriteFixtureEnd); count != historical-applied {
		t.Fatalf("apply the historical migrations main lacks: applied %d, want %d", count, historical-applied)
	}
	if got := rowsAsText(t, st, taskPullRequestRows); !slices.Equal(got, pending) {
		t.Fatalf("the main-before-feature upgrade changed a retained row:\nbefore %q\nafter %q", pending, got)
	}
	if tableExists(t, st, "outbox_kinds") {
		t.Fatal("the feature upgrade recreated main's retired SQL kind catalog")
	}
	queueHistoricalTaskAndWaitKinds(t, st)
}
