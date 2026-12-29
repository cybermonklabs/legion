package store

import (
	"reflect"
	"slices"
	"testing"
)

const (
	checkStatesDroppedVersion = 20261228153530
	checkStatesDroppedRelease = "the release that keeps no copy of the state of a check"
)

const (
	checkStateTables = `select coalesce(to_regclass(name)::text, '') from unnest(array['check_states', 'check_state_sets'])
		with ordinality as listed(name, place) order by place`
	checkStateTriggers = `select pg_get_triggerdef(t.oid) from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace and c.relname in ('check_states', 'check_state_sets')
		order by 1`
	checkStateRows = `select row((select count(*) from check_states), (select count(*) from check_state_sets))::text`
)

func seedCheckStates(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st,
		`insert into check_states (issue, repo, head, check_id, state, reason, roles, ci_case, dispatch_seq)
			values ('ACME-1', 'acme/widgets', 'h', 'k1', 'no', 'fail', '{implementer}', 'failure', 5)`,
		`insert into check_state_sets (issue, repo, head, checks, dispatch_seq) values ('ACME-1', 'acme/widgets', 'h', '{k1}', 5)`)
}

func checkStatesShape(t *testing.T, st *Store) []string {
	t.Helper()
	return append(schemaShape(t, st), rowsAsText(t, st, checkStateTriggers)...)
}

func TestTheUpgradeDropsTheCheckStatesAndItsWayBackMakesThemAgainEmpty(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, checkStatesDroppedVersion-1)
	seedCheckStates(t, st)
	if got, want := rowsAsText(t, st, checkStateTables), []string{"check_states", "check_state_sets"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables before the upgrade = %v, want %v", got, want)
	}
	if got, want := rowsAsText(t, st, checkStateRows), []string{"(1,1)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(check_states, check_state_sets) before the upgrade = %v, want %v: this test would pass while dropping nothing", got, want)
	}
	if got := rowsAsText(t, st, checkStateTriggers); len(got) != 4 {
		t.Fatalf("the triggers of both tables before the upgrade = %q, want the row and truncate triggers of the write fence on each", got)
	}
	before := checkStatesShape(t, st)

	if applied := migrateThrough(t, st, checkStatesDroppedVersion); applied != 1 {
		t.Fatalf("migrate through the dropped check states applied %d migrations, want this one", applied)
	}
	if got, want := rowsAsText(t, st, checkStateTables), []string{"", ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables after the upgrade = %v, want neither", got)
	}

	conn := openWayBackConn(t, st)
	block := wayBackOf(t, checkStatesDroppedVersion, checkStatesDroppedRelease)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := timesRecorded(t, st, checkStatesDroppedVersion); got != 0 {
			t.Fatalf("after run %d of the way back schema_version holds %d rows of this migration, want none", run, got)
		}
		if got, want := rowsAsText(t, st, checkStateTables), []string{"check_states", "check_state_sets"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the tables after run %d of the way back = %v, want both", run, got)
		}
		if got, want := rowsAsText(t, st, checkStateRows), []string{"(0,0)"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("(check_states, check_state_sets) after run %d of the way back = %v, want %v: both tables empty", run, got, want)
		}
		if got := checkStatesShape(t, st); !slices.Equal(got, before) {
			extra, missing := shapeDiff(got, before)
			t.Fatalf("run %d of the way back left a schema other than the release before's: extra %q, missing %q", run, extra, missing)
		}
	}
	seedCheckStates(t, st)

	if applied := migrateThrough(t, st, checkStatesDroppedVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", applied)
	}
	if got, want := rowsAsText(t, st, checkStateTables), []string{"", ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables after the roll forward = %v, want neither", got)
	}
}
