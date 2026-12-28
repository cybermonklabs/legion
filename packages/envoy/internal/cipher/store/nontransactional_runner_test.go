package store

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var concurrentRunnerFirst = &fstest.MapFile{Data: []byte(`create table concurrent_items (id integer not null);`)}
var concurrentRunnerIndex = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists concurrent_items_id on concurrent_items (id);")}

func TestBrokerMigratesTransactionalAndConcurrentStepsInOrder(t *testing.T) {
	s := emptySchemaStore(t)
	ctx := context.Background()
	set := fstest.MapFS{
		"migrations/0001_first.up.sql": concurrentRunnerFirst,
		"migrations/0002_index.up.sql": concurrentRunnerIndex,
		"migrations/0003_last.up.sql":  {Data: []byte(`insert into concurrent_items values (17);`)},
	}
	if err := s.migrate(ctx, set); err != nil {
		t.Fatalf("migrate ordered steps: %v", err)
	}
	var rows, versions int
	var valid bool
	if err := s.Pool.QueryRow(ctx, `select (select count(*) from concurrent_items where id=17), (select count(*) from broker_schema_migrations), (select indisvalid from pg_index where indexrelid='concurrent_items_id'::regclass)`).Scan(&rows, &versions, &valid); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || versions != 3 || !valid {
		t.Fatalf("rows=%d versions=%d valid=%t, want 1, 3, true", rows, versions, valid)
	}
}

func TestBrokerLogsWhatAMigrationWarnsOf(t *testing.T) {
	s := emptySchemaStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	set := fstest.MapFS{"migrations/0001_warns.up.sql": {Data: []byte(
		`do $$ begin raise notice 'said in passing'; raise warning 'said to the operator'; end $$;`)}}
	if err := s.migrate(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	logged := logs.String()
	for _, want := range []string{"level=WARN", "migration=0001_warns.up.sql", "said to the operator"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log lacks %q: %s", want, logged)
		}
	}
	if strings.Contains(logged, "said in passing") {
		t.Errorf("the log holds a notice: %s", logged)
	}
}

// The runner parses no migration at a boot (pgmigrate.LoadBuilt): a statement Postgres cannot read
// fails when its turn comes, as one it refuses does, with the batch before it committed.
func TestBrokerKeepsTheCommittedBatchWhenAConcurrentBuildFails(t *testing.T) {
	for _, row := range []struct{ name, statement string }{
		{"a missing column", "create index concurrently if not exists missing_column_index on concurrent_items (missing);"},
		{"a statement that does not parse", "create index concurrently if not exists unparsed_index on concurrent_items (id) where;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := emptySchemaStore(t)
			ctx := context.Background()
			set := fstest.MapFS{
				"migrations/0001_first.up.sql": concurrentRunnerFirst,
				"migrations/0002_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + row.statement)},
				"migrations/0003_last.up.sql":  {Data: []byte(`insert into concurrent_items values (17);`)},
			}
			if err := s.migrate(ctx, set); err == nil {
				t.Fatal("the build succeeded")
			}
			var first, later bool
			var versions int
			if err := s.Pool.QueryRow(ctx, `select to_regclass('concurrent_items') is not null,
				exists(select from concurrent_items where id=17), (select count(*) from broker_schema_migrations)`).
				Scan(&first, &later, &versions); err != nil {
				t.Fatal(err)
			}
			if !first || later || versions != 1 {
				t.Fatalf("first=%t later=%t versions=%d, want true, false, 1", first, later, versions)
			}
		})
	}
}

