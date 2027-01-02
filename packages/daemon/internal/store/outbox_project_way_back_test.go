package store

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/jackc/pgx/v5"
)

func TestTheOutboxProjectWayBackLeavesWhatTheReleaseBeforeReads(t *testing.T) {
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
		if strings.HasSuffix(m.Name, "_outbox_project.up.sql") {
			version = m.Version
		}
	}
	if version == 0 {
		t.Fatal("outbox project migration is missing")
	}
	_, err = st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('dispatch_message', 'LEGION-1', '{"body":"keep"}', 3, now(), 'retry'),
		('dispatch_message', 'OTHR-1', '{"body":"other"}', 0, now(), '')`)
	if err != nil {
		t.Fatal(err)
	}
	block, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where split_part(issue, '-', 1) = 'LEGION' and attempts = 3 and last_error = 'retry'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("release-before rows = %d, want one unchanged", count)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from information_schema.columns where table_schema = current_schema() and table_name = 'outbox' and column_name = 'project'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("project columns after rollback = %d, want none", count)
	}
}
