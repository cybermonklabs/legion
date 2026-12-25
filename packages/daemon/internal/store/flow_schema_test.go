package store

import "testing"

func TestNoMigrationGivesAnIssueAFlowRestartObligation(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	got := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'issues' and column_name = 'flow_restart_owed'`)
	if len(got) != 0 {
		t.Fatalf("the issues table after every migration: got the columns %v, want no flow_restart_owed", got)
	}
}
