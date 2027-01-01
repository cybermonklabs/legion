package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// SubqueryAgainForEachRow are the parameters of a connection on which PostgreSQL runs a limited subquery once
// for each row of the statement's table, which it can also choose by itself.
var SubqueryAgainForEachRow = []string{
	"enable_hashjoin=off", "enable_mergejoin=off", "enable_material=off", "enable_memoize=off", "enable_hashagg=off", "enable_sort=off",
}

// CountDeletes answers how many rows each delete from table takes from now on, in their order.
func CountDeletes(t testing.TB, pool *pgxpool.Pool, table string) func() []int {
	t.Helper()
	if _, err := pool.Exec(testwait.Context(t), `create table example_deletes (n bigint generated always as identity, gone int);
		create function example_deletes() returns trigger language plpgsql as $$ begin
			insert into example_deletes (gone) select count(*) from gone;
			return null;
		end $$;
		create trigger example_deletes after delete on `+pgx.Identifier{table}.Sanitize()+` referencing old table as gone
			for each statement execute function example_deletes()`); err != nil {
		t.Fatalf("count the deletes from %s: %v", table, err)
	}
	return func() (each []int) {
		t.Helper()
		if err := pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(gone order by n), '{}') from example_deletes`).Scan(&each); err != nil {
			t.Fatalf("read the deletes from %s: %v", table, err)
		}
		return each
	}
}
