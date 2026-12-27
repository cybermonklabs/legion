package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const boundaryPrefixName = "20261227090001_boundary_prefix.up.sql"
const boundaryTargetName = "20261227090002_boundary_target.up.sql"
const boundaryTargetVersion = 20261227090002
const boundaryPrefixSQL = `create table first_table (id integer); create table second_table (id integer);`

func TestMigrationObservationBoundaries(t *testing.T) {
	t.Run("timeout_before_reset", func(t *testing.T) {
		for _, row := range []struct {
			name          string
			sql           string
			wantLock      time.Duration
			wantStatement time.Duration
		}{
			{"file_setting", "set local lock_timeout = '375ms'; set local statement_timeout = '750ms'; lock table first_table in share mode;", 375 * time.Millisecond, 750 * time.Millisecond},
			{"ordinary_default", "lock table first_table in share mode;", 5 * time.Second, pgmigrate.MigrationStatementTimeout},
			{"statement_timeout_zero", "set local statement_timeout = 0; lock table first_table in share mode;", 5 * time.Second, 0},
			{"declared_statement_timeout", "-- pgmigrate:statement-timeout 120s\nselect 1;", 5 * time.Second, 120 * time.Second},
			{"declared_statement_timeout_overridden", "-- pgmigrate:statement-timeout 120s\nset local statement_timeout = '1s'; lock table first_table in share mode;", 5 * time.Second, time.Second},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := newBoundaryFixture(t)
				migration := boundaryMigration(row.sql)
				var observation migrationObservation
				var afterResetLock, afterResetStatement time.Duration
				f.store.SetMigrationStatementObserverForTest(func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
					if err := versionPresent(ctx, tx, migration, false); err != nil {
						return err
					}
					var err error
					observation.Timeout, err = readMigrationTimeout(ctx, tx, m)
					return err
				})
				f.store.SetMigrationRecordObserverForTest(func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
					if err := versionPresent(ctx, tx, migration, true); err != nil {
						return err
					}
					setting, err := readMigrationTimeout(ctx, tx, m)
					if err != nil {
						return err
					}
					afterResetLock, afterResetStatement = setting.LockTimeout, setting.StatementTimeout
					observation.Transaction, err = captureMigrationTransaction(ctx, tx, m)
					return err
				})
				f.migrate(t, row.sql)
				if err := observation.complete(migration); err != nil {
					t.Fatal(err)
				}
				if got := observation.Timeout.LockTimeout; got != row.wantLock {
					t.Errorf("effective file lock_timeout = %v, want %v", got, row.wantLock)
				}
				if got := observation.Timeout.StatementTimeout; got != row.wantStatement {
					t.Errorf("effective file statement_timeout = %v, want %v", got, row.wantStatement)
				}
				if afterResetLock != 5*time.Second {
					t.Errorf("lock_timeout after second Pin = %v, want ordinary 5s", afterResetLock)
				}
				if afterResetStatement != pgmigrate.MigrationStatementTimeout {
					t.Errorf("statement_timeout after second Pin = %v, want ordinary %v", afterResetStatement, pgmigrate.MigrationStatementTimeout)
				}
				if observation.Timeout.PID != observation.Transaction.PID {
					t.Errorf("timeout backend %d differs from transaction backend %d", observation.Timeout.PID, observation.Transaction.PID)
				}
				t.Logf("effective lock_timeout=%v statement_timeout=%v; after reset lock_timeout=%v statement_timeout=%v; backend %d",
					observation.Timeout.LockTimeout, observation.Timeout.StatementTimeout, afterResetLock, afterResetStatement, observation.Timeout.PID)
			})
		}
	})

	t.Run("foreign_key_catalog_before_and_after", func(t *testing.T) {
		for _, row := range []struct {
			name       string
			setup      string
			sql        string
			wantBefore int
			wantAfter  int
			wantPair   bool
		}{
			{
				name:      "added",
				setup:     "alter table first_table add primary key (id); alter table second_table add column first_id integer;",
				sql:       "alter table second_table add constraint fk_second_first foreign key (first_id) references first_table (id) not valid;",
				wantAfter: 1,
				wantPair:  true,
			},
			{
				name:       "dropped",
				setup:      "alter table first_table add primary key (id); alter table second_table add column first_id integer references first_table (id);",
				sql:        "alter table second_table drop constraint second_table_first_id_fkey;",
				wantBefore: 1,
				wantPair:   true,
			},
			{
				name:  "added_and_dropped",
				setup: "alter table first_table add primary key (id); alter table second_table add column first_id integer;",
				sql:   "alter table second_table add constraint fk_tmp foreign key (first_id) references first_table (id) not valid; alter table second_table drop constraint fk_tmp;",
			},
			{
				name:       "replaced_same_pair",
				setup:      "alter table first_table add primary key (id); alter table second_table add column first_id integer references first_table (id);",
				sql:        "alter table second_table drop constraint second_table_first_id_fkey; alter table second_table add constraint fk_replacement foreign key (first_id) references first_table (id) not valid;",
				wantBefore: 1,
				wantAfter:  1,
				wantPair:   true,
			},
			{
				name:  "unchanged",
				setup: "alter table first_table add primary key (id); alter table second_table add column first_id integer references first_table (id);",
				sql:   "lock table first_table, second_table in share row exclusive mode;",
			},
			{
				name:  "renamed_same_oid",
				setup: "alter table first_table add primary key (id); alter table second_table add column first_id integer references first_table (id);",
				sql:   "alter table second_table rename constraint second_table_first_id_fkey to second_table_first_fk;",
			},
			{
				name:  "validated_same_oid",
				setup: "alter table first_table add primary key (id); alter table second_table add column first_id integer; alter table second_table add constraint fk_unvalidated foreign key (first_id) references first_table (id) not valid;",
				sql:   "alter table second_table validate constraint fk_unvalidated;",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := newBoundaryFixture(t)
				f.exec(t, row.setup)
				first, second := f.saved(t, "first_table"), f.saved(t, "second_table")
				before, err := readForeignKeys(f.ctx, f.conn)
				if err != nil {
					t.Fatal(err)
				}
				observation := f.observe()
				f.migrate(t, row.sql)
				if err := observation.complete(boundaryMigration(row.sql)); err != nil {
					t.Fatal(err)
				}
				changes := changedForeignKeys(before, observation.Transaction.ForeignKeys)
				if changes == nil || len(changes.Before) != row.wantBefore || len(changes.After) != row.wantAfter {
					t.Fatalf("changed foreign keys = %+v, want before=%d after=%d", changes, row.wantBefore, row.wantAfter)
				}
				a, b, ok := changes.pair()
				wantA, wantB := min(first.OID, second.OID), max(first.OID, second.OID)
				if ok != row.wantPair || (ok && (a != wantA || b != wantB)) {
					t.Errorf("changed pair = (%d, %d, %t), want (%d, %d, %t)", a, b, ok, wantA, wantB, row.wantPair)
				}
			})
		}
	})

	t.Run("raw_existing_relation_oids", func(t *testing.T) {
		for _, row := range []struct {
			name string
			sql  string
			both bool
		}{
			{"one_table", "lock table first_table in share mode;", false},
			{"two_tables", "lock table first_table, second_table in share mode;", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := newBoundaryFixture(t)
				first, second := f.saved(t, "first_table"), f.saved(t, "second_table")
				observation := f.observe()
				f.migrate(t, row.sql)
				if err := observation.complete(boundaryMigration(row.sql)); err != nil {
					t.Fatal(err)
				}
				assertRelationLock(t, observation.Transaction.Locks, first.OID, "ShareLock", true)
				assertRelationLock(t, observation.Transaction.Locks, second.OID, "ShareLock", row.both)
				t.Logf("saved first=%+v second=%+v; raw granted locks=%+v", first, second, observation.Transaction.Locks)
			})
		}
	})

	t.Run("shared_catalog_relation", func(t *testing.T) {
		f := newBoundaryFixture(t)
		shared, local := f.saved(t, "pg_catalog.pg_tablespace"), f.saved(t, "first_table")
		observation := f.observe()
		const sql = `select from pg_catalog.pg_tablespace limit 0;
			lock table first_table in share mode;`
		f.migrate(t, sql)
		if err := observation.complete(boundaryMigration(sql)); err != nil {
			t.Fatal(err)
		}
		assertRelationLock(t, observation.Transaction.Locks, shared.OID, "AccessShareLock", true)
		assertRelationLock(t, observation.Transaction.Locks, local.OID, "ShareLock", true)
		t.Logf("shared=%+v local=%+v applying backend=%d; raw granted locks=%+v",
			shared, local, observation.Transaction.PID, observation.Transaction.Locks)
	})

	t.Run("dropped_relations_keep_saved_identity", func(t *testing.T) {
		f := newBoundaryFixture(t)
		first, second := f.saved(t, "first_table"), f.saved(t, "second_table")
		observation := f.observe()
		const sql = "drop table first_table, second_table;"
		f.migrate(t, sql)
		if err := observation.complete(boundaryMigration(sql)); err != nil {
			t.Fatal(err)
		}
		for _, saved := range []relationIdentity{first, second} {
			assertRelationLock(t, observation.Transaction.Locks, saved.OID, "AccessExclusiveLock", true)
			var exists bool
			if err := f.conn.QueryRow(f.ctx, "select exists (select from pg_class where oid = $1)", saved.OID).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists || saved.Schema != "public" || saved.Kind != "r" || saved.Owner == "" {
				t.Errorf("dropped relation exists=%t, saved identity=%+v", exists, saved)
			}
		}
		t.Logf("dropped identities first=%+v second=%+v; raw granted locks=%+v", first, second, observation.Transaction.Locks)
	})

	t.Run("rename_and_same_name_replacement", func(t *testing.T) {
		f := newBoundaryFixture(t)
		before := f.saved(t, "first_table")
		observation := f.observe()
		const sql = `alter table first_table rename to old_first;
			create table first_table (id integer);
			lock table first_table in access exclusive mode;`
		f.migrate(t, sql)
		if err := observation.complete(boundaryMigration(sql)); err != nil {
			t.Fatal(err)
		}
		renamed, replacement := f.saved(t, "old_first"), f.saved(t, "first_table")
		if renamed.OID != before.OID || replacement.OID == before.OID || before.Name != "first_table" {
			t.Fatalf("saved=%+v renamed=%+v replacement=%+v", before, renamed, replacement)
		}
		assertRelationLock(t, observation.Transaction.Locks, before.OID, "AccessExclusiveLock", true)
		assertRelationLock(t, observation.Transaction.Locks, replacement.OID, "AccessExclusiveLock", true)
		t.Logf("saved=%+v renamed=%+v new same-name=%+v", before, renamed, replacement)
	})

	t.Run("record_trigger_deferred_effects", func(t *testing.T) {
		f := newBoundaryFixture(t)
		first, second := f.saved(t, "first_table"), f.saved(t, "second_table")
		f.exec(t, `create function lock_second_after_record() returns trigger language plpgsql as $$
			begin
				lock table second_table in access exclusive mode;
				return new;
			end $$;
			create constraint trigger lock_second_after_record after insert on schema_migrations
			deferrable initially deferred for each row execute function lock_second_after_record();`)
		var observation migrationObservation
		var beforeRecord, beforeDrain []relationLock
		f.store.SetMigrationStatementObserverForTest(func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
			var err error
			observation.Timeout, err = readMigrationTimeout(ctx, tx, m)
			if err != nil {
				return err
			}
			beforeRecord, err = grantedRelationLocks(ctx, tx, tx.Conn().PgConn().PID())
			return err
		})
		f.store.SetMigrationRecordObserverForTest(func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
			if err := versionPresent(ctx, tx, m, true); err != nil {
				return err
			}
			var err error
			beforeDrain, err = grantedRelationLocks(ctx, tx, tx.Conn().PgConn().PID())
			if err != nil {
				return err
			}
			observation.Transaction, err = captureMigrationTransaction(ctx, tx, m)
			return err
		})
		const sql = "lock table first_table in share mode;"
		f.migrate(t, sql)
		if err := observation.complete(boundaryMigration(sql)); err != nil {
			t.Fatal(err)
		}
		assertRelationLock(t, beforeRecord, second.OID, "AccessExclusiveLock", false)
		assertRelationLock(t, beforeDrain, second.OID, "AccessExclusiveLock", false)
		assertRelationLock(t, observation.Transaction.Locks, first.OID, "ShareLock", true)
		assertRelationLock(t, observation.Transaction.Locks, second.OID, "AccessExclusiveLock", true)
		t.Logf("before Record=%+v; after Record before drain=%+v; final=%+v", beforeRecord, beforeDrain, observation.Transaction.Locks)
	})

	t.Run("missing_capture_is_not_empty", func(t *testing.T) {
		for _, missing := range []string{"none", "timeout", "transaction", "foreign_keys"} {
			t.Run(missing, func(t *testing.T) {
				f := newBoundaryFixture(t)
				first, second := f.saved(t, "first_table"), f.saved(t, "second_table")
				observation := f.observe()
				if missing == "timeout" {
					f.store.SetMigrationStatementObserverForTest(nil)
				}
				if missing == "transaction" {
					f.store.SetMigrationRecordObserverForTest(func(context.Context, pgx.Tx, pgmigrate.Migration) error { return nil })
				}
				if missing == "foreign_keys" {
					f.store.SetMigrationRecordObserverForTest(func(ctx context.Context, tx pgx.Tx, migration pgmigrate.Migration) error {
						txFact, err := captureMigrationTransaction(ctx, tx, migration)
						if err != nil {
							return err
						}
						txFact.ForeignKeys = nil
						observation.Transaction = txFact
						return nil
					})
				}
				const sql = "select 1;"
				f.migrate(t, sql)
				err := observation.complete(boundaryMigration(sql))
				if missing != "none" {
					if err == nil || !strings.Contains(err.Error(), "incomplete") || !strings.Contains(err.Error(), boundaryTargetName) {
						t.Fatalf("missing %s capture = %v, want incomplete migration evidence", missing, err)
					}
					t.Log(err)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, lock := range observation.Transaction.Locks {
					if lock.OID == first.OID || lock.OID == second.OID {
						t.Errorf("empty migration acquired existing table lock %+v", lock)
					}
				}
			})
		}
	})

	t.Run("callback_errors_roll_back_sql_and_version", func(t *testing.T) {
		for _, phase := range []string{"statement", "record"} {
			t.Run(phase, func(t *testing.T) {
				f := newBoundaryFixture(t)
				injected := errors.New("injected observation failure")
				called := false
				callback := func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
					called = true
					if err := versionPresent(ctx, tx, m, phase == "record"); err != nil {
						return err
					}
					return injected
				}
				if phase == "statement" {
					f.store.SetMigrationStatementObserverForTest(callback)
				} else {
					f.store.SetMigrationRecordObserverForTest(callback)
				}
				const sql = "alter table first_table add column applied integer;"
				err := f.store.MigrateSet(f.ctx, boundarySet(sql))
				if !called || !errors.Is(err, injected) {
					t.Fatalf("callback called=%t, migration error=%v, want injected failure", called, err)
				}
				if err := versionPresent(f.ctx, f.conn, boundaryMigration(sql), false); err != nil {
					t.Fatal(err)
				}
				var applied bool
				if err := f.conn.QueryRow(f.ctx, `select exists (select from pg_attribute
					where attrelid = 'first_table'::regclass and attname = 'applied' and not attisdropped)`).Scan(&applied); err != nil {
					t.Fatal(err)
				}
				if applied {
					t.Fatal("SQL committed despite the observation error")
				}
				f.store.SetMigrationStatementObserverForTest(nil)
				f.store.SetMigrationRecordObserverForTest(nil)
				f.migrate(t, sql)
				if err := versionPresent(f.ctx, f.conn, boundaryMigration(sql), true); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("concurrent_operations_precede_version_record", func(t *testing.T) {
		for _, operation := range []string{"create", "drop"} {
			t.Run(operation, func(t *testing.T) {
				f := newBoundaryFixture(t)
				table := f.saved(t, "first_table")
				var oldIndex relationIdentity
				if operation == "drop" {
					f.exec(t, "create index boundary_index on first_table (id)")
					oldIndex = f.saved(t, "boundary_index")
				}
				f.exec(t, `create table operation_locks (pid integer, xid text, relation oid, mode text);
					create table version_record (xid text);
					create function capture_index_operation() returns event_trigger language plpgsql as $$
					begin
						insert into operation_locks
						select pg_backend_pid(), pg_current_xact_id()::text, relation, mode from pg_locks
						where pid = pg_backend_pid() and locktype = 'relation' and granted
						and database = (select oid from pg_database where datname = current_database());
					end $$;
					create event trigger capture_index_operation on ddl_command_end
					when tag in ('CREATE INDEX', 'DROP INDEX') execute function capture_index_operation();
					create function capture_version_record() returns trigger language plpgsql as $$
					begin
						insert into version_record values (pg_current_xact_id()::text);
						return new;
					end $$;
					create trigger capture_version_record after insert on schema_migrations
					for each row execute function capture_version_record();`)
				sql := "-- pgmigrate:non-transactional\ncreate index concurrently if not exists boundary_index on first_table (id);"
				if operation == "drop" {
					sql = "-- pgmigrate:non-transactional\ndrop index concurrently if exists boundary_index;"
				}
				migration := boundaryMigration(sql)
				var afterPID uint32
				var operationXID string
				var indexOID uint32
				var locks []relationLock
				transactionCallbacks := 0
				f.store.SetMigrationStatementObserverForTest(func(context.Context, pgx.Tx, pgmigrate.Migration) error {
					transactionCallbacks++
					return nil
				})
				f.store.SetMigrationRecordObserverForTest(func(context.Context, pgx.Tx, pgmigrate.Migration) error {
					transactionCallbacks++
					return nil
				})
				f.store.SetAfterNonTransactionalStatementForTest(func(ctx context.Context, conn *pgx.Conn) error {
					if conn.PgConn().TxStatus() != 'I' {
						return fmt.Errorf("concurrent %s returned inside transaction %q", operation, conn.PgConn().TxStatus())
					}
					if err := versionPresent(ctx, conn, migration, false); err != nil {
						return err
					}
					afterPID = conn.PgConn().PID()
					var eventPID uint32
					if err := conn.QueryRow(ctx, "select distinct pid, xid from operation_locks").Scan(&eventPID, &operationXID); err != nil {
						return fmt.Errorf("read concurrent operation witness: %w", err)
					}
					if eventPID != afterPID {
						return fmt.Errorf("operation backend %d differs from applying backend %d", eventPID, afterPID)
					}
					rows, err := conn.Query(ctx, "select relation, mode from operation_locks order by relation, mode")
					if err != nil {
						return err
					}
					locks, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationLock, error) {
						var lock relationLock
						err := row.Scan(&lock.OID, &lock.Mode)
						return lock, err
					})
					if err != nil {
						return err
					}
					var indexPresent, valid bool
					if err := conn.QueryRow(ctx, `select exists (select from pg_class where oid = to_regclass('boundary_index')),
						coalesce((select indisvalid from pg_index where indexrelid = to_regclass('boundary_index')), false),
						coalesce(to_regclass('boundary_index')::oid, 0::oid)`).Scan(&indexPresent, &valid, &indexOID); err != nil {
						return err
					}
					if indexPresent != (operation == "create") || valid != (operation == "create") {
						return fmt.Errorf("after concurrent %s index present=%t valid=%t", operation, indexPresent, valid)
					}
					return nil
				})
				var activeLocks []relationLock
				var applyingPID uint32
				if operation == "create" {
					holder, err := pgx.ConnectConfig(f.ctx, f.conn.Config().Copy())
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						if err := holder.Close(cleanup); err != nil {
							t.Errorf("close concurrent build holder: %v", err)
						}
					})
					tx, err := holder.Begin(f.ctx)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						_ = tx.Rollback(cleanup)
					})
					if _, err := tx.Exec(f.ctx, "lock table first_table in row exclusive mode"); err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithCancel(f.ctx)
					done, finished := make(chan error, 1), make(chan struct{})
					go func() {
						defer close(finished)
						done <- f.store.MigrateSet(ctx, boundarySet(sql))
					}()
					t.Cleanup(func() {
						cancel()
						testwait.Returns(t, "the concurrent build to end", func() { <-finished })
					})
					applyingPID = testwait.UntilBeforeAnswer(t, "this runner to wait on the holder's virtual transaction", "concurrent CREATE", done, func() (uint32, bool) {
						var pid uint32
						err := f.conn.QueryRow(f.ctx, `select coalesce((select a.pid from pg_catalog.pg_locks a
							where a.locktype = 'advisory' and a.granted
							and a.database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())
							and a.classid = ($1::bigint >> 32)::oid and a.objid = ($1::bigint & 4294967295)::oid and a.objsubid = 1
							and $2::integer = any(pg_catalog.pg_blocking_pids(a.pid))
							and exists (select from pg_catalog.pg_locks w join pg_catalog.pg_locks h
								on h.virtualxid = w.virtualxid and h.locktype = 'virtualxid' and h.granted
								where w.pid = a.pid and w.locktype = 'virtualxid' and not w.granted and h.pid = $2)), 0)`,
							store.MigrationLockKeyForTest, holder.PgConn().PID()).Scan(&pid)
						if err != nil {
							t.Fatal(err)
						}
						return pid, pid != 0
					})
					activeLocks, err = grantedRelationLocks(f.ctx, f.conn, applyingPID)
					if err != nil {
						t.Fatal(err)
					}
					if err := tx.Rollback(f.ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the concurrent CREATE to finish after the holder released", done); err != nil {
						t.Fatal(err)
					}
				} else {
					f.migrate(t, sql)
				}
				if afterPID == 0 || transactionCallbacks != 0 {
					t.Fatalf("after-operation backend=%d; transactional callbacks=%d", afterPID, transactionCallbacks)
				}
				if err := versionPresent(f.ctx, f.conn, migration, true); err != nil {
					t.Fatal(err)
				}
				var recordXID string
				if err := f.conn.QueryRow(f.ctx, "select xid from version_record").Scan(&recordXID); err != nil {
					t.Fatal(err)
				}
				if recordXID == operationXID {
					t.Errorf("concurrent operation and version record share transaction %s", recordXID)
				}
				if operation == "create" {
					if applyingPID != afterPID {
						t.Errorf("live CREATE backend=%d, after-operation backend=%d", applyingPID, afterPID)
					}
					assertRelationLock(t, activeLocks, table.OID, "ShareUpdateExclusiveLock", true)
					assertRelationLock(t, activeLocks, table.OID, "AccessExclusiveLock", false)
				} else {
					assertRelationLock(t, locks, table.OID, "ShareUpdateExclusiveLock", true)
				}
				assertRelationLock(t, locks, table.OID, "AccessExclusiveLock", false)
				if operation == "drop" {
					if oldIndex.Kind != "i" || oldIndex.OID == table.OID || oldIndex.TableOID != table.OID {
						t.Fatalf("index identity=%+v table identity=%+v", oldIndex, table)
					}
					assertRelationLock(t, locks, oldIndex.OID, "AccessExclusiveLock", true)
				} else if indexOID == 0 || indexOID == table.OID {
					t.Errorf("new index OID=%d table OID=%d", indexOID, table.OID)
				}
				t.Logf("concurrent %s backend=%d operation transaction=%s later version transaction=%s; saved table=%+v index=%+v new index OID=%d; active CREATE locks=%+v; end-event locks=%+v", operation, afterPID, operationXID, recordXID, table, oldIndex, indexOID, activeLocks, locks)
			})
		}
	})
}

