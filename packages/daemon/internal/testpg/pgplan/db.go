package pgplan

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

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

func Copy(t testing.TB, source string) string {
	t.Helper()
	ctx := context.Background()
	server := testdb.ServerDSN(t)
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
	copyContext := testwait.Context(t)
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
