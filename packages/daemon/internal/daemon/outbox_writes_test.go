package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func observerPool(t *testing.T, gated *store.Pool) *store.Pool {
	t.Helper()
	raw, err := pgxpool.NewWithConfig(context.Background(), gated.Config())
	if err != nil {
		t.Fatalf("open an ungated pool on the gated pool's database: %v", err)
	}
	t.Cleanup(raw.Close)
	return store.NewPool(raw)
}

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
