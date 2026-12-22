package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// A database that ran an earlier build of 20261222161319_blocker_merge_reads already holds its
// tables, and blocker_merge_reads still carries the fence triggers that build gave it. The
// migration then runs again over them: it creates each table only where it is absent, drops the
// triggers of blocker_merge_reads, which the fence leaves open, and replaces the acceptances'.
// The control is the migration with a plain `create table` or `create trigger`, which stops on
// "already exists".
func TestTheBlockerMergeMigrationRunsAgainOverAnEarlierBuildsTables(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var migration migrations.Migration
	for _, candidate := range all {
		if candidate.Version == blockerMergeReadsVersion {
			migration = candidate
		}
	}
	if migration.Version == 0 {
		t.Fatalf("no embedded migration is version %d", blockerMergeReadsVersion)
	}
	store := emptyStore(t)
	if _, err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	execAll(t, store,
		`create trigger blocker_merge_reads_tree_fence after insert or update or delete on blocker_merge_reads
			for each row execute function legion_tree_fence('issue', 'issue')`,
		`create trigger blocker_merge_reads_truncate_fence before truncate on blocker_merge_reads
			for each statement execute function legion_tree_fence()`)
	if _, err := store.Pool().Exec(t.Context(), migration.SQL); err != nil {
		t.Fatalf("run %s again over an earlier build's tables: %v", migration.Name, err)
	}
	const triggers = `select c.relname || ' ' || t.tgname from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relname in ('blocker_merge_reads', 'blocker_merge_acceptances') and not t.tgisinternal order by 1`
	want := []string{
		"blocker_merge_acceptances blocker_merge_acceptances_tree_fence",
		"blocker_merge_acceptances blocker_merge_acceptances_truncate_fence",
	}
	if got := rowsAsText(t, store, triggers); !reflect.DeepEqual(got, want) {
		t.Fatalf("the triggers after the second run = %q, want the acceptances' fence triggers alone: %q", got, want)
	}
}