func TestBrokerRetriesConcurrentBuildAfterVersionRecordFails(t *testing.T) {
	s := emptySchemaStore(t)
	ctx := context.Background()
	first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `create function refuse_index_version() returns trigger language plpgsql as $$ begin if new.version=2 then raise exception 'record refused'; end if; return new; end $$; create trigger refuse_index_version before insert on broker_schema_migrations for each row execute function refuse_index_version()`); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst, "migrations/0002_index.up.sql": concurrentRunnerIndex}
	if err := s.migrate(ctx, set); err == nil {
		t.Fatal("migration succeeded despite version insert being refused")
	}
	var before uint32
	var valid, recorded bool
	if err := s.Pool.QueryRow(ctx, `select c.oid, i.indisvalid, exists(select from broker_schema_migrations where version=2) from pg_class c join pg_index i on i.indexrelid=c.oid where c.oid=to_regclass('concurrent_items_id')`).Scan(&before, &valid, &recorded); err != nil {
		t.Fatalf("index after failed record: %v", err)
	}
	if !valid || recorded {
		t.Fatalf("after failed record: valid=%t recorded=%t", valid, recorded)
	}
	if _, err := s.Pool.Exec(ctx, `drop trigger refuse_index_version on broker_schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx, set); err != nil {
		t.Fatalf("retry: %v", err)
	}
	var after uint32
	if err := s.Pool.QueryRow(ctx, `select 'concurrent_items_id'::regclass::oid`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("valid index rebuilt on retry: oid %d changed to %d", before, after)
	}
	if err := s.Pool.QueryRow(ctx, `select exists(select from broker_schema_migrations where version=2)`).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("version after retry: recorded=%t err=%v", recorded, err)
	}
}

func TestBrokerRebuildsInvalidConcurrentIndex(t *testing.T) {
	s := emptySchemaStore(t)
	ctx := context.Background()
	first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `insert into concurrent_items values (1),(1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `create unique index concurrently concurrent_items_id on concurrent_items (id)`); err == nil {
		t.Fatal("control: unique build succeeded over duplicate values")
	}
	var before uint32
	var valid bool
	if err := s.Pool.QueryRow(ctx, `select c.oid, i.indisvalid from pg_class c join pg_index i on i.indexrelid=c.oid where c.oid=to_regclass('concurrent_items_id')`).Scan(&before, &valid); err != nil || valid {
		t.Fatalf("control: failed build did not leave invalid index: valid=%t err=%v", valid, err)
	}
	set := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst, "migrations/0002_index.up.sql": concurrentRunnerIndex}
	if err := s.migrate(ctx, set); err != nil {
		t.Fatalf("retry over invalid index: %v", err)
	}
	var after uint32
	var recorded bool
	if err := s.Pool.QueryRow(ctx, `select c.oid, i.indisvalid, exists(select from broker_schema_migrations where version=2) from pg_class c join pg_index i on i.indexrelid=c.oid where c.oid=to_regclass('concurrent_items_id')`).Scan(&after, &valid, &recorded); err != nil {
		t.Fatal(err)
	}
	if after == before || !valid || !recorded {
		t.Fatalf("rebuild: before=%d after=%d valid=%t recorded=%t", before, after, valid, recorded)
	}
}

