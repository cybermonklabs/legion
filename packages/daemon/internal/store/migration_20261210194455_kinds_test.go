package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// The fix migration writes no list of kinds: the store takes a row of any kind
// (20261207062440_drop_outbox_kinds), so the fix's kinds are constants of record.OutboxKind alone.
// A row of another release's kind (laterReleasesKind) queued before the migration survives it, the
// store then takes a row of each of the fix's kinds with no row registering it, and the way back
// deletes the rows of the fix's kinds alone, leaving each row of the other kind.
func TestTheFixMigrationKeepsAnotherKindsRowsAndTakesItsOwnKindsUnregistered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, fixBesideStepsVersion-1)
	if err := queueRowOfKind(store, laterReleasesKind); err != nil {
		t.Fatalf("queue a %s row before the fix migration: %v", laterReleasesKind, err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			t.Fatalf("the fix migration over a queued %s row failed with SQLSTATE %s: %v", laterReleasesKind, pgErr.Code, err)
		}
		t.Fatalf("the fix migration over a queued %s row: %v", laterReleasesKind, err)
	}

	if got := rowsAsText(t, store, `select kind from outbox order by id`); len(got) != 1 || got[0] != laterReleasesKind {
		t.Fatalf("the outbox after the fix migration = %v, want the waiting %s row", got, laterReleasesKind)
	}
	for _, kind := range []string{laterReleasesKind, "fix_job_read", "ci_news", "beside_branches_delete"} {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Errorf("queue a %s row after the fix migration: %v", kind, err)
		}
	}

	runFixBesideStepsWayBack(t, store, wayBackOf(t, fixBesideStepsVersion, fixBesideStepsRelease))
	if got := rowsAsText(t, store, `select kind from outbox order by id`); !slices.Equal(got, []string{laterReleasesKind, laterReleasesKind}) {
		t.Errorf("the outbox after the way back = %v, want the two %s rows: the way back deletes the rows of the fix's kinds alone", got, laterReleasesKind)
	}
}
