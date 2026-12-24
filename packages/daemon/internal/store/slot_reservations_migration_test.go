package store

import (
	"fmt"
	"testing"
	"time"
)

const slotReservationsVersion = 20261224003649

func TestLegacyActiveSlotsMigrateWithTheirOriginalTimeAndIndex(t *testing.T) {
	t.Parallel()
	st, ctx := emptyStore(t), t.Context()
	migrateThrough(t, st, 20261223214605)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('TEST-1', 'TEST-1', 'TEST', 'waiting', 'planning', 1, 'in_progress', 'A', 1),
		('TEST-2', 'TEST-2', 'TEST', 'queued', 'admitted', 1, 'todo', 'B', 1),
		('TEST-3', 'TEST-3', 'TEST', 'legacy with no engine row', 'planning', 1, 'testing', 'C', 1)`,
		`insert into slots (issue, index, admitted_at) values
		('TEST-1', 5, '2026-12-10 13:08:00+01'), ('TEST-2', 6, '2026-12-10 09:00:00+00'),
		('TEST-3', 7, '2026-12-11 12:00:00+00')`,
		`insert into slot_waits (issue, since) values ('TEST-1', '2026-12-11 00:00:00+00')`,
		`insert into engine_issues (issue_key, project, status, revision, run_epoch, mode, mode_epoch, legion, applied_event_seq)
		values ('TEST-1', 'TEST', 'in_progress', 1, 9, 'a2', 1, true, 1)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows := rowsAsText(t, st, `select format('%s:%s:%s:%s:%s:%s:%s:%s', issue, project, slot_index,
		run_epoch, route, state, request_id is null, extract(epoch from reserved_at)::bigint)
		from slot_reservations order by issue`)
	first := time.Date(2026, 12, 10, 12, 8, 0, 0, time.UTC).Unix()
	third := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC).Unix()
	if want := []string{fmt.Sprintf("TEST-1:TEST:5:9:status_only:committed:t:%d", first), fmt.Sprintf("TEST-3:TEST:7:0:status_only:committed:t:%d", third)}; len(rows) != 2 || rows[0] != want[0] || rows[1] != want[1] {
		t.Fatalf("migrated reservations = %v, want %v", rows, want)
	}
}
