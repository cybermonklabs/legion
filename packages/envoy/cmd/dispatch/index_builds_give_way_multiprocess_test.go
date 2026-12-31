//go:build multiprocess

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// c-index-give-way part (1). At bound 1, with the small-build budget shortened to B
// (partialBuildGiveWayBudget) by its setting, a job process builds ib_slow_p, a partial index of ib_slow
// whose predicate sleeps for each row while its build scans the table (ib_scan_sleep), until the
// moment one row of ib_scan_until holds, 'infinity' at first. The predicate reads that row through
// ib_scan_end, a volatile function, since a volatile function takes a fresh snapshot for each query
// while an immutable one reads with the build's own, which the test's later update does not reach.
// Once the scan runs, the test sets that moment to 3.5B past now and starts migrate, so the scan's
// end is the test's and depends neither on when the scan began nor on the per-row sleep's pace
// under load. migrate applies a marked partial build of ib_small, which holds no row and counts as
// small: that build waits in its last phase for the job's scan, which is no relation lock of its
// table, so the step cancels its own build at the budget's end and records it owed rather than
// cancel the job's. migrate exits 0 B to 2B after its start with ib_small_p's version recorded and
// its index not valid, while the job's backend still builds ib_slow_p, alone. The test then
// replaces the job process, which lacks ib_small_p's migration, by one that has it: that one waits
// for the job's key, which the build's backend holds past its process, and once the scan has run
// past 3B after migrate's start and the build has ended, builds ib_small_p; both indexes read valid.
//
//nolint:paralleltest // bounded by wall time, migrate's exit B to 2B after its start.
func TestIndexBuildASmallBuildBehindTheJobsPartialBuildIsRecordedOwed(t *testing.T) {
	t.Logf("B, which %s sets, is %s", smallIndexBuildBudgetSetting, partialBuildGiveWayBudget)
	rig := newIndexBuildRig(t)
	tables := `create table ib_scan_until (until timestamptz not null);
insert into ib_scan_until values ('infinity');
create function ib_scan_end() returns timestamptz language plpgsql volatile as $$
begin
	return (select until from public.ib_scan_until);
end $$;
create function ib_scan_sleep(i integer) returns boolean language plpgsql immutable as $$
begin
	if clock_timestamp() < public.ib_scan_end() and exists (select from pg_stat_progress_create_index where pid = pg_backend_pid() and phase = 'building index: scanning table') then
		perform pg_sleep(0.004);
	end if;
	return true;
end $$;
create table ib_slow (id integer);
insert into ib_slow select generate_series(1, 30000);
create table ib_small (a integer, b integer);
`
	slow := "-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_slow_p on ib_slow (id) where ib_scan_sleep(id);\n"
	first := rig.env(indexBuildMigrations(t, tables, slow), 1)
	first["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	rig.mustMigrate(t, first)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	p := startDispatchProcessWith(t, rig.url, jobProcessEnv(first))
	p.waitHealthy(t)
	pid := waitForBuild(t, rig.database, "ib_slow_p")
	requireBuiltByTheJob(t, rig.database, pid)
	testwait.Until(t, "the job's build of ib_slow_p to scan ib_slow", func() (string, bool) {
		phase := buildPhase(t, rig.database, pid)
		return phase, phase == "building index: scanning table"
	})
	second := withSmallIndexBuildBudget(rig.env(indexBuildMigrations(t, tables, slow,
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_small_p on ib_small (a) where b > 0;\n"), 1), partialBuildGiveWayBudget)
	second["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	scanFor := 3*partialBuildGiveWayBudget + partialBuildGiveWayBudget/2
	migrateSQL(t, rig.database, `update ib_scan_until set until = clock_timestamp() + make_interval(secs => $1)`, scanFor.Seconds())
	migrating := time.Now()
	code, output, took := rig.migrate(t, second)
	requireMigrateRan(t, code, output, took, partialBuildGiveWayBudget, 2*partialBuildGiveWayBudget)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(3))
	requireNotValid(t, rig.database, "ib_small_p", "once migrate has exited")
	requireBuilds(t, rig.database, "ib_slow_p", pid, "once migrate has exited")
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	replaced := startDispatchProcessWith(t, rig.url, jobProcessEnv(second))
	replaced.waitHealthy(t)
	replaced.awaitLoggedLine(t, logLine(owedIndexBuildWaitsLine).holding("why", "another session holds the owed index build's advisory lock"))
	testwait.Until(t, "the job's build of ib_slow_p to end its scan", func() (string, bool) {
		phase := buildPhase(t, rig.database, pid)
		return phase, phase != "building index: scanning table"
	})
	scanned := time.Since(migrating)
	t.Logf("the job's scan of ib_slow ended %s after migrate's start", scanned.Round(time.Millisecond))
	if scanned <= 3*partialBuildGiveWayBudget {
		t.Errorf("the scan of ib_slow ended %s after migrate's start; want more than %s, 3B", scanned.Round(time.Millisecond), 3*partialBuildGiveWayBudget)
	}
	awaitValidIndex(t, rig.database, "ib_slow_p")
	replaced.awaitLoggedLine(t, logLine(owedIndexBuildingLine, "index", "public.ib_small_p"))
	awaitValidIndex(t, rig.database, "ib_small_p")
}

// c-index-give-way part (2). At bound 1, with ib_things_kind owed and an INVALID index of its name
// on ib_things (leaveAnInvalidIndex), a session of the test's own opens a transaction, sets a
// savepoint and reads ib_things (holdGivenBackLock). A job process's drop of the leftover waits on
// that transaction's virtualxid, holding ib_things in share update exclusive mode on the job's
// session (store.IndexBuildApplication), both read in pg_locks. The transaction then gives its lock
// back with rollback to savepoint and stays open, so the drop alone holds a lock on ib_things, and
// migrate applies a transactional migration that adds a nullable column to ib_things: it exits 0
// within the runner's lock retry budget (pgmigrate.LockTimeoutRetryBudget) with the migration
// recorded while the transaction is still open, since its watch cancels the job's drop. Once the
// transaction ends, the job drops the leftover at a later round and builds the index, valid.
func TestIndexBuildTheJobsDropGivesWayToAMigrationOfItsTable(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	rig.mustMigrate(t, env)
	leftover := leaveAnInvalidIndex(t, rig.database, "ib_things_kind", "create index concurrently ib_things_kind on ib_things (kind)")
	holder, givesBack, release := holdGivenBackLock(t, rig.database, "ib_things")
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	drop := testwait.Until(t, "the job's drop of ib_things_kind to wait on the holder's virtualxid, holding ib_things", func() (int32, bool) {
		var pid int32
		err := rig.database.Pool.QueryRow(testwait.Context(t), `select w.pid from pg_locks w
			where w.locktype = 'virtualxid' and not w.granted
			  and w.virtualxid = (select h.virtualxid from pg_locks h where h.pid = $1 and h.locktype = 'virtualxid' and h.granted)
			  and exists (select from pg_locks s where s.pid = w.pid and s.locktype = 'relation' and s.granted
				and s.relation = 'public.ib_things'::regclass and s.mode = 'ShareUpdateExclusiveLock')`, holder).Scan(&pid)
		return pid, err == nil
	})
	t.Logf("the job's drop, pid %d, waits on the virtualxid of the holder, pid %d, holding ib_things", drop, holder)
	requireBuiltByTheJob(t, rig.database, drop)
	givesBack()
	if holders := migrateRead[[]int32](t, rig.database, `select coalesce(array_agg(distinct pid order by pid), '{}') from pg_locks
		where locktype = 'relation' and granted and relation = 'public.ib_things'::regclass`); len(holders) != 1 || holders[0] != drop {
		t.Fatalf("once the holder gave its lock back, the sessions %v hold a lock on ib_things; want the job's drop, pid %d, alone", holders, drop)
	}
	code, output, took := rig.migrate(t, rig.env(indexBuildMigrations(t, thingsTable, thingsKind, "alter table ib_things add column note2 text;"), 1))
	requireMigrateRan(t, code, output, took, 0, pgmigrate.LockTimeoutRetryBudget)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(3))
	if state := migrateRead[string](t, rig.database, `select coalesce((select state from pg_stat_activity where pid = $1), '')`, holder); state != "idle in transaction" {
		t.Errorf("once migrate has exited the holder is %q; want its transaction still open, idle in transaction", state)
	}
	release()
	if oid := awaitValidIndex(t, rig.database, "ib_things_kind"); oid == leftover {
		t.Errorf("ib_things_kind turned valid under the leftover's oid %d; want the leftover dropped and the index built again", leftover)
	}
	process.awaitLoggedLine(t, logLine("dispatch: dropped the INVALID index of an owed build", "index", "public.ib_things_kind"))
}
