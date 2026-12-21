package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// migrationid closes Cipher's numbered series at 0063, a transactional file, so the concurrent files
// an earlier release's serving boot builds are the two sign-in indexes for good.
func TestTheClosedNumberedSetIsTheTwoSignInIndexes(t *testing.T) {
	shared, err := closedConcurrentVersions()
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(shared)); !slices.Equal(got, []int{61, 62}) {
		t.Fatalf("closed numbered concurrent versions = %v, want [61 62]", got)
	}
}

var closedSetFixture = fstest.MapFS{
	"migrations/0001_source.up.sql": {Data: []byte("create table closed_items(id integer)")},
	"migrations/0061_index.up.sql":  {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists closed_items_id on closed_items (id)")},
}

// awaitIdleMixedMigrationTry waits until a backend other than conn's has refused
// advisory.MixedMigration() at least twice, idle between tries: no transaction, snapshot or lock
// wait. It returns that backend.
func awaitIdleMixedMigrationTry(t *testing.T, ctx context.Context, conn *pgx.Conn) int32 {
	t.Helper()
	tries := map[int32]time.Time{}
	return testwait.Until(t, "a runner to retry the mixed migration key while idle", func() (int32, bool) {
		var pid int32
		var started time.Time
		err := conn.QueryRow(ctx, `select coalesce((select a.pid from pg_stat_activity a
			where a.datname=current_database() and a.pid<>pg_backend_pid() and a.state='idle'
			and a.query='select pg_try_advisory_lock(8330002)' and a.xact_start is null
			and a.backend_xid is null and a.backend_xmin is null
			and not exists(select from pg_locks l where l.pid=a.pid and not l.granted) limit 1), 0),
			coalesce((select max(a.query_start) from pg_stat_activity a where a.datname=current_database()
			and a.state='idle' and a.query='select pg_try_advisory_lock(8330002)'), 'epoch')`).Scan(&pid, &started)
		if err != nil {
			t.Fatal(err)
		}
		if pid == 0 {
			return 0, false
		}
		first, seen := tries[pid]
		if !seen {
			tries[pid] = started
		}
		return pid, seen && started.After(first)
	})
}

// The explicit runner builds a pending file of the closed numbered set only while it holds
// 8330002, the key an earlier release's boot builds the same file under.
func TestMigrateAllBuildsAClosedNumberedFileOnlyUnderMixedMigration(t *testing.T) {
	ctx := testwait.Context(t)
	s := emptySchemaStore(t)
	holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	release, err := advisory.Hold(ctx, holder, advisory.MixedMigration())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.migrateAll(ctx, closedSetFixture) }()
	awaitIdleMixedMigrationTry(t, ctx, holder)
	var built, recorded bool
	if err := holder.QueryRow(ctx, `select to_regclass('closed_items_id') is not null,
		exists(select from broker_schema_migrations where version=61)`).Scan(&built, &recorded); err != nil || built || recorded {
		t.Fatalf("while the key was held: index built=%t version recorded=%t err=%v", built, recorded, err)
	}
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the explicit runner to build the closed numbered file", done); err != nil {
		t.Fatal(err)
	}
	var valid bool
	if err := holder.QueryRow(ctx, `select (select indisvalid from pg_index where indexrelid='closed_items_id'::regclass),
		exists(select from broker_schema_migrations where version=61)`).Scan(&valid, &recorded); err != nil || !valid || !recorded {
		t.Fatalf("after release: index valid=%t version recorded=%t err=%v", valid, recorded, err)
	}
}

// An earlier release's boot can build and record a closed numbered file between the explicit
// runner's prefix and its turn on 8330002. The runner rechecks the version table under the key and
// sends no build of its own.
func TestMigrateAllRechecksTheClosedNumberedFileUnderMixedMigration(t *testing.T) {
	ctx := testwait.Context(t)
	original := emptySchemaStore(t)
	log := &statementLog{}
	s, err := Open(ctx, original.Pool.Config().ConnString(), func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = log })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	release, err := advisory.Hold(ctx, holder, advisory.MixedMigration())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.migrateAll(ctx, closedSetFixture) }()
	boot := uint32(awaitIdleMixedMigrationTry(t, ctx, holder))
	migrations, err := pgmigrate.LoadBuilt(closedSetFixture, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	index := migrations[len(migrations)-1]
	if _, err := holder.Exec(ctx, index.SQL); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, holder, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, s.locking, tx); err != nil {
			return err
		}
		return pgmigrate.Record(ctx, tx, versionTable, index)
	}); err != nil {
		t.Fatal(err)
	}
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the explicit runner to finish after the earlier boot recorded the file", done); err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	sent := slices.Clone(log.sent)
	log.mu.Unlock()
	if slices.ContainsFunc(sent, func(s sentStatement) bool {
		return s.pid == boot && strings.Contains(s.sql, "create index concurrently")
	}) {
		t.Fatal("the explicit runner built a closed numbered file another runner had already recorded")
	}
	var records int
	if err := holder.QueryRow(ctx, "select count(*) from broker_schema_migrations where version=61").Scan(&records); err != nil || records != 1 {
		t.Fatalf("version 61 records = %d, %v; want 1", records, err)
	}
}

