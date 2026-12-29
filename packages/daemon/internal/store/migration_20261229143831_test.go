package store

import (
	"slices"
	"strings"
	"testing"
)

const keptForgottenVersion = 20261229143831

func TestTheKeptForgottenMigrationAndItsWayBackDropTheCompletenessMarksAlone(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, keptForgottenVersion-1)
	marks := func(when string, want ...string) {
		t.Helper()
		rows, err := st.Pool().Query(t.Context(), "select source from processed_events where event_id like 'catch-up%' order by source")
		if err != nil {
			t.Fatalf("read the marks %s: %v", when, err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var source string
			if err := rows.Scan(&source); err != nil {
				t.Fatalf("read a mark %s: %v", when, err)
			}
			got = append(got, source)
		}
		if err := rows.Err(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("the marks %s are %q (%v), want %q", when, got, err, want)
		}
	}
	write := `insert into processed_events (source, event_id) values ('kept-told', 'catch-up'), ('kept-forgotten', 'catch-up LEGION-1 ref'),
		('kept-forgotten-recorded', 'catch-up') on conflict do nothing`
	execAll(t, st, write)
	if applied := migrateThrough(t, st, keptForgottenVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want one", applied)
	}
	marks("after the migration", "kept-forgotten", "kept-told")
	execAll(t, st, write)
	block := wayBackOf(t, keptForgottenVersion, "the release before the daemon records what it forgets")
	if err := runWayBack(t, st, strings.ReplaceAll(block, "<PROJECT>", "LEGION")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	marks("after the way back", "kept-forgotten", "kept-told")
	if applied := migrateThrough(t, st, keptForgottenVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want one", applied)
	}
}
