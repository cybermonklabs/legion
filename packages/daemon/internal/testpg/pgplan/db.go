package pgplan

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Execer is the pool Seal and Roomy send their statements through, each outside any transaction: a
// pgxpool or the store's own pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Seal ends the seed of the database pool reaches, so each scan of relation reads only its key's
// live rows: `vacuum (index_cleanup on, analyze)`, run outside any transaction, removes every dead
// index entry a rolled-back insert or a non-HOT update left (a plain vacuum may skip the indexes
// where few pages hold dead tuples), and a statement trigger then refuses each insert, update and
// delete of relation, a rolled-back one included, naming the database. An index scan counts an
// entry before it checks the heap tuple's visibility (index_getnext_tid before index_fetch_heap),
// so a dead entry would let one scan read past its key's rows. A row whose store call writes
// relation runs on a copy of a template made with Roomy instead.
func Seal(t testing.TB, pool Execer, relation string) {
	t.Helper()
	ctx := context.Background()
	name := pgx.Identifier{relation}.Sanitize()
	if _, err := pool.Exec(ctx, "vacuum (index_cleanup on, analyze) "+name); err != nil {
		t.Fatalf("vacuum %s: %v", relation, err)
	}
	if _, err := pool.Exec(ctx, `create or replace function pgplan_sealed() returns trigger language plpgsql as $$
		begin
			raise exception 'pgplan: % of % on the sealed database %: the seed ended at Seal', tg_op, tg_table_name, current_database();
		end $$`); err != nil {
		t.Fatalf("create the seal's function: %v", err)
	}
	if _, err := pool.Exec(ctx, "create trigger pgplan_sealed before insert or update or delete on "+name+
		" for each statement execute function pgplan_sealed()"); err != nil {
		t.Fatalf("seal %s: %v", relation, err)
	}
}

// Roomy ends the seed of a template whose copies a store call writes relation on: each page keeps
// half its room (fillfactor 50, `vacuum full`), so a write of a column no index reads stays HOT and
// adds no index entry, and the template holds no dead entry.
func Roomy(t testing.TB, pool Execer, relation string) {
	t.Helper()
	ctx := context.Background()
	name := pgx.Identifier{relation}.Sanitize()
	for _, statement := range []string{
		"alter table " + name + " set (fillfactor = 50)",
		"vacuum full " + name,
		"vacuum (index_cleanup on, analyze) " + name,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// Copy is a new database copied from the database source names, as a URL with source's query (its
// pool bounds among them), dropped when t ends. PostgreSQL copies only a database that has no
// connection, so every pool on source must be closed first.
func Copy(t testing.TB, source string) string {
	t.Helper()
	ctx := context.Background()
	server := os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		testdb.RequireUnderBazel(t)
		t.Skip(testdb.SkipMessage)
	}
	parsed, err := url.Parse(source)
	if err != nil {
		t.Fatal("the source database's URL does not parse")
	}
	from := strings.TrimPrefix(parsed.Path, "/")
	name, err := testdb.RandomName("pgplan_copy")
	if err != nil {
		t.Fatal(err)
	}
	adminURL, err := testdb.DatabaseURL(server, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the admin database: %v", err)
	}
	t.Cleanup(admin.Close)
	// An autovacuum worker that attached to the freshly seeded source holds it for a moment, and
	// PostgreSQL copies no database another session is in (55006): the copy is tried again until
	// the test's teardown bound.
	copyContext, cancel := testwait.TeardownContext(t)
	defer cancel()
	for {
		_, err := admin.Exec(copyContext, "create database "+name+" template "+pgx.Identifier{from}.Sanitize()+" strategy file_copy")
		if err == nil {
			break
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55006" || copyContext.Err() != nil {
			t.Fatalf("copy %s: %v", from, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Cleanup(func() {
		dropContext, cancel := testwait.TeardownContext(t)
		defer cancel()
		if err := testdb.Drop(dropContext, admin, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off on %s: %v", name, err)
	}
	copied, err := testdb.DatabaseURL(server, name)
	if err != nil {
		t.Fatal(err)
	}
	copied, err = testdb.PoolBounded(server, copied)
	if err != nil {
		t.Fatal(err)
	}
	return copied
}
