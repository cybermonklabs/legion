package main

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestSeedRefusesAnotherDatabaseBeforeItMigratesIt: seed pointed at a database that holds a
// project of somebody else's, and no Dispatch schema, refuses it naming that project, and leaves
// it as it found it: no schema_migrations, which a migration creates before it applies anything.
func TestSeedRefusesAnotherDatabaseBeforeItMigratesIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`drop schema public cascade`,
		`create schema public`,
		`create table projects (key text primary key, owner text not null)`,
		`insert into projects (key, owner) values ('ELSE', 'somebody else')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	var stdout, stderr bytes.Buffer
	status := run(ctx, []string{"seed", "--database-url", database.Pool.Config().ConnString()}, &stdout, &stderr)
	if status != 1 || !strings.Contains(stderr.String(), "the database holds the projects ELSE") {
		t.Errorf("seed answered %d, %q; want 1 and the refusal naming the project ELSE", status, stderr.String())
	}
	var migrated bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&migrated); err != nil {
		t.Fatalf("look for schema_migrations: %v", err)
	}
	if migrated {
		t.Error("seed migrated the database it refused: it holds schema_migrations")
	}
}

func TestDatabasesCreateDisablesJITForSeedAndCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	base, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the fixture's database URL does not parse")
	}
	admin, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the fixture's database: %v", err)
	}
	d := &databases{admin: admin, base: base}
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		d.close(ctx, false)
	})

	prefix, err := testdb.NewDatabaseName("going_eval_test")
	if err != nil {
		t.Fatal(err)
	}
	d.prefix, d.template = prefix, prefix+"_seed"
	if err := d.create(ctx, d.template, ""); err != nil {
		t.Fatal(err)
	}
	copy, err := d.copyFor(ctx, "copy")
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{d.template, copy} {
		var databaseOff bool
		if err := admin.QueryRow(ctx, `
			select coalesce(bool_or(setting = 'jit=off'), false)
			from pg_database d
			join pg_db_role_setting s on s.setdatabase = d.oid and s.setrole = 0, unnest(s.setconfig) setting
			where d.datname = $1`, name).Scan(&databaseOff); err != nil {
			t.Fatalf("read the settings of %s: %v", name, err)
		}
		if !databaseOff {
			t.Errorf("%s holds no jit = off of its own (pg_db_role_setting); want the one WithoutJIT writes", name)
		}
	}
}
