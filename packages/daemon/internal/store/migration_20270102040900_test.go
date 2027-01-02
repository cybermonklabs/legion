package store

import (
	"encoding/json"
	"errors"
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
// where no record is stored.
func TestAMoveRecordIsWrittenOnlyOverThePhaseItRead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	move := SandboxMove{SandboxUID: "uid-7", Project: "infra", Sandbox: "legion-infra-infra-7", Kind: "issue", Issue: "INFRA-7",
		Phase: "listed", Record: json.RawMessage(`{"Phase":"listed"}`)}
	if err := st.WriteSandboxMove(ctx, move, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSandboxMove(ctx, move, ""); !errors.Is(err, ErrSandboxMoveChanged) {
		t.Fatalf("a second first write: %v, want ErrSandboxMoveChanged", err)
	}
	fenced := move
	fenced.Phase, fenced.Record = "fenced", json.RawMessage(`{"Phase":"fenced"}`)
	if err := st.WriteSandboxMove(ctx, fenced, "listed"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSandboxMove(ctx, fenced, "listed"); !errors.Is(err, ErrSandboxMoveChanged) {
		t.Fatalf("a write over a phase it did not read: %v, want ErrSandboxMoveChanged", err)
	}
	unfinished, err := st.HasUnfinishedSandboxMove(ctx, "INFRA")
	if err != nil || !unfinished {
		t.Fatalf("unfinished %t, %v, want true", unfinished, err)
	}
	deleted := fenced
	deleted.Phase = "deleted"
	if err := st.WriteSandboxMove(ctx, deleted, "fenced"); err != nil {
		t.Fatal(err)
	}
	moves, err := st.ReadSandboxMoves(ctx, "INFRA")
	if err != nil || len(moves) != 1 || moves[0].Phase != "deleted" || moves[0].Project != "INFRA" {
		t.Fatalf("moves %+v, %v", moves, err)
	}
	if unfinished, err := st.HasUnfinishedSandboxMove(ctx, "INFRA"); err != nil || unfinished {
		t.Fatalf("unfinished %t, %v, want false", unfinished, err)
	}
	if err := st.WriteSandboxMove(ctx, SandboxMove{SandboxUID: "uid-8", Project: "INFRA", Sandbox: "x", Kind: "controller", Issue: "INFRA-8",
		Phase: "listed", Record: json.RawMessage(`{}`)}, ""); err == nil {
		t.Fatal("a controller's record that names an issue was taken")
	}
}
