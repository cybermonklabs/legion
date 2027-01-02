package store

import (
	"slices"
	"testing"
)

const sandboxMovesVersion = 20270102040900

// The migration adds sandbox_moves, and its way back drops it and leaves the schema as before.
func TestTheSandboxMovesMigrationAddsTheTableAndItsWayBackDropsIt(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, sandboxMovesVersion-1)
	before := schemaShape(t, st)
	if applied := migrateThrough(t, st, sandboxMovesVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want one", applied)
	}
	execAll(t, st, `insert into sandbox_moves (sandbox_uid, project, sandbox, kind, issue, phase, record)
		values ('uid-1', 'INFRA', 'legion-infra-infra-1', 'issue', 'INFRA-1', 'listed', '{}')`)
	if got := rowsAsText(t, st, `select sandbox || ' ' || phase from sandbox_moves`); !slices.Equal(got, []string{"legion-infra-infra-1 listed"}) {
		t.Fatalf("the table reads %q", got)
	}
	if err := runWayBack(t, st, wayBackOf(t, sandboxMovesVersion, "the release before the move records")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		t.Fatalf("the schema after the way back is\n%q\nwant the schema before the migration\n%q", got, before)
	}
}

// A write of a move record goes over the phase it read and no other, and a first write goes only
