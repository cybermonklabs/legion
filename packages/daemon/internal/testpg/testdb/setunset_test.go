package testdb

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost/setunset"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Each copy runs the complete lifecycle, including Main's teardown. Subtests finish their
// cleanups and the scenario waits for background drops before starting its next step.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{dsnName},
		Spans: []string{
			"create testdb.Database", "drop testdb.Database", "drop testdb.Drop",
			"create testdb.Template", "migrate testdb.Template", "drop testdb.Template",
		},
		Run: helpersSetUnsetScenario,
	})
}

func helpersSetUnsetScenario(t *testing.T) {
	ctx := context.Background()
	server := os.Getenv(dsnName)
	observer, err := pgx.Connect(ctx, setunset.Upstream(t, dsnName))
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(ctx)
	settled := func(name string) {
		testwait.Until(t, "the backend of "+name+" to exit", func() (int, bool) {
			var count int
			if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", name).Scan(&count); err != nil {
				t.Fatal(err)
			}
			return count, count == 0
		})
	}
	describe := func(t *testing.T, what, dsn string) string {
		config, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal("the helper's URL does not parse")
		}
		plain, err := DatabaseURL(dsn, config.ConnConfig.Database)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, plain)
		if err != nil {
			t.Fatal(err)
		}
		var jit, tables string
		err = conn.QueryRow(ctx, `select current_setting('jit'), coalesce((select string_agg(table_name, ',' order by table_name) from information_schema.tables where table_schema = 'public'), '')`).Scan(&jit, &tables)
		setunset.Value(t, "%s: database %s, parameters %v, pool size %d, jit %s, tables %s, error %v", what,
			setunset.Normalize(config.ConnConfig.Database), config.ConnConfig.RuntimeParams, config.MaxConns, jit, tables, err)
		conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		settled(config.ConnConfig.Database)
		return config.ConnConfig.Database
	}
	gone := func(what, name string) {
		var exists bool
		err := observer.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", name).Scan(&exists)
		setunset.Value(t, "%s is dropped: %t, %v", what, !exists, err)
		if err != nil {
			t.Fatal(err)
		}
	}
	var name string
	t.Run("PlainDatabase", func(t *testing.T) {
		name = describe(t, "PlainDatabase", PlainDatabase(t, "legion_setunset_plain"))
	})
	gone("PlainDatabase", name)

	dsn, drop, err := create(t, server, "legion_setunset_create")
	setunset.Value(t, "create: has drop %t, error %v", drop != nil, err)
	if err != nil {
		t.Fatal(err)
	}
	name = describe(t, "create", dsn)
	setunset.Value(t, "create's drop: %v", drop(ctx))
	gone("create", name)
	_, _, err = create(t, server, "1invalid_setunset")
	setunset.Value(t, "create with an invalid identifier: %s", setunset.Normalize(errorSetUnsetText(err)))

	adminURL, err := DatabaseURL(server, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	setunset.Value(t, "Drop of no database: %v", Drop(ctx, admin, "legion_setunset_absent"))
	dsn, drop, err = create(t, server, "legion_setunset_drop")
	setunset.Value(t, "create for Drop: has drop %t, error %v", drop != nil, err)
	if err != nil {
		t.Fatal(err)
	}
	name = describe(t, "Drop's database", dsn)
	setunset.Value(t, "Drop of its database: %v", Drop(ctx, admin, name))
	setunset.Value(t, "create's drop after Drop: %s", setunset.Normalize(errorSetUnsetText(drop(ctx))))
	gone("Drop", name)
	admin.Close(ctx)

	// The scenario's body runs only in a copy, so each pool it opens, the fixture's admin pool
	// included, pings on every acquire in both copies alike (PingEveryAcquireForTest).
	var fixture Template
	if err := fixture.SetCopyPolicy(PingEveryAcquireForTest); err != nil {
		t.Fatal(err)
	}
	code := fixture.Main("legion_setunset", func(ctx context.Context, dsn string) error {
		pool, err := NewPoolConfiguredForTest(ctx, dsn, PingEveryAcquireForTest)
		if err != nil {
			return err
		}
		_, err = pool.Exec(ctx, "create table probe (n int); insert into probe values (1), (2), (3)")
		pool.Close()
		settled(pool.Config().ConnConfig.Database)
		setunset.Value(t, "Template.prepare's migrate callback: %v", err)
		return err
	}, func() int {
		for _, step := range []string{"first", "again"} {
			t.Run(step, func(t *testing.T) {
				dsn := fixture.Clone(t, "legion_setunset_clone")
				name = describe(t, "Template.Clone "+step, dsn)
				pool, err := NewPoolConfiguredForTest(ctx, dsn, PingEveryAcquireForTest)
				if err != nil {
					t.Fatal(err)
				}
				// An empty probe reads as sum 0, a value both copies print, rather than a NULL the
				// scan refuses, which would end the copy before the comparison.
				var rows, sum int
				err = pool.QueryRow(ctx, "select count(*), coalesce(sum(n), 0) from probe").Scan(&rows, &sum)
				setunset.Value(t, "Template.Clone %s: %d rows, sum %d, error %v", step, rows, sum, err)
				pool.Close()
				settled(name)
				if err != nil {
					t.Fatal(err)
				}
			})
			fixture.drops.Wait()
			gone("Template.dropInBackground "+step, name)
		}
		return 0
	})
	setunset.Value(t, "Template.Main: code %d, drop failures %v, template %s", code, fixture.dropFails, setunset.Normalize(fixture.template))
	if code != 0 {
		t.Fatalf("Template.Main returned %d", code)
	}
	gone("Template.Main's template", fixture.template)
}

func errorSetUnsetText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}
