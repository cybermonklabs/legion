package store

import (
	"context"
	"testing"
)

const phaseEntryVerbatimVersion = 20261114061900

func TestThePhaseEntryVerbatimMigrationLeavesEveryRowUnmarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseEntryVerbatimVersion-1)
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 3, 'in_progress', 'A', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry)
			values ('LEGION-208', 'architect', '', '', 0, '', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task)
			values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', '', 0, '', 4, 'Implement the change.')`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}

	migrateThrough(t, store, phaseEntryVerbatimVersion)
	for _, role := range []string{"architect", "implementer"} {
		var entry int64
		var verbatim bool
		if err := store.Pool().QueryRow(ctx, `select entry, entry_verbatim from phases where issue = 'LEGION-208' and role = $1`,
			role).Scan(&entry, &verbatim); err != nil {
			t.Fatalf("read the %s's row after the migration: %v", role, err)
		}
		if entry == 0 || verbatim {
			t.Fatalf("the %s's row after the migration = entry %d, sent as written %t; want the entry it stood on, unmarked: "+
				"no row of the release before this one is a resume's", role, entry, verbatim)
		}
	}
}
