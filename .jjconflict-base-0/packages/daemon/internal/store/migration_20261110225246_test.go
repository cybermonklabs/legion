package store

import (
	"context"
	"strings"
	"testing"
)

// backwardMovesVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const backwardMovesVersion = 20261110225246

// The counts of the moves back a hook's prompt is fired by ride on the implementer's phase row. A
// write naming a column that does not exist is refused, so before the migration neither count can
// be written: that refusal is the negative control, read before it. The counts arrive empty on a
// row recorded before the migration, which is the deploy's own reading: no count is filled in from
// the past, and no row has told a cap.
func TestThePhaseTakesItsCountsOfMovesBackWith20261110225246(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, backwardMovesVersion-1)
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict)
			values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', '', 2, '')`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}
	_, err := store.Pool().Exec(ctx,
		`update phases set backward_moves = '{"testing-implementing": 1}'::jsonb, cap_told = 3 where issue = 'LEGION-208' and role = 'implementer'`)
	if err == nil || !strings.Contains(err.Error(), "backward_moves") {
		t.Fatalf("counting a move back before the migration = %v, want the column to be unknown", err)
	}
	t.Logf("before the migration the count is refused: %v", err)

	// Through this migration alone: the round counts leave the record at 20261217084908.
	migrateThrough(t, store, backwardMovesVersion)

	var moves string
	var capTold, rounds int
	if err := store.Pool().QueryRow(ctx,
		"select backward_moves::text, cap_told, rounds from phases where issue = 'LEGION-208' and role = 'implementer'").Scan(&moves, &capTold, &rounds); err != nil {
		t.Fatalf("read the phases row after the migration: %v", err)
	}
	if moves != "{}" || capTold != 0 || rounds != 2 {
		t.Fatalf("the row recorded before the migration reads backward_moves=%s cap_told=%d rounds=%d, want {} and 0 beside the two rounds it already had: no count is filled in from the past",
			moves, capTold, rounds)
	}
	if _, err := store.Pool().Exec(ctx,
		`update phases set backward_moves = '{"testing-implementing": 1}'::jsonb, cap_told = 3 where issue = 'LEGION-208' and role = 'implementer'`); err != nil {
		t.Fatalf("count a move back after the migration: %v", err)
	}
	if err := store.Pool().QueryRow(ctx,
		"select backward_moves::text, cap_told from phases where issue = 'LEGION-208' and role = 'implementer'").Scan(&moves, &capTold); err != nil {
		t.Fatalf("read the counted move back: %v", err)
	}
	if !strings.Contains(moves, "testing-implementing") || capTold != 3 {
		t.Fatalf("after counting one move back the row reads backward_moves=%s cap_told=%d, want the pair counted and the cap told", moves, capTold)
	}
}
