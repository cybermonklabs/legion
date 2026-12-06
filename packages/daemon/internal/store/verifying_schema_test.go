package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// verifyingOutboxKinds are the outbox kinds the done-by-checks migration (close_read and
// close_wait_publish) and the merged-new-work migration (merge_read) add. They are on no lane of
// record.OutboxLanes, so TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan, which
// reads its kinds from the lanes, leaves them out.
var verifyingOutboxKinds = []record.OutboxKind{"close_read", "close_wait_publish", "merge_read"}

// The outbox admits every lane kind, including retention_end, and the three verifying kinds.
// It refuses merge_holds_changed. This exercises the same database shapes as
// TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan and one more: a database
// migrated through the release before done-by-checks. TaskCopies writes the last kind check,
// OutboxKinds moves its kinds into outbox_kinds, and retentionEndVersion inserts retention_end.
// The four task migrations above it, 20261204000400_tree_run and
// 20261204000500_stacked_merge_snapshots write no kinds.
func TestTheOutboxCheckAdmitsTheKindsOfTheCloseWhicheverOrderTheMigrationsRan(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	kinds = append(kinds, verifyingOutboxKinds...)
	insert := "insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'LEGION-208', '{}', 0, now(), '')"
	for _, tc := range []struct {
		name  string
		first func(migrations.Migration) bool
	}{
		{"a fresh database", func(migrations.Migration) bool { return false }},
		{"a database that ran 0020 before 0016", func(m migrations.Migration) bool { return m.Version <= 20 && m.Version != 16 }},
		{"a database that ran 0031 through 0038 before 0029 and 0030", func(m migrations.Migration) bool { return m.Version <= 28 || (m.Version >= 31 && m.Version <= 38) }},
		{"a database of every migration outside thisRelease", func(m migrations.Migration) bool { return !inThisRelease(m.Version) }},
		{"a database at the idle release", func(m migrations.Migration) bool {
			return !inThisRelease(m.Version) && m.Version <= idleRelease
		}},
		{"a database of every migration below done_by_checks", func(m migrations.Migration) bool {
			return m.Version < doneByChecksVersion
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := emptyStore(t)
			for _, migration := range all {
				if !tc.first(migration) {
					continue
				}
				if _, err := store.apply(ctx, migration); err != nil {
					t.Fatalf("apply %s: %v", migration.Name, err)
				}
			}
			version, err := store.SchemaVersion(ctx)
			if err != nil {
				t.Fatalf("read the schema version: %v", err)
			}
			// Every kind the schema admits where this database stands, seeded before the upgrade
			// runs, so the upgrade validates each list it writes over a row of each.
			seeded := 0
			for _, kind := range append(kinds, retiredOutboxKinds...) {
				if _, err := store.pool.Exec(ctx, insert, string(kind)); err == nil {
					seeded++
				}
			}
			if version > 0 && seeded == 0 {
				t.Fatalf("the schema at %d admitted no kind at all, so this case seeds nothing", version)
			}
			if _, err := store.Migrate(ctx); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			// The newest migration is this release's 20261206050310_gate_run (docs/kubernetes.md).
			if got, err := store.SchemaVersion(ctx); err != nil || got != gateRunVersion {
				t.Fatalf("schema version after upgrade = %d (%v), want %d", got, err, gateRunVersion)
			}
			// gated_steps_publish is one row per project, so the seeded rows go before the final
			// inserts, which would else be refused for that index rather than for the kind.
			if _, err := store.pool.Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("clear the seeded rows: %v", err)
			}
			for _, kind := range kinds {
				if _, err := store.pool.Exec(ctx, insert, string(kind)); err != nil {
					t.Errorf("an outbox row of kind %s: %v", kind, err)
				}
			}
			if _, err := store.pool.Exec(ctx, insert, "merge_holds_changed"); err == nil {
				t.Errorf("an outbox row of kind merge_holds_changed was admitted, want it refused: 20261129041016 and the lists above it leave it out")
			}
		})
	}
}