// An earlier release's boot builds only the closed numbered set's concurrent files (0061, 0062),
// but takes 8330002 whenever its set holds one. The explicit runner therefore holds that key only
// through such a file's check, build and record, and releases it before an unrelated build begins.
func TestMigrateAllReleasesMixedMigrationBeforeUnrelatedBuild(t *testing.T) {
	ctx := testwait.Context(t)
	s := emptySchemaStore(t, "pool_max_conns=6")
	set := fstest.MapFS{
		"migrations/0001_source.up.sql": {Data: []byte(`create table compatibility_items(id integer); insert into compatibility_items values (1);
			create function compatibility_gate(value integer, gate bigint) returns integer language plpgsql immutable as $$
			begin perform pg_advisory_xact_lock_shared(gate); return value; end $$`)},
		"migrations/0061_shared.up.sql":              {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists compatibility_shared on compatibility_items (compatibility_gate(id, 712300061))")},
		"migrations/20261213000000_unrelated.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists compatibility_unrelated on compatibility_items (compatibility_gate(id, 712300062))")},
	}
	holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	if _, err := holder.Exec(ctx, "select pg_advisory_lock(712300061), pg_advisory_lock(712300062)"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.migrateAll(ctx, set) }()
	builder := func(gate int64) int32 {
		t.Helper()
		return testwait.Until(t, "the concurrent build to reach its expression gate", func() (int32, bool) {
			var pid int32
			err := s.Pool.QueryRow(ctx, `select coalesce((select pid from pg_locks where locktype='advisory'
				and database=(select oid from pg_database where datname=current_database()) and classid=0 and objid=$1 and objsubid=1 and not granted),0)`, gate).Scan(&pid)
			if err != nil {
				t.Fatal(err)
			}
			return pid, pid != 0
		})
	}
	assertFence := func(pid int32, want bool) {
		t.Helper()
		var mixed, boot bool
		err := s.Pool.QueryRow(ctx, `select
			exists(select from pg_locks where pid=$1 and locktype='advisory' and classid=0 and objid=8330002 and objsubid=1 and granted),
			exists(select from pg_locks where pid=$1 and locktype='advisory' and classid=0 and objid=8330001 and objsubid=1 and granted)`, pid).Scan(&mixed, &boot)
		if err != nil || mixed != want || boot {
			t.Fatalf("builder %d: mixed fence=%t want=%t boot fence=%t err=%v", pid, mixed, want, boot, err)
		}
	}
	pid := builder(712300061)
	assertFence(pid, true)
	if _, err := holder.Exec(ctx, "select pg_advisory_unlock(712300061)"); err != nil {
		t.Fatal(err)
	}
	if next := builder(712300062); next != pid {
		t.Fatalf("unrelated build backend=%d, shared build backend=%d", next, pid)
	}
	assertFence(pid, false)
	var available, recorded bool
	if err := holder.QueryRow(ctx, `select pg_try_advisory_lock(8330002),
		exists(select from broker_schema_migrations where version=61)`).Scan(&available, &recorded); err != nil || !available || !recorded {
		t.Fatalf("during unrelated build: compatibility fence available=%t shared version recorded=%t err=%v", available, recorded, err)
	}
	if _, err := holder.Exec(ctx, "select pg_advisory_unlock(8330002), pg_advisory_unlock(712300062)"); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "both concurrent builds to complete", done); err != nil {
		t.Fatal(err)
	}
}

// The parse of the set before a pending build is Go's work alone, which a loaded process can
// stretch past idle_in_transaction_session_timeout. It runs with no transaction open, so the server
// ends no session while it runs, and the set is parsed once.
func TestTheSetIsParsedWithNoTransactionOpen(t *testing.T) {
	ctx := testwait.Context(t)
	s := emptySchemaStore(t, "idle_in_transaction_session_timeout=500ms")
	migrations, err := pgmigrate.LoadBuilt(closedSetFixture, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	parses := 0
	check := &pendingCheck{builds: func(pgmigrate.Migration) bool { return true }, load: func() error {
		parses++
		time.Sleep(1500 * time.Millisecond)
		return nil
	}}
	pending, err := s.migrateTransactionalOn(ctx, s.locking.ForRun(), conn.Conn(), migrations, check, nil)
	if err != nil || pending == nil || pending.Version != 61 || parses != 1 {
		t.Fatalf("migrateTransactionalOn = %v, %v after %d parses; want 0061 pending after one parse", pending, err, parses)
	}
}
