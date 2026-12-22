package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// taskPullRequestRows keeps every queued row field that these upgrade and rollback consumers
// compare: a surviving row must not lose its payload, attempt count, due time or error.
const taskPullRequestRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`

// idleReleaseRemovedVersion is 20261222043457_idle_release_removed.up.sql, which drops the
// pod_resumes the declared waits' way back rewrites; its own way back makes that table again.
// idleReleaseRemovedRelease names the release whose way back its header carries.
const (
	idleReleaseRemovedVersion = 20261222043457
	idleReleaseRemovedRelease = "the release with no idle pod release"
)

func queueAndDecodeTaskAndWaitKinds(t *testing.T, st *Store) {
	t.Helper()
	ctx, records := t.Context(), record.NewStore()
	for _, payload := range []record.OutboxPayload{
		record.TaskPullRequestsClose{Generation: 1, Numbers: []int{42}, Comment: "Merged in #43."},
		record.TaskCopyRemove{Task: "removed", Branch: "legion/LEGION-208.removed"},
		record.WaitDue{ID: "a5984ee7-c342-4250-a534-cd58d340ef16"},
	} {
		row, err := record.NewOutboxRow("LEGION-208", payload, time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatalf("encode %s: %v", payload.OutboxKind(), err)
		}
		var id int64
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			id, err = records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("queue %s after the upgrade: %v", row.Kind, err)
		}
		var stored record.OutboxRow
		if err := st.Pool().QueryRow(ctx, `select id, kind, issue, payload from outbox where id = $1`, id).
			Scan(&stored.ID, &stored.Kind, &stored.Issue, &stored.Payload); err != nil {
			t.Fatalf("read the durable %s row: %v", row.Kind, err)
		}
		decoded, unreadable := record.DecodeOutboxPayload(stored)
		if unreadable != nil || stored.ID != id || stored.Issue != row.Issue || !reflect.DeepEqual(decoded, payload) {
			t.Fatalf("durable %s row %d decodes as %#v, %v; want %#v for %s", row.Kind, id, decoded, unreadable, payload, row.Issue)
		}
	}
}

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
	if count, err := st.Migrate(ctx); err != nil || count != len(all)-applied {
		t.Fatalf("apply the migrations main lacks: applied %d, error %v; want %d", count, err, len(all)-applied)
	}
	if got := rowsAsText(t, st, taskPullRequestRows); !slices.Equal(got, pending) {
		t.Fatalf("the main-before-feature upgrade changed a retained row:\nbefore %q\nafter %q", pending, got)
	}
	if tableExists(t, st, "outbox_kinds") {
		t.Fatal("the feature upgrade recreated main's retired SQL kind catalog")
	}
	queueAndDecodeTaskAndWaitKinds(t, st)
}

// The kinds need no registration migration. Their authoritative rollback consumers still purge
// rows an older decoder cannot run, with or without the historical SQL table, preserve every
// other row whole, run twice, and permit the full schema and real queue consumers to reapply.
func TestMigrationTaskPullRequestKindsAdmitsBothKindsAndItsWayBackDeletesTheirRows(t *testing.T) {
	t.Parallel()
	for _, historicalCatalog := range []bool{false, true} {
		name := "without the retired table"
		if historicalCatalog {
			name = "with the historical table"
		}
		t.Run(name, func(t *testing.T) {
			st := emptyStore(t)
			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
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
			queueAndDecodeTaskAndWaitKinds(t, st)
			// A rollback runs the way back of each migration above the declared waits' first, newest
			// first: that of 20261222043457 makes again the pod_resumes the declared waits' way back
			// rewrites, and that of 20261222043458 first gives back the check 20261222043457 left.
			runTheWaysBack(t, openWayBackConn(t, st), 20261208231848, 0, "LEGION")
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
			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("reapply the feature after its way back: %v", err)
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
			queueAndDecodeTaskAndWaitKinds(t, st)
		})
	}
}
