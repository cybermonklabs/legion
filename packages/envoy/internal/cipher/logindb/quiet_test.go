package logindb_test

import (
	"bytes"
	"context"
	"io/fs"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	exampleChange = "9001_example.up.sql"
	exampleText   = "alter table session_path_changes add column example text"
)

func openWithTheChange(t *testing.T, databaseURL string) *logindb.Database {
	t.Helper()
	login := open(t, databaseURL)
	require.NoError(t, login.AddMigration(exampleChange, exampleText))
	return login
}

func requireNoLock(t *testing.T, watch *logindb.Database, when string) {
	t.Helper()
	rows, err := watch.Pool.Query(t.Context(), `select format('%s of %s by %s', mode, coalesce(relation::regclass::text, locktype), pid) from pg_locks
		where database = (select oid from pg_database where datname = current_database()) and pid <> pg_backend_pid()
			and (locktype = 'advisory' or relation >= 16384)`)
	require.NoError(t, err)
	locks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.Empty(t, locks, "the locks "+when)
}

func TestAChangeOfAnOldTableNeverWaitsForItsClient(t *testing.T) {
	t.Parallel()
	changed := func(t *testing.T, watch *logindb.Database) (changed bool) {
		t.Helper()
		require.NoError(t, watch.Pool.QueryRow(t.Context(), `select exists (select from nats_login_schema_migrations where version = 9001)
			and exists (select from pg_attribute where attrelid = 'session_path_changes'::regclass and attname = 'example')`).Scan(&changed))
		return changed
	}
	t.Run("its-answer-is-lost", func(t *testing.T) {
		t.Parallel()
		databaseURL := storetest.URL(t)
		login, watch := openWithTheChange(t, lostAnswers(t, databaseURL, exampleText)), openWithTheChange(t, databaseURL)
		ended := make(chan error, 1)
		go func() { ended <- login.Migrate(testwait.Context(t)) }()
		testwait.Eventually(t, "the change to be made and recorded", func() bool { return changed(t, watch) })
		requireNoLock(t, watch, "after a change whose client says nothing more")
		require.Empty(t, ended, "the client went on, so it had the answer")
		require.NoError(t, testwait.Receive(t, "the copy to go on over a new connection", ended))
	})
	t.Run("it-never-reaches-the-server", func(t *testing.T) {
		t.Parallel()
		databaseURL := storetest.URL(t)
		address, silent, endRelay := silentFrom(t, databaseURL, exampleText)
		defer endRelay()
		login, watch := openWithTheChange(t, address), openWithTheChange(t, databaseURL)
		ended := make(chan error, 1)
		go func() { ended <- login.Migrate(testwait.Context(t)) }()
		testwait.Receive(t, "the connection of the change to go silent", silent)
		requireNoLock(t, watch, "before a change whose client went silent")
		require.False(t, changed(t, watch))
		require.NoError(t, watch.Migrate(testwait.Context(t)))
		require.Empty(t, ended, "the other copy waited until the silent one went on")
		require.NoError(t, testwait.Receive(t, "the silent copy to go on over a new connection", ended))
	})
}

func TestTheTablesOfAnOlderReleaseAreMadeUpBesideItsReads(t *testing.T) {
	t.Parallel()
	all := logindb.Migrations()
	names, err := fs.Glob(all.Files, "migrations/*.up.sql")
	require.NoError(t, err)
	tables := func(t *testing.T, in *logindb.Database) (tables []string) {
		t.Helper()
		require.NoError(t, in.Pool.QueryRow(t.Context(), `select array_agg(format('%I', tablename) order by tablename) from pg_tables where schemaname = 'public'`).Scan(&tables))
		return tables
	}
	for released, altered := range map[int][]string{2: {"session_path_changes"}, 3: {"session_path_changes", "session_lists"}} {
		t.Run(filepath.Base(names[released-1]), func(t *testing.T) {
			t.Parallel()
			databaseURL := storetest.DatabaseURL(t)
			older, err := store.New(t.Context(), setting, databaseURL)
			require.NoError(t, err)
			t.Cleanup(older.Close)
			files := fstest.MapFS{}
			for _, name := range names[:released] {
				text, err := fs.ReadFile(all.Files, name)
				require.NoError(t, err)
				files[name] = &fstest.MapFile{Data: text}
			}
			require.NoError(t, older.MigrateSet(t.Context(), store.MigrationSet{Files: files, Table: all.Table}))

			login := open(t, databaseURL)
			requireDue(t, login, true, "over the tables of an older release")
			var standing []string
			for _, table := range tables(t, login) {
				if table != all.Table && !slices.Contains(altered, table) {
					standing = append(standing, table)
				}
			}
			holder, err := older.Pool.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
			_, err = holder.Exec(t.Context(), `lock table `+strings.Join(standing, ", ")+` in access exclusive mode`)
			require.NoError(t, err)

			require.NoError(t, login.Migrate(testwait.Context(t)), "a migration that reads or changes one of %q, which a sign-in reads", standing)
			requireDue(t, login, false, "once the older release's tables are made up")
			fresh := open(t, storetest.DatabaseURL(t))
			require.NoError(t, fresh.Migrate(t.Context()))
			require.Equal(t, tables(t, fresh), tables(t, login))
		})
	}
}

