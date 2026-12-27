package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var errWayBackRolledBack = errors.New("the test rolls the way back's transaction back")

// A RAISE in a version's way back is that way back refusing the downgrade: reverseVersion answers a
// finding that names the version and the raise's message, and no error. A way back that runs
// answers neither, and any other error, here a syntax error, is an error and not a refusal. The
// real way back that raises (20261226171259's, on a pending admission slot reservation) cannot be
// reached in the downgrade, whose read-only check refuses that store first, so each block here is
// written for the test.
func TestAWayBackThatRaisesRefusesTheDowngradeNamingItsVersion(t *testing.T) {
	t.Parallel()
	const version = 29990101000001
	st := migratedStore(t)
	for _, row := range []struct {
		name, wayBack, condition string
		failsWith                string
	}{
		{name: "a way back that raises", wayBack: `do $$ begin raise exception 'the way back cannot keep this row'; end $$`,
			condition: "the way back cannot keep this row"},
		{name: "a way back that runs", wayBack: `create temporary table way_back_ran (id int) on commit drop`},
		{name: "a way back with a syntax error", wayBack: `selec 1`, failsWith: "42601"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var found *UpgradeFinding
			var ran error
			err := st.PG().MigrateInOneTransaction(testwait.Context(t), func(ctx context.Context, tx *pg.MigrationTx) error {
				found, ran = reverseVersion(ctx, tx, inverseStep{version: version, wayBack: row.wayBack})
				return errWayBackRolledBack
			})
			if !errors.Is(err, errWayBackRolledBack) {
				t.Fatalf("the transaction ended with %v, want the test's own rollback", err)
			}
			switch {
			case row.failsWith != "":
				var failed *pgconn.PgError
				if found != nil || !errors.As(ran, &failed) || failed.Code != row.failsWith {
					t.Fatalf("the way back answered %+v and %v, want no finding and the error %s", found, ran, row.failsWith)
				}
			case row.condition != "":
				if ran != nil || found == nil || found.Migration != version || found.Condition != row.condition || found.Rows != 1 {
					t.Fatalf("the way back answered %+v and %v, want a finding of %d naming %q and no error", found, ran, version, row.condition)
				}
			default:
				if ran != nil || found != nil {
					t.Fatalf("the way back answered %+v and %v, want neither", found, ran)
				}
			}
		})
	}
}
