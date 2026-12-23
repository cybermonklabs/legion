package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// taskPullRequestRows keeps every queued row field that these upgrade and rollback consumers
// compare: a surviving row must not lose its payload, attempt count, due time or error.
const taskPullRequestRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`

// These rows belong to a release before the daemon stopped writing task branches.
// Seed their stored form so this test does not require a current encoder or decoder.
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

// The newer migration deletes the two historical task kinds before this rollback can exercise them.
const taskWriteFixtureEnd = daemonTaskWritesRemovedVersion - 1

// Main at 8d2eb382 holds the SQL-catalog drop but none of the feature migrations below. The
// baseline applies exactly main's set through that drop, not all versions below its stamp.
// The retired registration id stays excluded so restoring that INSERT is a negative control:
// Migrate must then fail because main already dropped outbox_kinds.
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
	applied := 0
	for _, migration := range all {
		if migration.Version > dropOutboxKindsVersion || slices.Contains(feature, migration.Version) {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply main's baseline migration %s: %v", migration.Name, err)
		}
		applied++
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

// The kinds need no registration migration. Their authoritative rollback consumers still purge
// rows an older decoder cannot run, with or without the historical SQL table, preserve every
// other row whole, run twice, and permit the historical schema to reapply.
func TestMigrationTaskPullRequestKindsAdmitsBothKindsAndItsWayBackDeletesTheirRows(t *testing.T) {
	t.Parallel()
	for _, historicalCatalog := range []bool{false, true} {
		name := "without the retired table"
		if historicalCatalog {
			name = "with the historical table"
		}
		t.Run(name, func(t *testing.T) {
			st := emptyStore(t)
			migrateThrough(t, st, taskWriteFixtureEnd)
			shape := schemaShape(t, st)
			if historicalCatalog {
				execAll(t, st, wayBackOf(t, dropOutboxKindsVersion, dropOutboxKindsRelease))
				// This is the table an earlier feature build held, not a compatibility writer.
				execAll(t, st, `insert into outbox_kinds (kind) values
					('task_pull_requests_close'), ('task_copy_remove'), ('wait_due')`)
			}
			execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('issue_branch', 'LEGION-208', '{"generation":1}', 3, now(), 'a retained failure')`)
			pending := rowsAsText(t, st, taskPullRequestRows)
			queueHistoricalTaskAndWaitKinds(t, st)
			for run := 1; run <= 2; run++ {
				execAll(t, st, wayBackOf(t, noRoundCountVersion, noRoundCountRelease), wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
					wayBackOf(t, 20261208231848, "declared waits"), wayBackOf(t, stepRunsVersion, stepRunsRelease))
				if got := rowsAsText(t, st, taskPullRequestRows); !slices.Equal(got, pending) {
					t.Fatalf("way-back run %d left %q, want the other rows whole %q and all three feature kinds gone", run, got, pending)
				}
				if timesRecorded(t, st, stepRunsVersion) != 0 || timesRecorded(t, st, 20261208231848) != 0 || timesRecorded(t, st, generationBoundsVersion) != 0 ||
					timesRecorded(t, st, signOffTimeVersion) != 0 {
					t.Fatalf("way-back run %d retained a converted migration version", run)
				}
			}
			if reapplied := migrateThrough(t, st, taskWriteFixtureEnd); reapplied == 0 {
				t.Fatal("no migrations reapplied after the way back")
			}
			if got := rowsAsText(t, st, taskPullRequestRows); !slices.Equal(got, pending) {
				t.Fatalf("reapplication changed the retained rows: %q, want %q", got, pending)
			}
			if got := schemaShape(t, st); !slices.Equal(got, shape) {
				extra, missing := shapeDiff(got, shape)
				t.Fatalf("the reapplied schema differs: extra %q; missing %q", extra, missing)
			}
			if tableExists(t, st, "outbox_kinds") {
				t.Fatal("the roll forward restored the retired table")
			}
			queueHistoricalTaskAndWaitKinds(t, st)
		})
	}
}