type boundaryFixture struct {
	ctx   context.Context
	store *store.Store
	conn  *pgx.Conn
}

func newBoundaryFixture(t *testing.T) *boundaryFixture {
	t.Helper()
	adminURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if adminURL == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is required for the PostgreSQL18 observation family")
	}
	ctx := testwait.Context(t)
	url := testdb.DatabaseOn(t, adminURL, "", "migration_boundary_")
	db, err := store.Open(ctx, url, store.WithPoolBudget(store.MinBudget()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the boundary store's connections to close", db.Pool.Close) })
	db.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	config, err := store.ConnConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(cleanup); err != nil {
			t.Errorf("close boundary observer: %v", err)
		}
	})
	var major int
	if err := conn.QueryRow(ctx, "select current_setting('server_version_num')::integer / 10000").Scan(&major); err != nil {
		t.Fatal(err)
	}
	if major != 18 {
		t.Fatalf("PostgreSQL major=%d, want 18", major)
	}
	if err := db.MigrateSet(ctx, fstest.MapFS{"migrations/" + boundaryPrefixName: &fstest.MapFile{Data: []byte(boundaryPrefixSQL)}}); err != nil {
		t.Fatal(err)
	}
	return &boundaryFixture{ctx: ctx, store: db, conn: conn}
}

