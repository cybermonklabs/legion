package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The way back of 20261220145249 (migrations.WayBack), run as an operator runs it through psql
// after that of 20261223131850_check_state_serials_fence, deletes each queued check_states_read
// row, the read of an issue's state events that no boot read, which the release before does not
// decode and its outbox would retry for ever, and keeps every other row. Control: with the way
// back's delete naming the testing move's two kinds alone, the check_states_read row stands after
// it.
func TestTheWayBackOfTheCheckStateSerialsDeletesTheReadsOfCheckStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('ACME-1', 'ACME-1', 'ACME', 'root', 'implementing', 1, 'in_progress', 'A', 3)`)
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('check_states_read', 'ACME-1', '{}', 0, now(), ''),
		('close_read', 'ACME-1', '{"generation":1}', 0, now(), '')`)

	exec(wayBackOf(t, checkStateSerialsFenceVersion, checkStateSerialsFenceRelease))
	exec(wayBackOf(t, checkStateSerialsVersion, checkStateSerialsRelease))
	if got, want := rowsAsText(t, store, `select kind from outbox where issue = 'ACME-1' order by id`), []string{"close_read"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back holds the kinds %v, want %v: the check_states_read row deleted, every other row kept", got, want)
	}
}
