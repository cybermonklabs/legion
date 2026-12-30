package store

import (
	"slices"
	"testing"
)

const dispatchRecoveryGenerationsVersion = 20261229130633

// TestTheDispatchRecoveryWayBackLetsTheNextUpgradeMakeTheSchemaAgain: the way back of
// dispatchRecoveryGenerationsVersion folds each published generation into the base tables, drops
// the recovery schema, and deletes its own row from schema_version. Migrate records a version it
// applied and skips a version already recorded, so a way back that left that row would make the
// next upgrade skip this file over a schema it no longer holds, and the first read of a recovery
// table would fail. The control is the upgrade count: the next upgrade applies this migration
// again, and the recovery tables and the mirror function read after it.
func TestTheDispatchRecoveryWayBackLetsTheNextUpgradeMakeTheSchemaAgain(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, dispatchRecoveryGenerationsVersion)
	execAll(t, st, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, status_seq)
			values ('ACME-1', 'ACME', 'todo', '{}', 4, 4)`,
		`insert into dispatch_recovery_generations (project, listing, state) values ('ACME', 'fixture', 'published')`,
		`insert into dispatch_recovery_rows (generation, key, seq, status, parent, blockers, labels, rank, claimed_by, claim_seq)
			select id, 'ACME-1', 9, 'done', null, '{}', '{}', '', '', 0 from dispatch_recovery_generations`)

	execAll(t, st, wayBackOf(t, dispatchRecoveryGenerationsVersion, "the release before the recovery mirror"))

	const versions = `select version::text from schema_version where version = $1`
	if got := rowsAsText(t, st, versions, dispatchRecoveryGenerationsVersion); len(got) != 0 {
		t.Fatalf("the version rows after the way back = %q; want none, so the next upgrade runs the file again", got)
	}
	const statuses = `select key || ' ' || status || ' at ' || status_seq::text from dispatch_issues order by key`
	if got, want := rowsAsText(t, st, statuses), []string{"ACME-1 done at 9"}; !slices.Equal(got, want) {
		t.Fatalf("the base table after the way back = %q; want %q folded out of the published generation", got, want)
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('dispatch_recovery_generations')::text, 'dropped')`); !slices.Equal(got, []string{"dropped"}) {
		t.Fatalf("the recovery tables after the way back = %q; want the way back to have dropped them", got)
	}

	if applied := migrateThrough(t, st, dispatchRecoveryGenerationsVersion); applied != 1 {
		t.Fatalf("the next upgrade applied %d migrations; want 1, this file again", applied)
	}
	if got := rowsAsText(t, st, `select count(*)::text from dispatch_recovery_generations`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the recovery generations after the next upgrade = %q; want an empty table the daemon can read", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from dispatch_recovery_rows`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the recovery rows after the next upgrade = %q; want an empty table the daemon can read", got)
	}
	if got := rowsAsText(t, st, `select status from dispatch_mirror_rows(array['ACME-1'])`); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("the mirror read after the next upgrade = %q; want the folded status of the base table", got)
	}
	if got, want := rowsAsText(t, st, statuses), []string{"ACME-1 done at 9"}; !slices.Equal(got, want) {
		t.Fatalf("the base table after the next upgrade = %q; want %q kept across the way back and the upgrade", got, want)
	}
}
