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
// leaving out 20261201223437 leaves out 20261201223438 too. On this branch the kind check after
// the merge holds (kindsAfterTheMergeHoldsVersion) stands above both and writes outbox_kind_check
// last, so a database that lacks one of main's two never recorded it either, and a caller that
// leaves out one of them leaves it out too.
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

// recordKindCheckVersion records this branch's kind check after the merge holds
// (kindsAfterTheMergeHoldsVersion) on store without applying it: the row a way back of main's
// leaves standing on a database this release migrated, since that migration carries no way back
// and its version stays recorded above main's (its file says so). A store that migrateAllBut
// built without that migration, with this row, is the store such a way back ends at.
func recordKindCheckVersion(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool().Exec(t.Context(), "insert into schema_version (version) values ($1::bigint)", kindsAfterTheMergeHoldsVersion); err != nil {
		t.Fatalf("record the version of the kind check after the merge holds: %v", err)
	}
}

// verifyingOutboxKinds are the outbox kinds the done-by-checks migration (close_read and
// close_wait_publish) and the merged-new-work migration (merge_read) add. They are on no lane of
// record.OutboxLanes, so TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan, which
// reads its kinds from the lanes, leaves them out.
var verifyingOutboxKinds = []record.OutboxKind{"close_read", "close_wait_publish", "merge_read"}

// The outbox check admits every kind of a lane, project_controller_publish among them, and the
// three of verifyingOutboxKinds, and refuses merge_holds_changed, on each database shape that
// TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan builds, seeded and upgraded as it
// does them, and on one more: a database with every migration but
// 20261201223437_done_by_checks, 20261201223438_merged_new_work and this branch's
// 20261202111609_outbox_kinds_after_the_merge_holds. That is the shape of a database main
// migrated before the two, since all three stand above every other migration, so the upgrade
// applies them after main's lists, as a fresh database does.
// This branch's 20261202111609 is the last migration that writes outbox_kind_check: it stands
// above the merged-new-work migration's 20261201223438, the done-by-checks 20261201223437, the
// controller publication's 20261201022639, the removal of the merge holds' 20261129041016, the run
// retros' 20261126164240, the state events' 20261126163320, the merge holds' 20261126110259,
// main's 20261122154643, the design news's 20261119203047 and main's 20261119003157, which write
// it too. So its list is the last word on every shape: it must name every kind 20261201223438
// names, project_controller_publish, close_read, close_wait_publish and merge_read among them, and
// it must not name merge_holds_changed. All three versions stand in thisRelease, since a database
// main migrated runs each of them after main's earlier lists, which leave out the three kinds.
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
		{"a database with every migration but done_by_checks, merged_new_work and the kind check after the merge holds", func(m migrations.Migration) bool {
			return m.Version != doneByChecksVersion && m.Version != mergedNewWorkVersion && m.Version != kindsAfterTheMergeHoldsVersion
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
