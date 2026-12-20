package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/migrationid"
)

// baseRunnerMigrate retains the base runner's integer table and all-in-one
// transaction for this upgrade fixture. It runs the real numbered SQL and records
// each file's identity, rather than fabricating already-applied rows.
func baseRunnerMigrate(ctx context.Context, s *Store, set fs.FS) error {
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		return err
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer releaseMigrationConn(ctx, conn)
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, s.locking, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `create table if not exists broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
			return err
		}
		rows, _, err := pgmigrate.ReconcileRecorded(ctx, tx, versionTable, migrations)
		if err != nil {
			return err
		}
		applied := map[int]bool{}
		for _, row := range rows {
			applied[row.Version] = true
		}
		for _, migration := range migrations {
			if applied[migration.Version] {
				continue
			}
			if err := s.locking.Exec(ctx, tx, migration, s.Pool.Config().BeforeConnect); err != nil {
				return err
			}
			if err := pgmigrate.Record(ctx, tx, versionTable, migration); err != nil {
				return err
			}
		}
		return nil
	})
}

// numberedMigrations is the embedded set's numbered files, the ones the base's runner applied:
// every migration at or below the version that closed the numbered series (migrationid.ClosedAt).
func numberedMigrations(t *testing.T) fstest.MapFS {
	t.Helper()
	numbered, _ := numberedMigrationSet(t)
	return numbered
}

// numberedMigrationSet is numberedMigrations with the versions of its files, in order.
func numberedMigrationSet(t *testing.T) (fstest.MapFS, []int64) {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		versions[migration.Version] = migration.Name
	}
	closedAt, err := migrationid.ClosedAt(versions)
	if err != nil {
		t.Fatal(err)
	}
	// The base runner applied its whole set in one transaction, so its numbered history holds
	// no concurrent index.
	numbered := fstest.MapFS{}
	var applied []int64
	for _, migration := range migrations {
		if migration.Version <= closedAt && !migration.NonTransactional {
			numbered["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
			applied = append(applied, int64(migration.Version))
		}
	}
	return numbered, applied
}

func TestMigrateWidensTheBaseRunnersNumberedVersionsWithoutChangingTheirHistory(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	numbered, applied := numberedMigrationSet(t)
	if err := baseRunnerMigrate(ctx, s, numbered); err != nil {
		t.Fatalf("base runner: %v", err)
	}
	type history struct {
		Version                 int64
		At                      time.Time
		Name, Checksum, Applied string
	}
	read := func() []history {
		t.Helper()
		rows, err := s.Pool.Query(ctx, "select version::bigint, applied_at, name, checksum, applied_checksum from broker_schema_migrations order by version")
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[history])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := read()
	if len(before) != len(numbered) {
		t.Fatalf("base fixture records %d versions, want the %d numbered transactional files", len(before), len(numbered))
	}
	for i, row := range before {
		if row.Version != applied[i] {
			t.Fatalf("base history version %d = %d", applied[i], row.Version)
		}
	}
	if err := s.migrateAll(ctx, numbered); err != nil {
		t.Fatal(err)
	}
	var dataType string
	if err := s.Pool.QueryRow(ctx, `select data_type from information_schema.columns where table_schema=current_schema() and table_name='broker_schema_migrations' and column_name='version'`).Scan(&dataType); err != nil || dataType != "bigint" {
		t.Fatalf("version column = %q, %v; want bigint", dataType, err)
	}
	if after := read(); !reflect.DeepEqual(before, after) {
		t.Fatalf("widening changed applied history:\nbefore: %+v\nafter: %+v", before, after)
	}
	// Record a later release's version and boot the base runner again: unknown
	// versions are retained, not refused or reassigned to a numbered migration.
	set := maps.Clone(numbered)
	set["migrations/20261201000000_expansion.up.sql"] = &fstest.MapFile{Data: []byte("create table maintenance_expansion (id integer)")}
	if err := s.migrateAll(ctx, set); err != nil {
		t.Fatal(err)
	}
	if err := baseRunnerMigrate(ctx, s, numbered); err != nil {
		t.Fatalf("base runner boot over widened, expanded schema: %v", err)
	}
	if after := read(); len(after) != len(before)+1 || !reflect.DeepEqual(before, after[:len(before)]) {
		t.Fatal("base runner changed numbered history or lost the new version")
	}
}

func TestMigrateAppliesLateTimestampFilesOnceInPendingOrder(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	set := fstest.MapFS{
		"migrations/0001_order.up.sql":           {Data: []byte("create table maintenance_order (id serial, label text); insert into maintenance_order (label) values ('numbered')")},
		"migrations/20261202000000_newer.up.sql": {Data: []byte("insert into maintenance_order (label) values ('newer')")},
	}
	if err := s.migrateAll(ctx, set); err != nil {
		t.Fatal(err)
	}
	set["migrations/20261201000000_late.up.sql"] = &fstest.MapFile{Data: []byte("insert into maintenance_order (label) values ('late')")}
	set["migrations/20261203000000_latest.up.sql"] = &fstest.MapFile{Data: []byte("insert into maintenance_order (label) values ('latest')")}
	for range 2 {
		if err := s.migrateAll(ctx, set); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.Pool.Query(ctx, "select label from maintenance_order order by id")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"numbered", "newer", "late", "latest"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("execution order = %v, %v; want %v", got, err, want)
	}
}

func concurrentSet(expression string) fstest.MapFS {
	return fstest.MapFS{
		"migrations/0001_source.up.sql":          {Data: []byte("create table maintenance_source (id integer); insert into maintenance_source values (0), (2)")},
		"migrations/20261201000000_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists maintenance_index on maintenance_source (" + expression + ")")},
		"migrations/20261202000000_after.up.sql": {Data: []byte("create table maintenance_after as select indisvalid as valid from pg_index where indexrelid='maintenance_index'::regclass")},
	}
}

func TestMigrateAllBuildsOutsideTheMigrationLockAndServingRefusesUntilComplete(t *testing.T) {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	s := emptySchemaStore(t)
	set := concurrentSet("id")
	if err := s.migrateAll(ctx, fstest.MapFS{"migrations/0001_source.up.sql": set["migrations/0001_source.up.sql"]}); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background())
	if _, err := held.Exec(ctx, "update maintenance_source set id=id"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.migrateAll(ctx, set) }()
	var builder int32
	testwait.Until(t, "the concurrent index build waiting behind the writer", func() (string, bool) {
		err := s.Pool.QueryRow(ctx, `select coalesce((select a.pid from pg_stat_activity a where a.datname=current_database() and a.query like '%create index concurrently%maintenance_index%' and $1=any(pg_blocking_pids(a.pid)) limit 1), 0)`, int32(holder.PgConn().PID())).Scan(&builder)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("builder pid %d", builder), builder != 0
	})
	var locks int
	if err := s.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid=$1 and locktype='advisory' and classid=0 and objid=8330001 and objsubid=1 and granted`, builder).Scan(&locks); err != nil || locks != 0 {
		t.Fatalf("builder holds %d boot locks, %v; want none", locks, err)
	}
	// The same pg_locks query must see the key on a control transaction.
	control, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(context.Background())
	if err := lockAndPin(ctx, s.locking, control); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid=$1 and locktype='advisory' and classid=0 and objid=8330001 and objsubid=1 and granted`, int32(control.Conn().PgConn().PID())).Scan(&locks); err != nil || locks != 1 {
		t.Fatalf("control holds %d boot locks, %v; want one", locks, err)
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := checkServingSet(t, s, set); err == nil || !strings.Contains(err.Error(), "missing required migration 20261201000000 (20261201000000_index.up.sql)") {
		t.Fatalf("serving gate while the concurrent build is still held = %v; want its pending migration", err)
	}
	var recorded int
	if err := s.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("held build recorded %d versions, %v; want only its source migration", recorded, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the explicit runner after releasing its held build", done); err != nil {
		t.Fatalf("explicit migrate: %v", err)
	}
	if err := checkServingSet(t, s, set); err != nil {
		t.Fatalf("serving gate after explicit migration: %v", err)
	}
	if err := s.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&recorded); err != nil || recorded != 3 {
		t.Fatalf("completed build recorded %d versions, %v; want all three", recorded, err)
	}
	var valid bool
	if err := s.Pool.QueryRow(ctx, "select valid from maintenance_after").Scan(&valid); err != nil || !valid {
		t.Fatalf("later migration saw valid index = %t, %v", valid, err)
	}
	if err := s.migrateAll(ctx, set); err != nil {
		t.Fatalf("idempotent explicit migrate: %v", err)
	}
}

func TestMigrateAllRepairsAFailedConcurrentIndexBeforeRecordingIt(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	set := concurrentSet("(10 / id)")
	if err := s.migrateAll(ctx, set); err == nil {
		t.Fatal("division-by-zero build succeeded")
	}
	var count int
	if err := s.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed build recorded %d versions, %v; want only the source migration", count, err)
	}
	var valid bool
	if err := s.Pool.QueryRow(ctx, "select indisvalid from pg_index where indexrelid='maintenance_index'::regclass").Scan(&valid); err != nil || valid {
		t.Fatalf("failed build left valid=%t, %v; want a real INVALID index", valid, err)
	}
	if _, err := s.Pool.Exec(ctx, "update maintenance_source set id=1 where id=0"); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAll(ctx, set); err != nil {
		t.Fatalf("retry failed build: %v", err)
	}
	if err := s.Pool.QueryRow(ctx, "select valid from maintenance_after").Scan(&valid); err != nil || !valid {
		t.Fatalf("retry's later migration saw valid=%t, %v", valid, err)
	}
	if err := s.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&count); err != nil || count != 3 {
		t.Fatalf("successful retry recorded %d versions, %v; want all three", count, err)
	}
}