func TestAMigrationsLostConnectionGivesItsPlaceUpAtOnce(t *testing.T) {
	t.Parallel()
	const text = "create table examples_of_a_place (id integer)"
	databaseURL := storetest.URL(t)
	watch := open(t, databaseURL)
	broker, err := store.New(t.Context(), setting, lostAnswers(t, databaseURL, text)+"&pool_max_conns=1")
	require.NoError(t, err)
	t.Cleanup(broker.Close)
	requireConnections := func(want int, when string) {
		t.Helper()
		testwait.Until(t, when, func() (connections int, as bool) {
			require.NoError(t, watch.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid() and position($1 in query) > 0`, text).Scan(&connections))
			return connections, connections == want
		})
	}
	ended := make(chan error, 1)
	go func() {
		ended <- broker.MigrateSet(testwait.Context(t), store.MigrationSet{
			Files: fstest.MapFS{"migrations/0001_place.up.sql": &fstest.MapFile{Data: []byte(text)}}, Table: "examples_schema_migrations", OneQuery: true,
		})
	}()
	requireConnections(1, "the migration's connection to go silent")
	requireConnections(0, "the server to end that connection")
	began := time.Now()
	require.NoError(t, testwait.Receive(t, "the migration to go on over the pool's one place", ended))
	require.Less(t, time.Since(began), 10*time.Second, "the time until that place had another connection")
}

// goneFrom is the address of a relay to databaseURL. A connection that sends statement ends there for the client alone,
// as where the network goes away: the server gets nothing more of it, and no end of it either.
func goneFrom(t *testing.T, databaseURL, statement string) (address string, gone <-chan struct{}) {
	t.Helper()
	left := make(chan struct{})
	var once sync.Once
	address, _ = storetest.Relay(t, databaseURL, "disable", func(ctx context.Context, client, server net.Conn) {
		away := false
		var answers sync.WaitGroup
		answers.Go(func() {
			defer client.Close()
			copyThrough(client, server, func([]byte) bool { return true })
		})
		copyThrough(server, client, func(sent []byte) bool {
			if bytes.Contains(sent, []byte(statement)) {
				once.Do(func() { away = true; close(left) })
			}
			return !away
		})
		if away {
			<-ctx.Done()
		}
		_ = server.Close()
		answers.Wait()
	})
	return address, left
}

func TestAMigrationThatLosesItsConnectionAtTheUnlockKeepsNobodyWaiting(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	address, gone := goneFrom(t, databaseURL, "pg_advisory_unlock")
	set := store.MigrationSet{Table: "examples_schema_migrations", Files: fstest.MapFS{
		"migrations/0001_table.up.sql": {Data: []byte("create table examples_of_a_lock (id integer)")},
		"migrations/0002_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists examples_by_id on examples_of_a_lock (id)")},
	}}
	migrate := func(address string) <-chan error {
		broker, err := store.New(t.Context(), setting, address)
		require.NoError(t, err)
		t.Cleanup(broker.Close)
		ended := make(chan error, 1)
		go func() { ended <- broker.MigrateSet(testwait.Context(t), set) }()
		return ended
	}
	first := migrate(address)
	testwait.Receive(t, "the connection to go away at the unlock", gone)
	next := migrate(databaseURL)
	require.NoError(t, testwait.Receive(t, "the next copy to get the lock that the lost connection holds", next))
	require.NoError(t, testwait.Receive(t, "the copy that lost its connection to go on", first))
}

func TestACopyWhoseChangeAnotherOneMadeFirstGoesOn(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	watch := open(t, databaseURL)
	reader, err := watch.Pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = reader.Rollback(context.WithoutCancel(t.Context())) }()
	_, err = reader.Exec(t.Context(), `select from session_path_changes`)
	require.NoError(t, err)

	const copies = 3
	ended := make(chan error, copies)
	for range copies {
		login := openWithTheChange(t, databaseURL)
		go func() { ended <- login.Migrate(testwait.Context(t)) }()
	}
	testwait.Until(t, "each copy to have sent its change, which the reader keeps out", func() (int, bool) {
		var trying int
		require.NoError(t, watch.Pool.QueryRow(t.Context(), `select count(distinct pid) from pg_stat_activity where datname = current_database() and backend_type = 'client backend'
			and pid <> pg_backend_pid() and (query like '%add column example%' or query = 'rollback' or query like '%pg_locks h%')`).Scan(&trying))
		return trying, trying == copies
	})
	require.Empty(t, ended, "a copy ended while the table was held")
	require.NoError(t, reader.Rollback(t.Context()))
	for range copies {
		require.NoError(t, testwait.Receive(t, "each copy to go on", ended))
	}
}

func TestEachMigrationOfTheLoginIsOneShortQuery(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.Load(logindb.Migrations().Files, "migrations")
	require.NoError(t, err)
	const why = "a sign-in at every running copy waits while a migration holds its tables, so the runner sends each one as one query and bounds it: "
	for _, migration := range migrations {
		require.False(t, migration.NonTransactional, why+"%s needs more than one", migration.Name)
		require.Zero(t, migration.StatementTimeout, why+"%s asks for a time of its own", migration.Name)
		for _, setting := range []string{"lock_timeout", "statement_timeout"} {
			require.NotContains(t, strings.ToLower(migration.SQL), setting, why+"%s sets one itself", migration.Name)
		}
	}
}