func TestBrokerConcurrentIndexBuildDoesNotBlockTokenWrites(t *testing.T) {
	s := emptySchemaStore(t, "pool_max_conns=6")
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `insert into concurrent_items values (1)`); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst, "migrations/0002_index.up.sql": concurrentRunnerIndex}
	done := make(chan error, 1)
	go func() { done <- s.migrate(ctx, set) }()
	testwait.Until(t, "the concurrent index to wait for the open writer", func() (bool, bool) {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database()
			and pid <> pg_backend_pid() and query like '%create index concurrently if not exists concurrent_items_id%'
			and $1=any(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	old, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(context.Background())
	oldCtx, cancelOld := context.WithTimeout(ctx, 5*time.Second)
	defer cancelOld()
	if _, err := old.Exec(oldCtx, `select pg_advisory_xact_lock(8330001)`); err != nil {
		t.Fatalf("old runner taking its migration key during the build: %v", err)
	}
	if err := old.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatalf("previous transactional migration set during the build: %v", err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := s.Pool.Exec(writeCtx, `insert into concurrent_items values (2)`); err != nil {
		t.Fatalf("write while index waits: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the index build to finish", done); err != nil {
		t.Fatal(err)
	}
}

func TestBrokerConcurrentMigrationKeepsTheLockUntilVersionIsRecorded(t *testing.T) {
	s := emptySchemaStore(t, "pool_max_conns=6")
	ctx := context.Background()
	first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `create function wait_for_index_record() returns trigger language plpgsql as $$
		begin if new.version=2 then perform pg_advisory_xact_lock(777); end if; return new; end $$;
		create trigger wait_for_index_record before insert on broker_schema_migrations for each row execute function wait_for_index_record()`); err != nil {
		t.Fatal(err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(777)`); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst, "migrations/0002_index.up.sql": concurrentRunnerIndex}
	one, two := make(chan error, 1), make(chan error, 1)
	go func() { one <- s.migrate(ctx, set) }()
	testwait.Until(t, "the first runner to wait while recording its built index", func() (bool, bool) {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `select exists(select from pg_locks where locktype='advisory' and database=(select oid from pg_database where datname=current_database()) and objid=777 and not granted)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	go func() { two <- s.migrate(ctx, set) }()
	testwait.Until(t, "the second runner to wait on the broker migration lock", func() (bool, bool) {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `select exists(select from pg_locks where locktype='advisory'
			and database=(select oid from pg_database where datname=current_database()) and objid=8330002 and granted)
			and exists(select from pg_stat_activity where datname=current_database() and pid <> pg_backend_pid()
			and state='idle' and query like '%pg_try_advisory_lock%')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the first runner to finish", one); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second runner to finish", two); err != nil {
		t.Fatal(err)
	}
	var versions int
	if err := s.Pool.QueryRow(ctx, `select count(*) from broker_schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 2 {
		t.Fatalf("versions=%d, want 2", versions)
	}
}

func TestBrokerRechecksRecordedVersionsAfterConcurrentBuild(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "matching earlier runner"
		if conflict {
			name = "conflicting earlier runner"
		}
		t.Run(name, func(t *testing.T) {
			s := emptySchemaStore(t, "pool_max_conns=6")
			ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
			defer stop()
			first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
			if err := s.migrate(ctx, first); err != nil {
				t.Fatal(err)
			}
			holder, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			var holderPID int32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `insert into concurrent_items values (1)`); err != nil {
				t.Fatal(err)
			}
			set := fstest.MapFS{
				"migrations/0001_first.up.sql": concurrentRunnerFirst,
				"migrations/0002_index.up.sql": concurrentRunnerIndex,
				"migrations/0003_last.up.sql":  {Data: []byte(`insert into concurrent_items values (17);`)},
			}
			done := make(chan error, 1)
			go func() { done <- s.migrate(ctx, set) }()
			testwait.Until(t, "the build to wait for the open writer", func() (bool, bool) {
				var waiting bool
				err := s.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database()
					and pid <> pg_backend_pid() and query like '%create index concurrently if not exists concurrent_items_id%'
					and $1=any(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			old, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer old.Rollback(context.Background())
			if _, err := old.Exec(ctx, `select pg_advisory_xact_lock(8330001)`); err != nil {
				t.Fatal(err)
			}
			recordSet := set
			if conflict {
				recordSet = fstest.MapFS{"migrations/0003_other.up.sql": {Data: []byte(`insert into concurrent_items values (99);`)}}
			}
			migrations, err := pgmigrate.LoadBuilt(recordSet, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			last := migrations[len(migrations)-1]
			if _, err := old.Exec(ctx, last.SQL); err != nil {
				t.Fatal(err)
			}
			if err := pgmigrate.Record(ctx, old, versionTable, last); err != nil {
				t.Fatal(err)
			}
			if err := old.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			err = testwait.Receive(t, "the builder to recheck the version table", done)
			if conflict && !pgmigrate.IsRefusal(err) {
				t.Fatalf("builder error = %v, want migration identity refusal", err)
			}
			if !conflict && err != nil {
				t.Fatalf("builder refused the matching recorded version: %v", err)
			}
			var recorded bool
			if err := s.Pool.QueryRow(ctx, `select exists(select from broker_schema_migrations where version=2)`).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded == conflict {
				t.Fatalf("conflict=%t: recorded index version=%t", conflict, recorded)
			}
		})
	}
}

func TestBrokerConcurrentBuildDoesNotDeadlockAnotherNewRunner(t *testing.T) {
	s := emptySchemaStore(t, "pool_max_conns=6")
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `insert into concurrent_items values (1)`); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst, "migrations/0002_index.up.sql": concurrentRunnerIndex}
	one, two := make(chan error, 1), make(chan error, 1)
	go func() { one <- s.migrate(ctx, set) }()
	testwait.Until(t, "the build to wait for the open writer", func() (bool, bool) {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database()
			and pid <> pg_backend_pid() and query like '%create index concurrently if not exists concurrent_items_id%'
			and $1=any(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	go func() { two <- s.migrate(ctx, set) }()
	testwait.Until(t, "the second new runner to wait for the mixed-run key", func() (bool, bool) {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `select
			exists(select from pg_locks where locktype='advisory'
				and database=(select oid from pg_database where datname=current_database()) and objid=8330002 and not granted)
			or exists(select from pg_stat_activity where datname=current_database() and pid <> pg_backend_pid()
				and state='idle' and query like '%pg_try_advisory_lock%')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the build to finish", one); err != nil {
		t.Fatalf("first runner: %v", err)
	}
	if err := testwait.Receive(t, "the second runner to finish", two); err != nil {
		t.Fatalf("second runner: %v", err)
	}
}

func TestBrokerPostBuildRecordWaitsForOlderRunnerBeyondMigrationTimeout(t *testing.T) {
	s := emptySchemaStore(t, "pool_max_conns=6")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst}
	if err := s.migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	s.locking.Timeout = 100 * time.Millisecond
	writer, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	var writerPID int32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `insert into concurrent_items values (1)`); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{"migrations/0001_first.up.sql": concurrentRunnerFirst, "migrations/0002_index.up.sql": concurrentRunnerIndex}
	done := make(chan error, 1)
	go func() { done <- s.migrate(ctx, set) }()
	builderPID := testwait.Until(t, "the concurrent build to wait behind the writer", func() (int32, bool) {
		var pid int32
		err := s.Pool.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity
			where datname=current_database() and query like '%create index concurrently if not exists concurrent_items_id%'
			and $1=any(pg_blocking_pids(pid)) limit 1), 0)`, writerPID).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	old, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(context.Background())
	var oldPID int32
	if err := old.QueryRow(ctx, `select pg_backend_pid()`).Scan(&oldPID); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(ctx, `select pg_advisory_xact_lock(8330001)`); err != nil {
		t.Fatal(err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the version record to wait beyond the migration timeout", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("migration returned while the older runner held its key: %v", err)
		default:
		}
		var waited bool
		err := s.Pool.QueryRow(ctx, `select exists(select from pg_locks
			where pid=$1 and locktype='advisory' and objid=8330001 and not granted
			and $2=any(pg_blocking_pids(pid)) and clock_timestamp()-waitstart > interval '300 milliseconds')`,
			builderPID, oldPID).Scan(&waited)
		if err != nil {
			t.Fatal(err)
		}
		return waited, waited
	})
	if err := old.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration to record the index after the older runner finishes", done); err != nil {
		t.Fatal(err)
	}
	var recorded bool
	if err := s.Pool.QueryRow(ctx, `select exists(select from broker_schema_migrations where version=2)`).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("index version recorded=%t: %v", recorded, err)
	}
}
