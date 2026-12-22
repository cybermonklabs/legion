package store

import (
	"reflect"
	"testing"
)

// 20261221181800 adds issue_plans.carried_task_attestations, the attestation rules a plan a next
// change carried brings from the run it came from. It is additive: every row the release before
// wrote reads null, no row is rewritten, and a row inserted as the release before inserts one,
// naming none of the column, reads null, so a daemon one release older still reads and writes the
// table; a row written after reads what it was written with. Its way back, run with the daemon
// stopped, drops the column and deletes its version row, twice without failing; a roll forward then
// adds the column again, every row null.
//
// The faults it catches are a migration that backfills or rewrites a row before it, a column an
// older daemon's insert cannot omit (a not-null column with no default), one that drops a value
// written after it, a way back that keeps the column or the version row, under which a roll forward
// fails or skips the column, and one that fails run a second time.
func TestTheCarriedAttestationsMigrationLeavesEveryRowBeforeItNull(t *testing.T) {
	t.Parallel()
	const version = 20261221181800
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const rules = `select generation::text || ' ' || coalesce(carried_task_attestations::text, 'null') from issue_plans
		where issue = 'LEGION-2' order by generation`
	const column = `select count(*)::text from information_schema.columns where table_name = 'issue_plans' and column_name = 'carried_task_attestations'`
	const recorded = `select count(*)::text from schema_version where version = 20261221181800`
	plan := func(generation int) {
		t.Helper()
		exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-2', $1, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`, generation)
	}
	plan(1)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, rules), []string{"1 null"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rules after the migration = %v, want %v: a row before it carries none", got, want)
	}
	plan(2)
	plan(3)
	exec(`update issue_plans set carried_task_attestations = true where issue = 'LEGION-2' and generation = 3`)
	if got, want := rowsAsText(t, st, rules), []string{"1 null", "2 null", "3 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rules after generation 3's carry = %v, want %v: a row inserted as the release before inserts reads null", got, want)
	}

	wayBack := wayBackOf(t, version, "the release that carries a plan's attestation rules into a next change")
	for run := 1; run <= 2; run++ {
		exec(wayBack)
		if got := append(rowsAsText(t, st, column), rowsAsText(t, st, recorded)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
			t.Fatalf("run %d of the way back leaves the column and the version row = %v, want neither", run, got)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, rules), []string{"1 null", "2 null", "3 null"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rules after a roll forward = %v, want %v", got, want)
	}

	// Up, back and up again on a database just below it, with nothing lost (roundTrip).
	fresh := emptyStore(t)
	migrateThrough(t, fresh, version-1)
	if backExtra, backMissing, againExtra, againMissing := roundTrip(t, fresh, version, wayBack); len(backExtra)+len(backMissing)+len(againExtra)+len(againMissing) > 0 {
		t.Fatalf("the round trip of %d: after the way back %v extra and %v missing; after the migration again %v extra and %v missing",
			version, backExtra, backMissing, againExtra, againMissing)
	}
}
