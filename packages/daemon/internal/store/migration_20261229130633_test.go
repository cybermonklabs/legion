package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// TestAnInterruptedDispatchRecoveryWayBackKeepsTheSchemaAndItsVersionTogether: the runbook runs a
// way back with psql -X -v ON_ERROR_STOP=1, which sends each statement on its own and commits each
// one it finishes. A way back of separate statements that fails at its last one, the delete of its
// version row, would leave the drops before it committed: the schema gone and the version still
// recorded, so the next upgrade would skip the file over a schema it no longer holds. The way back
// is one DO statement, so that failure takes back the drops with it. A planted trigger fails that
// delete. The two callers each keep the schema and the version row together: psql as the runbook
// runs it, and a caller that runs the way back inside a transaction of its own
// (TestDispatchRecoveryPublishesWholeGenerationsAndRollsBackOnlyPublishedRows), whose rollback must
// still take back a way back that succeeded, which a COMMIT in the block would have made final.
// The controls: the trigger's count shows both failing runs reached the delete after the drops,
// psql exits with its error status on the planted failure, and with the trigger gone the same psql
// run drops the schema and the version row and the next upgrade applies the file again.
func TestAnInterruptedDispatchRecoveryWayBackKeepsTheSchemaAndItsVersionTogether(t *testing.T) {
	t.Parallel()
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Fatalf("find psql, which the runbook runs a way back with: %v", err)
	}
	st := emptyStore(t)
	migrateThrough(t, st, dispatchRecoveryGenerationsVersion)
	wayBack := wayBackOf(t, dispatchRecoveryGenerationsVersion, "the release before the recovery mirror")
	execAll(t, st, `create sequence way_back_ledger_deletes`,
		`create function fail_the_way_back_ledger_delete() returns trigger language plpgsql as $$
		begin
			perform nextval('way_back_ledger_deletes');
			raise exception 'the planted failure of the delete of the way back''s version row';
		end
		$$`,
		`create trigger fail_the_way_back_ledger_delete before delete on schema_version
			for each row when (old.version = 20261229130633) execute function fail_the_way_back_ledger_delete()`)
	const together = `select coalesce(to_regclass('dispatch_recovery_generations')::text, 'dropped') || ' ' ||
		(select count(*) from schema_version where version = 20261229130633)::text`
	const intact, rolledBack = "dispatch_recovery_generations 1", "dropped 0"

	exit, output := runWayBackWithPsql(t, psql, st, wayBack)
	if exit == 0 {
		t.Fatalf("psql exited 0 on the planted failure of the delete, so the run proves nothing:\n%s", output)
	}
	if got := rowsAsText(t, st, together); !slices.Equal(got, []string{intact}) {
		t.Fatalf("psql -X -v ON_ERROR_STOP=1 failed at the delete of the version row (exit %d) and left %q; want %q: the schema and its version row stand or go together\n%s",
			exit, got, intact, output)
	}
	t.Logf("psql -X -v ON_ERROR_STOP=1 on the planted failure: exit %d, schema and version row %q\n%s", exit, rowsAsText(t, st, together), output)

	ctx := t.Context()
	caller := openWayBackConn(t, st).conn
	tx, err := caller.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, failed := tx.Exec(ctx, wayBack)
	_ = tx.Rollback(ctx)
	if failed == nil {
		t.Fatal("the way back inside a caller's transaction passed the planted failure, so the run proves nothing")
	}
	if got := rowsAsText(t, st, together); !slices.Equal(got, []string{intact}) {
		t.Fatalf("the way back inside a caller's transaction failed at the delete (%v) and left %q; want %q", failed, got, intact)
	}
	t.Logf("the way back inside a caller's transaction on the planted failure: %v; schema and version row %q", failed, rowsAsText(t, st, together))
	if got := rowsAsText(t, st, `select last_value::text from way_back_ledger_deletes`); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("the planted trigger fired %q times; want 2, once in each failing run, after the drops", got)
	}

	execAll(t, st, `drop trigger fail_the_way_back_ledger_delete on schema_version`)
	tx, err = caller.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, wayBack); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("the way back inside a caller's transaction with no planted failure: %v", err)
	}
	var inside string
	if err := tx.QueryRow(ctx, together).Scan(&inside); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("read the schema inside the caller's transaction after the way back: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the caller's transaction after the way back: %v", err)
	}
	if inside != rolledBack {
		t.Fatalf("inside the caller's transaction the way back left %q; want %q", inside, rolledBack)
	}
	if got := rowsAsText(t, st, together); !slices.Equal(got, []string{intact}) {
		t.Fatalf("the caller rolled back its transaction after the way back and the database holds %q; want %q: the way back committed the caller's transaction", got, intact)
	}

	if exit, output := runWayBackWithPsql(t, psql, st, wayBack); exit != 0 {
		t.Fatalf("psql ran the way back with no planted failure and exited %d:\n%s", exit, output)
	}
	if got := rowsAsText(t, st, together); !slices.Equal(got, []string{rolledBack}) {
		t.Fatalf("psql ran the way back and left %q; want %q", got, rolledBack)
	}
	if applied := migrateThrough(t, st, dispatchRecoveryGenerationsVersion); applied != 1 {
		t.Fatalf("the next upgrade applied %d migrations; want 1, this file again", applied)
	}
	if got := rowsAsText(t, st, together); !slices.Equal(got, []string{intact}) {
		t.Fatalf("the next upgrade left %q; want %q", got, intact)
	}
}

// runWayBackWithPsql runs block through psql on the store's database as the runbook does
// (docs/kubernetes/the-ways-back-a-rollback-runs.md, step 5), and returns psql's exit status and
// what it wrote.
func runWayBackWithPsql(t *testing.T, psql string, st *Store, block string) (int, string) {
	t.Helper()
	config := st.Pool().Config().ConnConfig
	command := exec.CommandContext(t.Context(), psql,
		fmt.Sprintf("host=%s port=%d dbname=%s user=%s sslmode=disable", config.Host, config.Port, config.Database, config.User),
		"-X", "-v", "ON_ERROR_STOP=1")
	command.Env = append(os.Environ(), "PGPASSWORD="+config.Password, "PGCONNECT_TIMEOUT=10")
	command.Stdin = bytes.NewBufferString(block)
	output, err := command.CombinedOutput()
	if exited := (*exec.ExitError)(nil); errors.As(err, &exited) {
		return exited.ExitCode(), string(output)
	}
	if err != nil {
		t.Fatalf("run psql: %v\n%s", err, output)
	}
	return 0, string(output)
}
