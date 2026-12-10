package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// laterKind stands for an outbox kind another migration registers before the fix migration.
// The upgrade and way back must preserve both its row in outbox_kinds and its queued work.
const laterKind = "merge_holds_changed"

// queueKind queues one outbox row of kind for issue, and answers the error the insert met.
func queueKind(store *Store, kind, issue string) error {
	_, err := store.Pool().Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, '{}'::jsonb, 0, now(), '')`, kind, issue)
	return err
}

// The fix migration registers its own kinds without rewriting another migration's list. A kind
// already registered, with queued work, survives both the upgrade and this migration's way back.
func TestTheFixMigrationKeepsEveryKindAnotherMigrationAdded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, fixBesideStepsVersion-1)
	if _, err := store.Pool().Exec(ctx, `insert into outbox_kinds (kind) values ($1) on conflict do nothing`, laterKind); err != nil {
		t.Fatalf("register another migration's kind: %v", err)
	}
	if err := queueKind(store, laterKind, "LEGION-208"); err != nil {
		t.Fatalf("queue a %s row before the fix migration: %v", laterKind, err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			t.Fatalf("the fix migration on a database that registers %s failed with SQLSTATE %s: %v", laterKind, pgErr.Code, err)
		}
		t.Fatalf("the fix migration on a database that registers %s: %v", laterKind, err)
	}

	if got := rowsAsText(t, store, `select kind from outbox order by id`); len(got) != 1 || got[0] != laterKind {
		t.Fatalf("the outbox after the fix migration = %v, want the waiting %s row", got, laterKind)
	}
	for _, kind := range []string{laterKind, "fix_job_read", "ci_news", "beside_branches_delete"} {
		if err := queueKind(store, kind, "LEGION-208"); err != nil {
			t.Errorf("queue a %s row after the fix migration: %v", kind, err)
		}
	}

	if _, err := store.Pool().Exec(ctx, `delete from outbox`); err != nil {
		t.Fatalf("empty the outbox before the way back: %v", err)
	}
	runFixBesideStepsWayBack(t, store, wayBackOf(t, fixBesideStepsVersion, fixBesideStepsRelease))
	if err := queueKind(store, laterKind, "LEGION-208"); err != nil {
		t.Errorf("queue a %s row after the way back: %v, want it taken: the way back takes out the fix's kinds alone", laterKind, err)
	}
	for _, kind := range []string{"fix_job_read", "ci_news", "beside_branches_delete"} {
		if err := queueKind(store, kind, "LEGION-208"); !refusedForItsKind(err) {
			t.Errorf("queue a %s row after the way back = %v, want the foreign key's refusal, SQLSTATE 23503", kind, err)
		}
	}
}
