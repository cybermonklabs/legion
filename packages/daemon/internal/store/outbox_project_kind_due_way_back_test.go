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
	_, err = st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-1', '{"op":"start","role":"architect"}', 0, now(), '')`)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind_due'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox_project_kind_due missing before rollback: count=%d err=%v", count, err)
	}
	execAll(t, st,
		wayBackOf(t, outboxEpochScopeVersion, "the release that fences the outbox by run epoch"),
		wayBackOf(t, 20261217084910, "core point due index"),
		wayBackOf(t, 20261213051351, "the release that indexes paused agent messages"),
		wayBackOf(t, 20261213032308, "outbox lifecycle and pause indexes"))
	block, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind_due'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("outbox_project_kind_due still exists after rollback: count=%d err=%v", count, err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox_project_kind missing after rollback: count=%d err=%v", count, err)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 5 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the five the ways back re-armed", applied, err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind_due'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox_project_kind_due after the roll forward: count=%d err=%v, want one index", count, err)
	}
}
