package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func recordOutboxWrites(t *testing.T, pool *store.Pool) {
	t.Helper()
	for _, statement := range []string{
		`create table outbox_written (id bigint, issue text, kind text, payload jsonb, next_at timestamptz)`,
		`create function record_outbox_write() returns trigger language plpgsql as $$
			begin insert into outbox_written (id, issue, kind, payload, next_at) values (new.id, new.issue, new.kind, new.payload, new.next_at); return null; end $$`,
		`create trigger record_outbox_write after insert on outbox for each row execute function record_outbox_write()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("record the outbox's writes: %v", err)
		}
	}
}

func outboxWrites(t *testing.T, pool *store.Pool, issue string, kind record.OutboxKind) int {
	t.Helper()
	var written int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox_written where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&written); err != nil {
		t.Fatalf("read the %s rows written for %s: %v", kind, issue, err)
	}
	return written
}

func writtenNotices(t *testing.T, pool *store.Pool, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	return noticesIn(t, pool, "outbox_written", issue, kind)
}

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
