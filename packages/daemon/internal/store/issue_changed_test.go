package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func TestATransactionWithAnOldCopyOfAnIssueRunsOnceMoreUnderBothLocks(t *testing.T) {
	t.Parallel()
	type held struct{ exclusive, admission bool }
	for name, tc := range map[string]struct {
		scope   treelock.Scope
		refuses int
		runs    []held
		stands  int
	}{
		"a copy that is old once":           {scope: treelock.ForTrees("A"), refuses: 1, runs: []held{{}, {true, true}}, stands: 1},
		"a copy that is old in both runs":   {scope: treelock.ForTrees("A"), refuses: 2, runs: []held{{}, {true, true}}},
		"a write that began with the locks": {scope: treelock.WithAdmission(), refuses: 1, runs: []held{{true, true}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedStore(t).Pool()
			pool.UseProject("project")
			if _, err := pool.Exec(t.Context(), "create table written_runs (run int)"); err != nil {
				t.Fatal(err)
			}
			changed := &treelock.IssueChangedError{Issue: "TEST-1"}
			var runs []held
			hooks := 0
			err := TransactScoped(t.Context(), pool, "test", tc.scope, func(ctx context.Context, tx pgx.Tx) error {
				var locks held
				if err := tx.QueryRow(ctx, `select coalesce(bool_or(classid = 1208004 and mode = 'ExclusiveLock'), false),
					coalesce(bool_or(objid = hashtext('admission')::oid), false)
					from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`).Scan(&locks.exclusive, &locks.admission); err != nil {
					return err
				}
				runs = append(runs, locks)
				if _, err := tx.Exec(ctx, "insert into written_runs values ($1)", len(runs)); err != nil {
					return err
				}
				pg.OnCommit(ctx, func() { hooks++ })
				if len(runs) <= tc.refuses {
					return changed
				}
				return nil
			})
			if refused := tc.stands == 0; refused != errors.Is(err, changed) || !refused && err != nil {
				t.Errorf("the transaction ended with %v, want it refused %t", err, refused)
			}
			if !slices.Equal(runs, tc.runs) {
				t.Errorf("the runs held %+v, want %+v", runs, tc.runs)
			}
			var rows int
			if err := pool.QueryRow(t.Context(), "select count(*) from written_runs").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != tc.stands || hooks != tc.stands {
				t.Errorf("%d rows and %d commit hooks stand, want %d of each: a refused run leaves nothing", rows, hooks, tc.stands)
			}
		})
	}
}
