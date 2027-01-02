package store

import "testing"

const sandboxInspectionTablesDroppedVersion = 20270102131838

// The three tables of the sandbox lost-work check: the declines of an idle release, the pods no
// path could read and the confirmations a person gave that a pod's workspace may go. The daemon
// reads no git status and looks for no lost work in a sandbox, so it keeps none of them.
var sandboxInspectionTables = []string{"idle_release_declines", "workspace_no_reader_observations", "workspace_release_confirmations"}

func tableNamed(t *testing.T, st *Store, table string) string {
	t.Helper()
	return rowsAsText(t, st, `select coalesce(to_regclass($1)::text, '')`, "public."+table)[0]
}

// TestNoSandboxInspectionTableOutlivesTheMigrations migrates an empty database through every
// migration: none of the three sandbox inspection tables is left. The same read finds claims, a
// table the migrations keep, so an empty answer is not a read that finds nothing.
func TestNoSandboxInspectionTableOutlivesTheMigrations(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := tableNamed(t, st, "claims"); got != "claims" {
		t.Fatalf("the read of the kept table claims = %q, want claims: this test proves nothing", got)
	}
	for _, table := range sandboxInspectionTables {
		if got := tableNamed(t, st, table); got != "" {
			t.Errorf("after every migration the database holds %s, want no such table", got)
		}
	}
}
