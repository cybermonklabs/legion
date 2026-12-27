package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	olderStoreProject   = "OLDER"
	leaderVersion       = 20261222050643
	stopTimeVersion     = 20261121103000
	olderStoppedClaim   = "legion-legion-legion-1-implementer"
	olderRetiredClaim   = "legion-legion-legion-1-tester"
	olderStoppedClaimOf = "LEGION-1"
)

// A boot of a store an older release wrote converts it as it converts the 6ca8f1c4 store: a store
// before the leader table, one before the tree fence, one before the claims' session run, one
// before the claim columns stopped_at and step_suspended, which captures read, one before project
// pauses, one before the claims' served entry, and one that records only its first version, each
// apply every pending migration in the one transaction. Each store that holds claims captures its
// stopped claims as that release wrote them, under each statement whose column the store holds,
// and keeps the operator's stop of a claim with a session as a standing hold on the claim the boot
// leaves queued.
func TestTheBootConvertsAStoreOlderThanThe6ca8f1c4Release(t *testing.T) {
	t.Parallel()
	all := embedded(t)
	for _, row := range []struct {
		name    string
		through int
	}{
		{name: "control: the 6ca8f1c4 store", through: newestVersionThe6ca8f1c4DaemonEmbeds},
		{name: "a store before the leader table", through: leaderVersion - 1},
		{name: "a store before the tree fence", through: treeFenceVersion - 1},
		{name: "a store before the claims' session run", through: sessionRunVersion - 1},
		{name: "a store before the claim columns the captures read", through: stopTimeVersion - 1},
		{name: "a store before project pauses", through: projectPauseVersion - 1},
		{name: "a store before the claims' served entry", through: phaseEntryVersion - 1},
		{name: "a store that records only its first version", through: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := storeBefore(t, row.through)
			dsn := st.Pool().Config().ConnConfig.ConnString()
			claims := seedOlderStoreClaims(t, st)
			recordBoot(t, st, olderStoreProject)
			recorded := seedRecorded(t, st)
			pending := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool { return recorded[m.Version] })

			applied, err := bootingStore(t, dsn, olderStoreProject).MigrateForBoot(testwait.Context(t), olderStoreProject)

			if err != nil {
				t.Fatalf("the boot of a store through %d: %v", row.through, err)
			}
			if applied != len(pending) {
				t.Errorf("the boot applied %d migrations, want the %d the store had pending", applied, len(pending))
			}
			if got, want := schemaVersionRows(t, st), versionTexts(all); !slices.Equal(sortedTexts(got), want) {
				t.Errorf("schema_version records %d versions after the boot, want the %d embedded ones", len(got), len(want))
			}
			if got := rowsAsText(t, st, `select state from upgrade_cutover`); !slices.Equal(got, []string{"converted"}) {
				t.Errorf("upgrade_cutover holds %v, want one converted row", got)
			}
			if claims == nil {
				return
			}
			stopped := []string{"259:33", "301:52", "301:55"}
			if claims["stopped_at"] {
				stopped = append(stopped, "259:40")
			}
			if claims["step_suspended"] {
				stopped = append(stopped, "301:56")
			}
			retired := []string{"304:97"}
			if claims["retired_at_write_mark"] {
				retired = append(retired, "303:23")
			}
			for token, want := range map[string][]string{olderStoppedClaim: stopped, olderRetiredClaim: retired} {
				got := rowsAsText(t, st, `select statement from upgrade_captured_rows where relation = 'claims' and row_key = $1`, token)
				if !slices.Equal(sortedTexts(got), sortedTexts(want)) {
					t.Errorf("the claim %s is captured under %v, want %v", token, sortedTexts(got), sortedTexts(want))
				}
			}
			if got := rowsAsText(t, st, `select distinct row_image->>'suspended_by' from upgrade_captured_rows
				where relation = 'claims' and row_key = $1`, olderStoppedClaim); !slices.Equal(got, []string{"operator"}) {
				t.Errorf("the stopped claim is captured with the sources %v, want the operator its release wrote", got)
			}
			if got := rowsAsText(t, st, `select state from claims where token = $1`, olderStoppedClaim); !slices.Equal(got, []string{"queued"}) {
				t.Errorf("the operator-stopped claim is %v after the boot, want it queued", got)
			}
			if got, want := rowsAsText(t, st, `select class || ' ' || session || ' ' || (consumed_at is null)::text from claim_holds
				where token = $1`, olderStoppedClaim), []string{"operator ses_" + olderStoppedClaim + " true"}; !slices.Equal(got, want) {
				t.Errorf("the operator-stopped claim's holds after the boot are %q, want %q", got, want)
			}
		})
	}
}

func seedOlderStoreClaims(t *testing.T, st *Store) map[string]bool {
	t.Helper()
	if got := rowsAsText(t, st, `select (to_regclass('claims') is not null)::text`); !slices.Equal(got, []string{"true"}) {
		return nil
	}
	claims := columnsOf(t, st, "claims")
	insertKnown(t, st, "issues", map[string]string{
		"key": "'" + olderStoppedClaimOf + "'", "tree": "'" + olderStoppedClaimOf + "'", "project": "'LEGION'",
		"title": "'a stopped issue'", "phase": "'implementing'", "generation": "1", "status": "'in_progress'",
		"rank": "'A'", "last_dispatch_seq": "1", "tree_generation": "1",
	})
	for token, state := range map[string]map[string]string{
		olderStoppedClaim: {"role": "'implementer'", "state": "'suspended'", "suspended_by": "'operator'",
			"step_suspended": "true", "stopped_at": "'2026-12-20T07:00:00Z'"},
		olderRetiredClaim: {"role": "'tester'", "state": "'retired'", "retired_at_write_mark": "50"},
	} {
		values := map[string]string{
			"token": "'" + token + "'", "project": "'legion'", "tree": "'" + olderStoppedClaimOf + "'",
			"issue": "'" + olderStoppedClaimOf + "'", "generation": "1", "session": "'ses_" + token + "'",
			"session_file": "'ses_" + token + ".jsonl'", "launch_failures": "0", "prompt_failures": "0",
			"prompt_retires": "0", "uncertain_streak": "0",
		}
		maps.Copy(values, state)
		insertKnown(t, st, "claims", values)
	}
	return claims
}

func columnsOf(t *testing.T, st *Store, table string) map[string]bool {
	t.Helper()
	columns := map[string]bool{}
	for _, name := range rowsAsText(t, st, `select a.attname::text from pg_attribute a
		where a.attrelid = to_regclass($1) and a.attnum > 0 and not a.attisdropped`, table) {
		columns[name] = true
	}
	if len(columns) == 0 {
		t.Fatalf("the store holds no table %s", table)
	}
	return columns
}

func insertKnown(t *testing.T, st *Store, table string, values map[string]string) {
	t.Helper()
	present := columnsOf(t, st, table)
	var names, exprs []string
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if present[name] {
			names = append(names, name)
			exprs = append(exprs, values[name])
		}
	}
	execAll(t, st, "insert into "+table+" ("+strings.Join(names, ", ")+") values ("+strings.Join(exprs, ", ")+")")
}
