package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// recordOutboxWrites makes pool's database keep the id, issue, kind and payload of every outbox
// row a committed transaction writes, in a table of its own (outbox_written), which outboxWrites
// counts and writtenNotices reads. The outbox keeps no such record: it deletes a row once the row
// has run (record.Postgres.FinishOutbox), and a row with nothing left to do runs within
// milliseconds of its write, so a count of the rows the outbox holds cannot show that a row was
// written. pool must be a database of the test's own (isolatedOutboxPool, or a rig's
// testdb.Database once the daemon's boot has migrated it), since the trigger stays on it.
func recordOutboxWrites(t *testing.T, pool *store.Pool) {
	t.Helper()
	for _, statement := range []string{
		`create table outbox_written (id bigint, issue text, kind text, payload jsonb)`,
		`create function record_outbox_write() returns trigger language plpgsql as $$
			begin insert into outbox_written (id, issue, kind, payload) values (new.id, new.issue, new.kind, new.payload); return null; end $$`,
		`create trigger record_outbox_write after insert on outbox for each row execute function record_outbox_write()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("record the outbox's writes: %v", err)
		}
	}
}

// outboxWrites is how many rows of kind were written for issue since recordOutboxWrites, the rows
// the outbox still holds and the rows it has run and deleted alike.
func outboxWrites(t *testing.T, pool *store.Pool, issue string, kind record.OutboxKind) int {
	t.Helper()
	var written int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox_written where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&written); err != nil {
		t.Fatalf("read the %s rows written for %s: %v", kind, issue, err)
	}
	return written
}

// writtenNotices is every notice of kind, or of every kind where kind is "", written for issue
// since recordOutboxWrites, oldest first, as each was written, whatever became of its row since:
// still queued, delivered, or finished without delivery. The outbox's own table (noticesOfKind)
// cannot show that: a delivered notice is deleted, and so is one the outbox finishes undelivered
// because the architect that owns it has ended (TestANoticeForAnEndedArchitectFinishesWithoutDelivery),
// each when the outbox next runs it, so which notices that table still holds turns on when the
// outbox ran.
func writtenNotices(t *testing.T, pool *store.Pool, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	return noticesIn(t, pool, "outbox_written", issue, kind)
}

// noticesOfKind reads the notices the outbox still holds for the issue.
func noticesOfKind(t *testing.T, pool *store.Pool, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	return noticesIn(t, pool, "outbox", issue, kind)
}

// noticesIn is every notice of kind that table holds keyed by issue, or of every kind where kind
// is "", oldest first: the outbox itself (noticesOfKind) or its record of every row written
// (outbox_written, writtenNotices).
func noticesIn(t *testing.T, pool *store.Pool, table, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from `+table+` where kind = $1 and issue = $2
		and ($3::text = '' or payload->>'kind' = $3) order by id`, string(record.OutboxKindNotice), issue, string(kind))
	if err != nil {
		t.Fatalf("read the %s notices of %s in %s: %v", kind, issue, table, err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a %s notice of %s in %s: %v", kind, issue, table, err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			t.Fatalf("decode a %s notice of %s in %s: %v", kind, issue, table, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the %s notices of %s in %s: %v", kind, issue, table, err)
	}
	return notices
}
