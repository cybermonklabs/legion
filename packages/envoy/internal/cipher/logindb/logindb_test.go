package logindb_test

import (
	"context"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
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
	_, err = logindb.Open(t.Context(), setting, at("example_login")+"&SEARCH_PATH=example_login", time.Minute)
	require.ErrorContains(t, err, "more than once")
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
	_, err = login.MigrationDue(t.Context())
	require.True(t, pgmigrate.IsRefusal(err), "the question gave %v where each version is recorded and one has another build's file", err)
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
	made := func(in *logindb.Database, like string) (tables []string) {
		t.Helper()
		require.NoError(t, in.Pool.QueryRow(t.Context(), `select array_agg(tablename::text order by tablename) from pg_tables where schemaname = 'public' and tablename like $1`, like).Scan(&tables))
		return tables
	}

	migrating, cut := context.WithCancel(t.Context())
	defer cut()
	ended := make(chan error, 1)
	go func() { ended <- login.Migrate(migrating) }()
	testwait.Receive(t, "the migration's connection to go silent", silent)
	cut()
	require.ErrorIs(t, testwait.Receive(t, "the migration to end with its time", ended), context.Canceled)
	require.Empty(t, made(watch, `session\_path%`), "tables that the cut migration left")

	require.NoError(t, login.Migrate(testwait.Context(t)))
	require.NoError(t, uncut.Migrate(t.Context()))
	require.Equal(t, made(uncut, "%"), made(watch, "%"))
	requireDue(t, login, false, "after the migration that was made whole")
	_, err := login.LabelKey(t.Context())
	require.NoError(t, err)
}

// betweenTrips is a statement of the runner in a transaction that holds the lock of the migrations and that
// waits for one more.
const betweenTrips = "create table if not exists \"nats_login_schema_migrations\""

func TestEveryCopyWaitsBehindASilentMigrationUntilItsConnectionIsEndedOnTheServer(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	address, silent, endRelay := silentFrom(t, databaseURL, betweenTrips)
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

func TestAMigrationWhoseStatementReachesTheServerInPartHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	var cut atomic.Bool
	inPart := make(chan struct{})
	address, _ := storetest.Relay(t, databaseURL, "disable", func(_ context.Context, client, server net.Conn) {
		var answers sync.WaitGroup
		answers.Go(func() {
			defer client.Close()
			_, _ = io.Copy(client, server)
		})
		copyThrough(server, client, withoutTheEndOf("pg_advisory_xact_lock(", server, &cut, inPart))
		_ = server.Close()
		answers.Wait()
	})
	first, next, operator := open(t, address), open(t, databaseURL), open(t, databaseURL)
	firstEnded, nextEnded := make(chan error, 1), make(chan error, 1)
	go func() { firstEnded <- first.Migrate(t.Context()) }()
	testwait.Receive(t, "a statement to reach the server in part", inPart)
	testwait.Until(t, "the server to hold the lock of the migrations for a statement without its end", func() (state string, as bool) {
		require.NoError(t, operator.Pool.QueryRow(t.Context(), `select coalesce((select a.state || ' ' || a.wait_event from pg_locks l join pg_stat_activity a using (pid)
			where l.locktype = 'advisory' and l.objid = 8330001 and l.granted and a.datname = current_database()), '')`).Scan(&state))
		return state, state == "active ClientRead"
	})
	go func() { nextEnded <- next.Migrate(t.Context()) }()

	require.NoError(t, testwait.Receive(t, "the next copy's migration to end", nextEnded))
	require.NoError(t, testwait.Receive(t, "the first copy's migration to end over a new connection", firstEnded))
	requireDue(t, operator, false, "after both copies made the tables")
}

func TestTheServerEndsASilentMigrationByItself(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	for named, want := range map[string]string{"": "1min", "&IDLE_IN_TRANSACTION_SESSION_TIMEOUT=90000": "90s"} {
		var limit string
		require.NoError(t, logindb.InTx(t.Context(), open(t, databaseURL+named).Pool, pgx.TxOptions{}, func(tx pgx.Tx) (bool, error) {
			return false, tx.QueryRow(t.Context(), `show idle_in_transaction_session_timeout`).Scan(&limit)
		}))
		require.Equal(t, want, limit, "the time that the server gives a connection that says nothing within a transaction, with %q in the address", named)
	}

	address, silent, endRelay := silentFrom(t, databaseURL+"&idle_in_transaction_session_timeout=2000", betweenTrips)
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
