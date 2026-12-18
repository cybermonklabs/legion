package store

import (
	"strings"
	"testing"
)

// backlogSaveRemovedVersion is 20261217090540_backlog_save_removed.
const backlogSaveRemovedVersion = 20261217090540

// A pause written in the release before's shape — paused, saved, its slot given back, with the
// heads its save pushed and the generation whose work a launch restored — keeps its moment across
// the upgrade, and the save's columns are gone: the pause is the move alone.
func TestTheUpgradeKeepsAPauseAndDropsItsSave(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, backlogSaveRemovedVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			backlog_paused_at, backlog_saved_at, backlog_released_at, backlog_save_failure, backlog_saved_heads, saved_work_generation) values
		('LEGION-401', 'LEGION-401', 'LEGION', 'paused', 'implementing', 2, 'backlog', 'A', 1,
			'2026-12-16T10:00:00Z', '2026-12-16T10:01:00Z', '2026-12-16T10:02:00Z', '', '{abc123}', 2),
		('LEGION-402', 'LEGION-402', 'LEGION', 'saving', 'testing', 1, 'backlog', 'B', 1,
			'2026-12-16T11:00:00Z', null, null, 'the role''s shim refused the push', '{}', 0)`)

	migrateThrough(t, st, backlogSaveRemovedVersion)

	got := rowsAsText(t, st, `select key || ' ' || status || ' ' || to_char(backlog_paused_at at time zone 'UTC', 'HH24:MI') from issues order by key`)
	want := []string{"LEGION-401 backlog 10:00", "LEGION-402 backlog 11:00"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("the pauses after the migration = %q, want %q", got, want)
	}
	left := rowsAsText(t, st, `select column_name from information_schema.columns where table_name = 'issues'
		and (column_name like 'backlog_%' or column_name = 'saved_work_generation') order by column_name`)
	if strings.Join(left, "|") != "backlog_paused_at" {
		t.Fatalf("the backlog columns after the migration = %q, want the move's moment alone", left)
	}
}
