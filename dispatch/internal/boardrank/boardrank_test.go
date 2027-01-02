package boardrank

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func rankLockStore(t *testing.T, binding string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	var setup, contrast string
	switch binding {
	case "default":
		return database
	case "shadowed":
		setup = `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4 language sql immutable as $$ select pg_catalog.hashtext($1) # (-1) $$`
		contrast = `select hashtext('lock-key') <> pg_catalog.hashtext('lock-key')`
	case "concatenation":
		setup = `create function public.rank_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text
			language sql immutable as $$ select pg_catalog.textcat(pg_catalog.textcat($1, '~'), $2) $$;
			create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text, function = public.rank_concat)`
		contrast = `select ('issue-rank:'::pg_catalog.text || 'AA'::pg_catalog.text) <> pg_catalog.textcat('issue-rank:', 'AA')`
	case "advisory":
		setup = `create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void
			language sql as $$ select pg_catalog.pg_advisory_xact_lock($1 + 1) $$;
			create function public.pg_try_advisory_xact_lock(pg_catalog.int8) returns boolean
			language sql as $$ select pg_catalog.pg_try_advisory_xact_lock($1 + 1) $$`
	default:
		t.Fatalf("unknown rank binding %q", binding)
	}
	if _, err := database.Pool.Exec(t.Context(), setup); err != nil {
		t.Fatal(err)
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
	})
	if contrast != "" {
		var contrasts bool
		if err := database.Pool.QueryRow(t.Context(), contrast).Scan(&contrasts); err != nil || !contrasts {
			t.Fatalf("the fixture contrasts with catalog resolution: %t, %v", contrasts, err)
		}
	} else {
		tx := begin(t, database)
		if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(710001::bigint)`); err != nil {
			t.Fatal(err)
		}
		var shifted bool
		if err := tx.QueryRow(t.Context(), `select exists (select from pg_catalog.pg_locks
			where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted
				and objsubid = 1 and classid = 0 and objid = 710002)`).Scan(&shifted); err != nil || !shifted {
			t.Fatalf("the public advisory function shifts its identity: %t, %v", shifted, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func collidingProjects(t *testing.T, database *store.Store) (string, string) {
	t.Helper()
	var pair []string
	if err := database.Pool.QueryRow(context.Background(), `with names as materialized (
		select 'K' || n as p from generate_series(1, 400000) as n
	), keyed as materialized (
		select names.p, hashtext('issue-rank:' || resolved.p) as k
		from names cross join lateral unnest(array[names.p]::text[]) as resolved(p)
	)
	select array_agg(p order by p collate "C") from (
		select p from keyed where k = (select k from keyed group by k having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	return pair[0], pair[1]
}

func heldKeys(t *testing.T, database *store.Store, tx pgx.Tx, offset int64, projects ...string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct k from (
		select hashtext('issue-rank:' || p)::bigint as k from unnest($1::text[]) as p) keys
		where exists (select from pg_locks where pid = $3 and granted and locktype = 'advisory' and objsubid = 1
			and classid = (((k + $2::bigint) >> 32) & 4294967295)::oid and objid = ((k + $2::bigint) & 4294967295)::oid)
		order by k`, projects, offset, storetest.ConnOf(tx).PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func distinctKeys(t *testing.T, database *store.Store, projects ...string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct hashtext('issue-rank:' || p)::bigint as k from unnest($1::text[]) as p order by k`, projects)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func lockRanks(projects ...string) func(ctx context.Context, tx pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error { return Lock(ctx, tx, projects...) }
}

func begin(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestLockWaitsForABusyRankKeyAndThenHoldsTheKeyOfEachProject(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed", "concatenation", "advisory"} {
		t.Run(path, func(t *testing.T) {
			database := rankLockStore(t, path)
			var offset int64
			if path == "advisory" {
				offset = 1
			}
			p, q := collidingProjects(t, database)
			projects := []string{"TT", p, "AA", q, "TT"}
			want := distinctKeys(t, database, projects...)
			if len(want) != 3 {
				t.Fatalf("keys of %v: %v, want three distinct", projects, want)
			}
			locked, err := database.Pool.BeginInTurn(testwait.Context(t), lockRanks("AA"))
			if err != nil {
				t.Fatal(err)
			}
			if got, one := heldKeys(t, database, locked, offset, projects...), distinctKeys(t, database, "AA"); !slices.Equal(got, one) {
				t.Fatalf("Lock of AA holds %v, want %v", got, one)
			}
			if err := locked.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			holder := begin(t, database)
			for _, project := range projects {
				if distinctKeys(t, database, project)[0] == want[1] {
					if _, err := holder.Exec(t.Context(), previousRankTry, []string{project}); err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			var waiting pgx.Tx
			waited := make(chan error, 1)
			go func() {
				var err error
				waiting, err = database.Pool.BeginInTurn(testwait.Context(t), lockRanks(projects...))
				waited <- err
			}()
			storetest.WaitForLockWaiters(t, holder, 1)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "Lock once the key is free", waited); err != nil {
				t.Fatalf("Lock once the key is free: %v", err)
			}
			t.Cleanup(func() { _ = waiting.Rollback(context.Background()) })
			if got := heldKeys(t, database, waiting, offset, projects...); !slices.Equal(got, want) {
				t.Fatalf("Lock of %v holds %v, want %v", projects, got, want)
			}
			t.Run("previous waiter", func(t *testing.T) {
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				waiter := begin(t, database)
				pid := storetest.ConnOf(waiter).PgConn().PID()
				done := make(chan error, 1)
				exited := make(chan struct{})
				go func() {
					defer close(exited)
					var contendedProject string
					var key int64
					if err := waiter.QueryRow(ctx, previousRankTry, []string{projects[0]}).Scan(&contendedProject, &key); err != nil {
						done <- err
						return
					}
					_, err := waiter.Exec(ctx, `select pg_advisory_xact_lock($1::bigint)`, key)
					done <- err
				}()
				defer func() {
					cancel()
					_ = waiting.Rollback(context.Background())
					<-exited
				}()
				if err, early := storetest.WaitForQueuedBehind(t, waiting, pid, done); early {
					t.Fatalf("the previous release acquired a key of Lock before its release: %v", err)
				}
				if err := waiting.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the previous rank waiter after release", done); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

const previousRankTry = `with recursive keys as (
		select min(p) as p, hashtext('issue-rank:' || p)::bigint as k,
			row_number() over (order by hashtext('issue-rank:' || p)::bigint) as n
		from unnest($1::text[]) as p group by k
	), tries as (
		select keys.*, pg_try_advisory_xact_lock(k) as granted from keys where n = 1
		union all
		select keys.*, pg_try_advisory_xact_lock(keys.k)
		from tries join keys on keys.n = tries.n + 1 where tries.granted
	)
	select p, k from tries where not granted`
