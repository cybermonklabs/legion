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
// leaving out 20261201223437 leaves out 20261201223438 too. Task copies (migrations.TaskCopies)
// writes outbox_kind_check above both, and pull requests by task depends on its plan_tasks.branch
// column. Leaving out either older check leaves out those two and agentMessageKindVersion too.
// Otherwise an older rewrite would become the last writer when the omitted migrations run.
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

// The task-copies outbox check admits every lane kind, project_controller_publish and task_branch
// among them, except agent_message, which a later migration adds. It admits the three kinds of
// verifyingOutboxKinds and refuses merge_holds_changed. Exercise the migration orders of
// TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan through task copies, plus one
// more: a database with every migration through task copies except done by checks, merged new
// work and task copies. The upgrade applies those three lists after controller publication's, in
// version order, as a fresh database does. The fixture leaves out the answer loop's
// 20261202074000, the only migration above task copies that rewrites outbox_kind_check. Pull
// requests by task, the other answer migrations and branch refusals write none, and they run.
func TestTheOutboxCheckAdmitsTheKindsOfTheCloseWhicheverOrderTheMigrationsRan(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	// Test the historical check, before the answer loop's migration rewrites it.
	all = slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version == agentMessageKindVersion })
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if kind != record.OutboxKindAgentMessage {
				kinds = append(kinds, kind)
			}
		}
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
		{"a database of every migration outside thisRelease", func(m migrations.Migration) bool { return !thisRelease[m.Version] }},
		{"a database at the idle release", func(m migrations.Migration) bool {
			return !thisRelease[m.Version] && m.Version <= idleRelease
		}},
		{"a database through task copies without the close-wait and task-copies migrations", func(m migrations.Migration) bool {
			return !slices.Contains(closeWaitUpgradeVersions, m.Version)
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
			if _, err := store.migrate(ctx, all); err != nil {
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
