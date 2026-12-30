package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const issueTodoMoveSeqVersion = 20261228153523

const issueTodoMoveSeqRelease = "the release that records an issue's own move back to todo"

func TestTheIssueTodoMoveSeqMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueTodoMoveSeqVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'done', 2, 'todo', 'todo', 'A', 4)`)

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issueTodoMoveSeqVersion, wayBackOf(t, issueTodoMoveSeqVersion, issueTodoMoveSeqRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select key || ' ' || todo_move_seq from issues order by key`); !slices.Equal(got, []string{"LEGION-1 0"}) {
		t.Fatalf("issues after the migration = %q, want the row the release before wrote with todo_move_seq 0", got)
	}
	if _, err := st.Pool().Exec(context.Background(), `update issues set todo_move_seq = -1 where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a negative todo_move_seq = %v, want the column's check to refuse it", err)
	}
}

func TestABrokenWayBackOfTheIssueTodoMoveSeqMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, issueTodoMoveSeqVersion, issueTodoMoveSeqRelease, "alter table issues drop column if exists todo_move_seq;")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column issues.todo_move_seq ") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the todo_move_seq column reported", extra)
	}
}
