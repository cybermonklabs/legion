//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SnapshotRequestStore(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	pool, err := store.OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open request pool: %v", err)
	}
	return database.RequestStore(pool)
}

func SnapshotIssueKeys(t *testing.T, ctx context.Context, tx pgx.Tx, keys ...string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `select key from issues where key=any($1) order by key`, keys)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func AssertSnapshotSettings(t *testing.T, ctx context.Context, tx pgx.Tx, sees, person, session, project string, open bool) {
	t.Helper()
	var role, gotSees, gotPerson, gotSession, gotProject string
	var gotOpen bool
	if err := tx.QueryRow(ctx, `select current_user,
		current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'),
		current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'),
		current_setting('dispatch.viewer_open')::boolean`).Scan(&role, &gotSees, &gotPerson, &gotSession, &gotProject, &gotOpen); err != nil {
		t.Fatalf("read snapshot role and settings: %v", err)
	}
	if role != store.RequestRole || gotSees != sees || gotPerson != person || gotSession != session || gotProject != project || gotOpen != open {
		t.Fatalf("snapshot role/settings = %q %q %q %q %q %t, want %q %q %q %q %q %t", role, gotSees, gotPerson, gotSession, gotProject, gotOpen, store.RequestRole, sees, person, session, project, open)
	}
}
