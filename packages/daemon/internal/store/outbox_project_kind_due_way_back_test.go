package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestTheOutboxProjectKindDueWayBackDropsTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var version int
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if strings.HasSuffix(m.Name, "_outbox_project_kind_due.up.sql") {
			version = m.Version
		}
	}
	if version == 0 {
		t.Fatal("outbox project kind due migration is missing")
	}
	// Seed a lifecycle row so the partial index covers something.
	_, err = st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-1', '{"op":"start","role":"architect"}', 0, now(), '')`)
	if err != nil {
		t.Fatal(err)
	}
	// The partial index must exist before the rollback.
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind_due'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox_project_kind_due missing before rollback: count=%d err=%v", count, err)
	}
	block, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	// The partial index must be gone after the rollback.
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind_due'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("outbox_project_kind_due still exists after rollback: count=%d err=%v", count, err)
	}
	// The original two-column index must still exist.
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox_project_kind missing after rollback: count=%d err=%v", count, err)
	}
}
