package logindb_test

import (
	"context"
	"io/fs"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

const setting = "EXAMPLE_LOGIN_DATABASE_URL"

func open(t *testing.T, databaseURL string) *logindb.Database {
	t.Helper()
	login, err := logindb.Open(t.Context(), setting, databaseURL, time.Minute)
	require.NoError(t, err)
	t.Cleanup(login.Close)
	return login
}

func requireDue(t *testing.T, login *logindb.Database, want bool, when string) {
	t.Helper()
	due, err := login.MigrationDue(testwait.Context(t))
	require.NoError(t, err, when)
	require.Equal(t, want, due, when)
}

func TestTheTablesStandInTheOneSchemaOfTheAddress(t *testing.T) {
	t.Parallel()
	server, err := url.Parse(storetest.DatabaseURL(t))
	require.NoError(t, err)
	at := func(searchPath string) string {
		address := *server
		query := address.Query()
		query.Del("search_path")
		if searchPath != "" {
			query.Set("search_path", searchPath)
		}
		address.RawQuery = query.Encode()
		return address.String()
	}

	for _, row := range []struct {
		searchPath, schema string
		made               []string
	}{
		{"example_login", "example_login", []string{"example_login"}},
		{"", "public", []string{"example_login", "public"}},
	} {
		login := open(t, at(row.searchPath))
		require.Equal(t, row.schema, login.Schema)
		_, err = login.Pool.Exec(t.Context(), `create schema if not exists `+row.schema)
		require.NoError(t, err)
		require.NoError(t, login.Migrate(t.Context()))
		var made []string
		require.NoError(t, login.Pool.QueryRow(t.Context(), `select array_agg(schemaname::text order by schemaname) from pg_tables where tablename = 'connection_label_key'`).Scan(&made))
		require.Equal(t, row.made, made, "the schemas with the login's tables after a start with the search_path %q", row.searchPath)
		key, err := login.LabelKey(t.Context())
		require.NoError(t, err)
		require.Len(t, key, 32)
	}
	for _, searchPath := range []string{"one,two", `"$user", public`, "Login", `"Login"`, "\tlogin", "login\n"} {
		_, err := logindb.Open(t.Context(), setting, at(searchPath), time.Minute)
		require.ErrorContains(t, err, setting, "the search_path %q", searchPath)
	}
	for _, twice := range []string{"&SEARCH_PATH=example_login", "&idle_in_transaction_session_timeout=1&IDLE_IN_TRANSACTION_SESSION_TIMEOUT=1"} {
		_, err = logindb.Open(t.Context(), setting, at("example_login")+twice, time.Minute)
		require.ErrorContains(t, err, "more than once", twice)
	}
}

func TestOpenAsksNothingOfTheDatabase(t *testing.T) {
	t.Parallel()
	login := open(t, "postgres://login:example-password@127.0.0.1:1/login?search_path=login")
	require.Equal(t, "login", login.Schema)

	_, err := logindb.Open(t.Context(), setting, "postgres://login:example-password@127.0.0.1:port/login", time.Minute)
	require.ErrorContains(t, err, setting)
	require.NotContains(t, err.Error(), "example-password")
}

func TestAMigrationIsDueWhereTheListAndTheDatabaseDiffer(t *testing.T) {
	t.Parallel()
	login := open(t, storetest.DatabaseURL(t))
	requireDue(t, login, true, "in a new database")
	require.NoError(t, login.Migrate(t.Context()))

	const migrationLock = 8330001
	another, err := login.Pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = another.Rollback(t.Context()) }()
	_, err = another.Exec(t.Context(), `select pg_advisory_xact_lock($1)`, migrationLock)
	require.NoError(t, err)
	requireDue(t, login, false, "once the tables are made, while another broker holds the lock of the migrations")
	require.NoError(t, another.Rollback(t.Context()))

	record := func(statement string) {
		t.Helper()
		tag, err := login.Pool.Exec(t.Context(), statement)
		require.NoError(t, err)
		require.EqualValues(t, 1, tag.RowsAffected(), statement)
	}
	record(`insert into nats_login_schema_migrations (version, name, checksum) values (9999, '9999_a_later_release.up.sql', repeat('ab', 32))`)
	requireDue(t, login, false, "over a version that only a later release has")
	require.NoError(t, login.Migrate(t.Context()))
	record(`delete from nats_login_schema_migrations where version = 2`)
	requireDue(t, login, true, "where a version of this release is not recorded")
	record(`update nats_login_schema_migrations set name = '0001_another_build.up.sql' where version = 1`)
	require.True(t, pgmigrate.IsRefusal(login.Migrate(t.Context())), "another build's file for a version of this release has to stop the start")
	record(`insert into nats_login_schema_migrations select 2, applied_at, name, checksum, applied_checksum from nats_login_schema_migrations where version = 9999`)
	requireDue(t, login, true, "where each version is recorded and one has another build's file")
}

