package daemon

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost/setunset"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// Each step owns a separate database and ends its cleanup before the next starts.
//
// The scratch step compares every statement the test binary sends through the proxy: the
// database's create and drop (testdb.PlainDatabase), and the reads below. The child, cmd/dispatch,
// reaches the same database at the server itself, through the helper's own
// scratchDispatchOptions.env, because its clock decides its statements: its background loops bind
// the current time and open as many connections as their ticks ask. cmd/dispatch links neither
// testdbcost nor any reader of DATABASE_COST_DIR or RUNNER_TEMP, so the recorder cannot change what
// it does; what it leaves, its migration rows and its catalog, is compared after each start.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	// Not parallel: setunset.Run re-executes this binary twice, and each copy builds and boots
	// cmd/dispatch; keep those builds apart from this package's other scratch-server tests.
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"LEGION_TEST_PG_DSN"},
		Spans:     []string{"migrate direct", "migrate daemon scratch dispatch"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			name, sql := migrationSQL(t, updateAskCutover)
			setunset.Value(t, "migrationSQL: name %s, SQL %s", name, sql)
			t.Run("applyMigrationsByHand and podUpdateRig.migrate", func(t *testing.T) {
				st, _ := storeWithholding(t, "legion_setunset_hand")
				setUnsetDescribeStore(t, "applyMigrationsByHand", st)
				rig := &podUpdateRig{t: t, ctx: ctx, pool: st.Pool()}
				rig.migrate(updateAskCutover)
				setUnsetDescribeStore(t, "podUpdateRig.migrate", st)
				st.Close()
			})
			t.Run("preEntryStore", func(t *testing.T) {
				st := preEntryStore(t)
				setUnsetDescribeStore(t, "preEntryStore", st)
				st.Close()
			})
			t.Run("scratch Dispatch boot and restart", func(t *testing.T) {
				database := testdb.PlainDatabase(t, "dispatch_scratch_test")
				root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
				if err != nil {
					t.Fatalf("resolve repository root: %v", err)
				}
				binary := testbuild.EnvoyBinary(t, "./cmd/dispatch")
				d := newScratchDispatch(t, root, binary, database, t.TempDir())
				t.Cleanup(func() { d.stop() })
				d.env = append(d.env, "DATABASE_URL="+setUnsetChildURL(t, d.database))
				d.start()
				setunset.Value(t, "scratchDispatch.start first: ready %t, running %t", !d.ready.IsZero(), d.command != nil)
				d.stop()
				setUnsetDescribeDispatch(t, "first start", d.database)
				d.start()
				setunset.Value(t, "scratchDispatch.start restart: ready %t, running %t", !d.ready.IsZero(), d.command != nil)
				d.stop()
				setUnsetDescribeDispatch(t, "restart", d.database)
			})
		},
	})
}

func setUnsetDescribeStore(t *testing.T, what string, st *store.Store) {
	t.Helper()
	// An empty table reads as an empty list, which both copies print, rather than a NULL the scan
	// refuses: a helper that empties schema_version differs as a value instead of ending the copy.
	var versions, columns string
	err := st.Pool().QueryRow(context.Background(), `select
		(select coalesce(string_agg(version::text, ',' order by version), '') from schema_version),
		(select coalesce(string_agg(table_name || '.' || column_name || ':' || data_type || ':' || is_nullable, ',' order by table_name, ordinal_position), '')
		 from information_schema.columns where table_schema = 'public')`).Scan(&versions, &columns)
	setunset.Value(t, "%s: database %s, versions %s, columns %s, error %v", what,
		setunset.Normalize(st.Pool().Config().ConnConfig.Database), versions, columns, err)
	if err != nil {
		t.Fatal(err)
	}
}

func setUnsetDescribeDispatch(t *testing.T, what, dsn string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var rows, catalog string
	err = conn.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_array(version, name, checksum, applied_checksum) order by version)::text, '[]')
		from schema_migrations`).Scan(&rows)
	setunset.Value(t, "scratch Dispatch %s schema_migrations: %s, error %v", what, rows, err)
	if err != nil {
		t.Fatal(err)
	}
	// Use names and definitions, never OIDs or physical file numbers. Read the public schema's
	// relations, views, sequences, enum labels, columns, constraints, indexes, routines and triggers.
	err = conn.QueryRow(ctx, `select jsonb_build_object(
		'relations', (select jsonb_agg(jsonb_build_array(c.relname, c.relkind, c.reloptions) order by c.relname)
			from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
		'views', (select jsonb_agg(jsonb_build_array(viewname, definition) order by viewname) from pg_views where schemaname = 'public'),
		'sequences', (select jsonb_agg(jsonb_build_array(sequencename, data_type::text, start_value, min_value, max_value, increment_by, cycle, cache_size) order by sequencename)
			from pg_sequences where schemaname = 'public'),
		'enums', (select jsonb_agg(jsonb_build_array(t.typname, e.enumlabel) order by t.typname, e.enumsortorder)
			from pg_enum e join pg_type t on t.oid = e.enumtypid join pg_namespace n on n.oid = t.typnamespace where n.nspname = 'public'),
		'columns', (select jsonb_agg(jsonb_build_array(c.relname, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid)) order by c.relname, a.attnum)
			from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
			left join pg_attrdef d on d.adrelid = c.oid and d.adnum = a.attnum where n.nspname = 'public' and a.attnum > 0 and not a.attisdropped),
		'constraints', (select jsonb_agg(jsonb_build_array(c.relname, x.conname, pg_get_constraintdef(x.oid)) order by c.relname, x.conname)
			from pg_constraint x join pg_class c on c.oid = x.conrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
		'indexes', (select jsonb_agg(jsonb_build_array(indexname, indexdef) order by indexname) from pg_indexes where schemaname = 'public'),
		'routines', (select jsonb_agg(pg_get_functiondef(p.oid) order by p.proname, pg_get_function_identity_arguments(p.oid))
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace where n.nspname = 'public' and p.prokind in ('f', 'p')),
		'triggers', (select jsonb_agg(pg_get_triggerdef(x.oid) order by c.relname, x.tgname)
			from pg_trigger x join pg_class c on c.oid = x.tgrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and not x.tgisinternal)
	)::text`).Scan(&catalog)
	setunset.Value(t, "scratch Dispatch %s catalog: %s, error %v", what, setunset.Normalize(catalog), err)
	if err != nil {
		t.Fatal(err)
	}
}

// setUnsetChildURL is the URL of database, a URL through the copy's proxy, at the server itself.
func setUnsetChildURL(t *testing.T, database string) string {
	t.Helper()
	parsed, err := url.Parse(database)
	if err != nil {
		t.Fatal("the scratch database's URL does not parse")
	}
	child, err := testdb.DatabaseURL(setunset.Upstream(t, "LEGION_TEST_PG_DSN"), strings.TrimPrefix(parsed.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	return child
}
