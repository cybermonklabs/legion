package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	emergencyBaseOutcomesVersion = 20261225192954
	ordinaryBaseOutcomesVersion  = 20261227195956
)

// These were the table and ledger row left by the emergency release.
const emergencyBaseOutcomesTable = `create table base_merge_read_outcomes (
  outbox_id bigint not null references outbox(id) on delete cascade,
  repo text not null,
  number integer not null,
  outcome text not null check (outcome in ('answered', 'no_answer', 'superseded')),
  primary key (outbox_id, repo, number)
)`

const recordEmergencyBaseOutcomes = `insert into schema_version (version, applied_at)
values (20261225192954, '2026-12-26 07:59:00+00')`

func storeBeforeOrdinaryBaseOutcomes(t *testing.T) *Store {
	t.Helper()
	st := emptyStore(t)
	base := slices.DeleteFunc(slices.Clone(migrationsThrough(t, ordinaryBaseOutcomesVersion-1)), func(m migrations.Migration) bool {
		return m.Version == emergencyBaseOutcomesVersion
	})
	if n, err := st.migrate(t.Context(), base); err != nil || n != len(base) {
		t.Fatalf("migrate the base: applied %d of %d, error %v", n, len(base), err)
	}
	return st
}

func TestBaseReadOutcomesMigrationCreatesOrAdoptsAndUnwinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		emergency bool
	}{
		{name: "ordinary"},
		{name: "emergency", emergency: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storeBeforeOrdinaryBaseOutcomes(t)
			execAll(t, st, `insert into outbox(id, kind, issue, payload, attempts, next_at, last_error)
values (42, 'base_merge_read', 'LEGION-1', '{"base":"main","pulls":[{"repo":"acme/widget","number":7},{"repo":"acme/widget","number":3},{"repo":"acme/widget","number":5}]}', 2, now(), '')`)
			seedOutcomes := `insert into base_merge_read_outcomes values (42, 'acme/widget', 3, 'no_answer'), (42, 'acme/widget', 7, 'answered')`
			if tc.emergency {
				execAll(t, st, emergencyBaseOutcomesTable, recordEmergencyBaseOutcomes, seedOutcomes)
			}
			ctx := t.Context()
			readPulls := func(want ...string) {
				t.Helper()
				if got := rowsAsText(t, st, `select (p->>'number') || ':' || coalesce(p->>'outcome', '')
from outbox, jsonb_array_elements(payload->'pulls') with ordinality as pulls(p, pos)
where id = 42 order by pos`); !slices.Equal(got, want) {
					t.Fatalf("queued pulls = %v, want %v", got, want)
				}
			}
			readOutcomes := func() {
				t.Helper()
				if got := rowsAsText(t, st, `select number || ':' || outcome from base_merge_read_outcomes order by number`); !slices.Equal(got, []string{"3:no_answer", "7:answered"}) {
					t.Fatalf("saved outcomes = %v", got)
				}
			}
			readVersions := func(want ...string) {
				t.Helper()
				if got := rowsAsText(t, st, `select version::text from schema_version where version in ($1, $2) order by version`, emergencyBaseOutcomesVersion, ordinaryBaseOutcomesVersion); !slices.Equal(got, want) {
					t.Fatalf("base outcomes versions = %v, want %v", got, want)
				}
			}
			if n, err := st.Migrate(ctx); err != nil || n != 1 {
				t.Fatalf("upgrade applied %d migrations, want 1: %v", n, err)
			}
			if tc.emergency {
				readVersions("20261225192954", "20261227195956")
			} else {
				readVersions("20261227195956")
				execAll(t, st, seedOutcomes)
			}
			if n, err := st.Migrate(ctx); err != nil || n != 0 {
				t.Fatalf("repeat applied %d migrations, want none: %v", n, err)
			}
			readOutcomes()
			readPulls("7:", "3:", "5:")

			back, err := migrations.WayBack(ordinaryBaseOutcomesVersion)
			if err != nil {
				t.Fatal(err)
			}
			execAll(t, st, back, back)
			if tc.emergency {
				readVersions("20261225192954")
				readOutcomes()
				readPulls("7:", "3:", "5:")
				if got := rowsAsText(t, st, `select (applied_at = '2026-12-26 07:59:00+00')::text from schema_version where version = 20261225192954`); !slices.Equal(got, []string{"true"}) {
					t.Fatalf("way back changed the emergency ledger row: %v", got)
				}
			} else {
				readVersions()
				readPulls("7:answered", "3:no_answer", "5:")
				if got := rowsAsText(t, st, `select (to_regclass('base_merge_read_outcomes') is null)::text`); !slices.Equal(got, []string{"true"}) {
					t.Fatalf("table absent after rollback = %v", got)
				}
			}

			// Drop the real commit response on roll-forward, then retry on a new
			// connection. The database's committed version, not the reply, wins.
			proxied, fault := testdb.CommitFaults(t, st.Pool().Config().ConnString())
			faulted, err := Open(ctx, proxied)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(faulted.Close)
			fired := fault.Cut("insert into schema_version", testdb.CutAfterCommit)
			_, _ = faulted.Migrate(ctx)
			testdb.Met(t, fired)
			if n, err := st.Migrate(ctx); err != nil || n != 0 {
				t.Fatalf("retry after the commit reply was lost applied %d migrations, want 0: %v", n, err)
			}
			if tc.emergency {
				readVersions("20261225192954", "20261227195956")
				readOutcomes()
				readPulls("7:", "3:", "5:")
				legacyBack, err := migrations.WayBack(emergencyBaseOutcomesVersion)
				if err != nil {
					t.Fatal(err)
				}
				execAll(t, st, back, legacyBack)
				readVersions()
			}
			readPulls("7:answered", "3:no_answer", "5:")
		})
	}
}

func TestBaseReadOutcomesMigrationRefusesInconsistentEmergencyState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sql  []string
		want string
	}{
		{"a table without the old ledger row", []string{emergencyBaseOutcomesTable}, "does not match the emergency migration record"},
		{"an old ledger row without a table", []string{recordEmergencyBaseOutcomes}, "does not match the emergency migration record"},
		{"a table with the wrong cascade", []string{recordEmergencyBaseOutcomes, strings.Replace(emergencyBaseOutcomesTable, " on delete cascade", "", 1)}, "does not match the emergency schema"},
		{"a table with the wrong outcomes", []string{recordEmergencyBaseOutcomes, strings.Replace(emergencyBaseOutcomesTable, "'superseded'", "'retry'", 1)}, "does not match the emergency schema"},
		{"a table with an extra column", []string{recordEmergencyBaseOutcomes, emergencyBaseOutcomesTable, `alter table base_merge_read_outcomes add column stray text`}, "does not match the emergency schema"},
		{"a table with unvalidated nullability", []string{recordEmergencyBaseOutcomes, emergencyBaseOutcomesTable,
			`alter table base_merge_read_outcomes alter column outcome drop not null`,
			`alter table base_merge_read_outcomes add constraint outcome_nn not null outcome not valid`}, "does not match the emergency schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storeBeforeOrdinaryBaseOutcomes(t)
			execAll(t, st, tc.sql...)
			readState := func() []string {
				return rowsAsText(t, st, `select coalesce(to_regclass('base_merge_read_outcomes')::oid, 0)::text
union all select version::text from schema_version order by 1`)
			}
			before := readState()
			if n, err := st.Migrate(t.Context()); n != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("migration applied %d, error %v; want refusal containing %q", n, err, tc.want)
			}
			if after := readState(); !slices.Equal(before, after) {
				t.Fatal("the failed adoption changed the relation or migration history")
			}
		})
	}
}