func TestEachDatabaseHasItsOwnId(t *testing.T) {
	t.Parallel()
	idOf := func(login *logindb.Database) (id string) {
		t.Helper()
		require.NoError(t, login.Pool.QueryRow(t.Context(), `select id::text from login_database`).Scan(&id))
		return id
	}
	first, second, older := open(t, storetest.DatabaseURL(t)), open(t, storetest.DatabaseURL(t)), open(t, storetest.DatabaseURL(t))
	require.NoError(t, first.Migrate(t.Context()))
	require.NoError(t, second.Migrate(t.Context()))
	id := idOf(first)
	require.NotEqual(t, id, idOf(second), "the ids of two new databases")
	require.NoError(t, first.Migrate(t.Context()))
	require.Equal(t, id, idOf(first), "the id after a second Migrate")

	toVersion6 := logindb.Migrations()
	names, err := fs.Glob(toVersion6.Files, "migrations/000[1-6]_*")
	require.NoError(t, err)
	require.Len(t, names, 6)
	files := fstest.MapFS{}
	for _, name := range names {
		text, err := fs.ReadFile(toVersion6.Files, name)
		require.NoError(t, err)
		files[name] = &fstest.MapFile{Data: text}
	}
	toVersion6.Files = files
	require.NoError(t, (&store.Store{Pool: older.Pool}).MigrateSet(t.Context(), toVersion6))
	requireDue(t, older, true, "in a database at version 6")
	require.NoError(t, older.Migrate(t.Context()))
	require.NotContains(t, []string{id, idOf(second)}, idOf(older), "the id of a database that was at version 6")
}

func TestAReadThatASilentConnectionHoldsEndsWithItsTime(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		statement string
		read      func(context.Context, *logindb.Database) error
	}{
		"which-tables-are-made": {"information_schema.columns", func(ctx context.Context, login *logindb.Database) error {
			_, err := login.MigrationDue(ctx)
			return err
		}},
		"the-key-of-the-labels": {"connection_label_key", func(ctx context.Context, login *logindb.Database) error {
			_, err := login.LabelKey(ctx)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, silent, endRelay := silentFrom(t, storetest.URL(t), row.statement)
			defer endRelay()
			login := open(t, address)
			reading, end := context.WithCancel(t.Context())
			defer end()
			ended := make(chan error, 1)
			go func() { ended <- row.read(reading, login) }()
			testwait.Receive(t, "the first connection to go silent", silent)
			end()
			require.ErrorIs(t, testwait.Receive(t, "the read to end with its time", ended), context.Canceled)
			require.NoError(t, row.read(testwait.Context(t), login), "the pool gave the silent connection to the next read")
		})
	}
}

func TestAMigrationThatIsCutIsMadeWholeByTheNext(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	address, silent, endRelay := silentFrom(t, databaseURL, "create table session_paths")
	defer endRelay()
	login, watch, uncut := open(t, address), open(t, databaseURL), open(t, storetest.DatabaseURL(t))
	made := func(in *logindb.Database) (tables []string) {
		t.Helper()
		require.NoError(t, in.Pool.QueryRow(t.Context(), `select array_agg(tablename::text order by tablename) from pg_tables where schemaname = 'public'`).Scan(&tables))
		return tables
	}

	migrating, cut := context.WithCancel(t.Context())
	defer cut()
	ended := make(chan error, 1)
	go func() { ended <- login.Migrate(migrating) }()
	testwait.Receive(t, "the migration's connection to go silent", silent)
	cut()
	require.ErrorIs(t, testwait.Receive(t, "the migration to end with its time", ended), context.Canceled)
	require.Empty(t, made(watch), "tables that the cut migration left")

	require.NoError(t, login.Migrate(testwait.Context(t)))
	require.NoError(t, uncut.Migrate(t.Context()))
	require.Equal(t, made(uncut), made(watch))
	requireDue(t, login, false, "after the migration that was made whole")
	_, err := login.LabelKey(t.Context())
	require.NoError(t, err)
}

