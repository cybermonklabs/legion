package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// migrateAllBut applies every embedded migration but versions, in version order: the database of
// the release before the one that adds versions, with each migration that sorts above them and
// landed beside it. A caller names each version it leaves out, and with each every version that
// depends on it: the merged-new-work migration alters the done-by-checks one's table of defects, so
// leaving out 20261201223437 leaves out 20261201223438 too, and the task copies' migration
// (migrations.TaskCopies) writes outbox_kind_check above both, so leaving out either leaves it
// out too: applied before them, it would not write the check last, as it does on every database.
// The outbox kinds' migration (migrations.OutboxKinds) replaces that check with a foreign key above
// all three, so leaving out any of them leaves it out too: applied before them, it would leave each
// to write the check again beside the foreign key.
func migrateAllBut(t *testing.T, store *Store, versions ...int) {
	t.Helper()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if slices.Contains(versions, migration.Version) {
			continue
		}
		if _, err := store.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
}

// verifyingOutboxKinds are the outbox kinds the done-by-checks migration (close_read and
// close_wait_publish) and the merged-new-work migration (merge_read) add. They are on no lane of
// record.OutboxLanes, so TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan, which
// reads its kinds from the lanes, leaves them out.
var verifyingOutboxKinds = []record.OutboxKind{"close_read", "close_wait_publish", "merge_read"}

// The outbox admits every kind of a lane, project_controller_publish and task_branch among them,
// and the three of verifyingOutboxKinds, and refuses merge_holds_changed, on each database shape
// that TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan builds, seeded and
// upgraded as it does them, and on one more: a database with every migration but
// 20261201223437_done_by_checks, 20261201223438_merged_new_work, the task copies'
// 20261202072600_task_copies and the outbox kinds' 20261202144739_outbox_kinds. That is the shape
// of a database of every migration below 20261201223437, since all four stand above every other
// migration, so the upgrade applies them after every other list, in version order, as a fresh
// database does.
// The task copies' 20261202072600 is the last migration that writes outbox_kind_check: it stands
// above the merged-new-work migration's 20261201223438, the done-by-checks 20261201223437, the
// controller publication's 20261201022639, the removal of the merge holds' 20261129041016, the
// run retros' 20261126164240, the state events' 20261126163320, the merge holds' 20261126110259,
// the basis seeds' 20261122154643, the design news's 20261119203047 and the merge forward's
// 20261119003157, which write it too. The outbox kinds' 20261202144739 stands above it, puts its
// list in the table outbox_kinds and replaces the check with a foreign key to that table. So that
// list is the last
// word on every shape: it must name every kind 20261201223438 names, which are those of
// 20261201022639, project_controller_publish among them, plus close_read, close_wait_publish and
// merge_read, beside its own task_branch, and it must not name merge_holds_changed. The four
// versions stand in thisRelease, so that the case of a database of every migration outside
// thisRelease applies each of them after every other list: the first three because the lists
// outside it leave out the four kinds, and the outbox kinds' because each list applied after it
// would write the check again beside the foreign key.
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
		{"a database main migrated", func(m migrations.Migration) bool { return !thisRelease[m.Version] }},
		{"a database at the idle release", func(m migrations.Migration) bool {
			return !thisRelease[m.Version] && m.Version <= idleRelease
		}},
		{"a database with every migration but done_by_checks, merged_new_work, task_copies and outbox_kinds", func(m migrations.Migration) bool {
			return m.Version != doneByChecksVersion && m.Version != mergedNewWorkVersion && m.Version != migrations.TaskCopies &&
				m.Version != migrations.OutboxKinds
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
