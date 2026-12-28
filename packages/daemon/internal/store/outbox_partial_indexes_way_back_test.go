package store

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/jackc/pgx/v5"
)

func TestOutboxPartialIndexesWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ suffix, index string }{
		{"_outbox_pause_due.up.sql", "outbox_pause_due"},
		{"_outbox_project_start.up.sql", "outbox_project_start"},
		{"_outbox_project_todo.up.sql", "outbox_project_todo"},
	} {
		var version int
		for _, migration := range all {
			if strings.HasSuffix(migration.Name, tc.suffix) {
				version = migration.Version
			}
		}
		if version == 0 {
			t.Fatalf("migration %s is missing", tc.suffix)
		}
		var present bool
		if err := st.Pool().QueryRow(ctx, `select to_regclass($1) is not null`, tc.index).Scan(&present); err != nil || !present {
			t.Fatalf("index %s before way back: present=%t, err=%v", tc.index, present, err)
		}
		block, err := migrations.WayBack(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool().QueryRow(ctx, `select to_regclass($1) is not null`, tc.index).Scan(&present); err != nil || present {
			t.Fatalf("index %s after way back: present=%t, err=%v", tc.index, present, err)
		}
	}
}