func TestEveryCopyWaitsBehindASilentMigrationUntilItsConnectionIsEndedOnTheServer(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	address, silent, endRelay := silentFrom(t, databaseURL, "create table session_paths")
	defer endRelay()
	first, next, operator := open(t, address), open(t, databaseURL), open(t, databaseURL)
	migrating, cut := context.WithCancel(t.Context())
	defer cut()
	firstEnded, nextEnded := make(chan error, 1), make(chan error, 1)
	go func() { firstEnded <- first.Migrate(migrating) }()
	testwait.Receive(t, "the first copy's connection to go silent", silent)
	go func() { nextEnded <- next.Migrate(t.Context()) }()

	var pid uint32
	var state string
	require.NoError(t, operator.Pool.QueryRow(t.Context(), `select a.pid, a.state from pg_locks l join pg_stat_activity a using (pid)
		where l.locktype = 'advisory' and l.objid = 8330001 and l.granted and a.datname = current_database()`).Scan(&pid, &state))
	require.Equal(t, "idle in transaction", state)
	testwait.Until(t, "the next copy to wait for the lock of the migrations", func() (int, bool) {
		waiting := len(storetest.LockWaitersBehind(t, operator.Pool, pid))
		return waiting, waiting == 1
	})
	require.Empty(t, nextEnded, "the next copy did not wait")

	_, err := operator.Pool.Exec(t.Context(), `select pg_terminate_backend($1)`, pid)
	require.NoError(t, err)
	require.NoError(t, testwait.Receive(t, "the next copy to make the tables", nextEnded))
	requireDue(t, operator, false, "after the next copy made the tables")
	cut()
	require.Error(t, testwait.Receive(t, "the first copy's migration to end", firstEnded))
}

func spelled(params map[string]string, name string) map[string]string {
	found := map[string]string{}
	for given, value := range params {
		if strings.EqualFold(given, name) {
			found[given] = value
		}
	}
	return found
}

func TestTheServerEndsASilentMigrationByItself(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	for named, want := range map[string]string{"": "1min", "&IDLE_IN_TRANSACTION_SESSION_TIMEOUT=90000": "90s"} {
		login := open(t, databaseURL+named)
		var limit string
		require.NoError(t, login.Pool.QueryRow(t.Context(), `show idle_in_transaction_session_timeout`).Scan(&limit))
		require.Equal(t, want, limit, "the time that the server gives a connection that says nothing within a transaction, with %q in the address", named)
		require.Equal(t, map[string]string{"idle_in_transaction_session_timeout": login.Pool.Config().ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]},
			spelled(login.Pool.Config().ConnConfig.RuntimeParams, "idle_in_transaction_session_timeout"), "the setting goes out once")
	}

	address, silent, endRelay := silentFrom(t, databaseURL+"&idle_in_transaction_session_timeout=2000", "create table session_paths")
	defer endRelay()
	first, next := open(t, address), open(t, databaseURL)
	migrating, cut := context.WithCancel(t.Context())
	defer cut()
	firstEnded := make(chan error, 1)
	go func() { firstEnded <- first.Migrate(migrating) }()
	testwait.Receive(t, "the first copy's connection to go silent", silent)
	require.NoError(t, next.Migrate(testwait.Context(t)))
	requireDue(t, next, false, "after the next copy made the tables")
	cut()
	require.Error(t, testwait.Receive(t, "the first copy's migration to end", firstEnded))
}

func TestTheHoldsTablesAreTheSameInBothLists(t *testing.T) {
	t.Parallel()
	own := open(t, storetest.DatabaseURL(t))
	require.NoError(t, own.Migrate(t.Context()))
	of := func(pool *pgxpool.Pool) map[string][]string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `with held as (
				select oid, relname from pg_class where relnamespace = current_schema()::regnamespace and relkind = 'r'
					and (relname like 'nats\_hold%' or relname = 'nats_cutover')
			)
			select relname::text, array(
				select format('%s %s not null %s default %s', a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid))
				from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
				where a.attrelid = held.oid and a.attnum > 0 and not a.attisdropped order by a.attnum
			) || array(
				select conname || ' ' || pg_get_constraintdef(oid) from pg_constraint where conrelid = held.oid order by conname
			) || array(
				select pg_get_indexdef(indexrelid, 0, true) from pg_index where indrelid = held.oid and not indisprimary order by 1
			) from held`)
		require.NoError(t, err)
		tables := map[string][]string{}
		var name string
		var parts []string
		_, err = pgx.ForEachRow(rows, []any{&name, &parts}, func() error {
			tables[name] = parts
			return nil
		})
		require.NoError(t, err)
		return tables
	}
	brokers := of(storetest.Open(t).Pool)
	require.Len(t, brokers, 5)
	require.Equal(t, brokers, of(own.Pool), "the hold's tables of the login's own list against those of the broker's")
}
