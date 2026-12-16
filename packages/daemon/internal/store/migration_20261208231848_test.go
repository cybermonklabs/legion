package store

import (
	"context"
	"strings"
	"testing"
)

// stepRunWaitsVersion is the version of the migration this file tests, which adds a stored run's
// declared wait, its timer's outbox kind and pending_task_deliveries.wait_id.
const stepRunWaitsVersion = 20261208231848

func TestStoredRunWaitMigrationRollsBackTimersAndPreservesQueuedWakeWork(t *testing.T) {
	t.Parallel()
	const version = stepRunWaitsVersion
	st := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, st, version-1)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('wait_due', 'LEGION-208', '{"id":"wait-a"}', 0, now(), ''),
		('supervise', 'LEGION-208', '{"op":"start","role":"implementer","waitId":"wait-a","wakeKind":"wait_time","wakeDetail":true,"task":"continue"}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	// A rollback runs the way back of each later migration first, newest first: that of
	// 20261214120300 makes again the pod_resumes this way back rewrites.
	runTheWaysBack(t, openWayBackConn(t, st), version, 0, "LEGION")
	back := wayBackOf(t, version, "stored-run waits")
	for range 2 {
		if _, err := st.Pool().Exec(ctx, back); err != nil {
			t.Fatal(err)
		}
	}
	rows := rowsAsText(t, st, `select kind || ' ' || payload::text from outbox order by id`)
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "supervise ") || !strings.Contains(rows[0], `"wakeKind": "backstop"`) || strings.Contains(rows[0], "waitId") || strings.Contains(rows[0], "wakeDetail") || !strings.Contains(rows[0], `"task": "continue"`) {
		t.Fatalf("rollback lost queued work or kept wait metadata: %v", rows)
	}
	if timesRecorded(t, st, version) != 0 {
		t.Fatal("rollback retained its migration version")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var waits int
	if err := st.Pool().QueryRow(ctx, "select count(*) from step_starts where declared_wait is not null").Scan(&waits); err != nil || waits != 0 {
		t.Fatalf("roll-forward restored %d declarations, error %v", waits, err)
	}
}