func boundarySet(sql string) fstest.MapFS {
	return fstest.MapFS{
		"migrations/" + boundaryPrefixName: &fstest.MapFile{Data: []byte(boundaryPrefixSQL)},
		"migrations/" + boundaryTargetName: &fstest.MapFile{Data: []byte(sql)},
	}
}

func boundaryMigration(sql string) pgmigrate.Migration {
	return pgmigrate.Migration{Version: boundaryTargetVersion, Name: boundaryTargetName, SQL: sql, Checksum: pgmigrate.Checksum([]byte(sql))}
}

func (f *boundaryFixture) migrate(t *testing.T, sql string) {
	t.Helper()
	if err := f.store.MigrateSet(f.ctx, boundarySet(sql)); err != nil {
		t.Fatal(err)
	}
}

func (f *boundaryFixture) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.conn.Exec(f.ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func (f *boundaryFixture) saved(t *testing.T, name string) relationIdentity {
	t.Helper()
	identity, err := readRelationIdentity(f.ctx, f.conn, name)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func (f *boundaryFixture) observe() *migrationObservation {
	observation := new(migrationObservation)
	f.store.SetMigrationStatementObserverForTest(func(ctx context.Context, tx pgx.Tx, migration pgmigrate.Migration) error {
		var err error
		observation.Timeout, err = readMigrationTimeout(ctx, tx, migration)
		return err
	})
	f.store.SetMigrationRecordObserverForTest(func(ctx context.Context, tx pgx.Tx, migration pgmigrate.Migration) error {
		var err error
		observation.Transaction, err = captureMigrationTransaction(ctx, tx, migration)
		return err
	})
	return observation
}

func versionPresent(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, want bool) error {
	var name, checksum, applied string
	err := q.QueryRow(ctx, "select name, checksum, applied_checksum from schema_migrations where version = $1", migration.Version).Scan(&name, &checksum, &applied)
	if !want && errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read migration %s version identity (want present=%t): %w", migration.Name, want, err)
	}
	if !want || name != migration.Name || checksum != migration.Checksum || applied != migration.Checksum {
		return fmt.Errorf("migration version=%d name=%s checksum=%s applied=%s, want present=%t identity=%+v", migration.Version, name, checksum, applied, want, migration.Identity())
	}
	return nil
}

func assertRelationLock(t *testing.T, locks []relationLock, oid uint32, mode string, want bool) {
	t.Helper()
	got := slices.Contains(locks, relationLock{OID: oid, Mode: mode})
	if got != want {
		t.Errorf("raw granted %s on relation OID %d = %t, want %t; locks=%+v", mode, oid, got, want, locks)
	}
}
