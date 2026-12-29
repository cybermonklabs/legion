//go:build multiprocess

package main

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // bounded by wall time, migrate's exit within 8 s of its start.
func TestIndexOtherTasksGiveWayToMigrateAndFinishOnALaterPass(t *testing.T) {
	for _, task := range []string{"search", "meaning-vector", "retirement"} {
		t.Run(task, func(t *testing.T) {
			rig := newIndexBuildRig(t)
			env := rig.env("", 0)
			delete(env, "DISPATCH_TEST_MIGRATIONS")
			env["DISPATCH_ROLES"] = "worker"
			env["DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"] = "1"
			env["DISPATCH_TEST_SEARCH_INDEX_RETRY"] = "200ms"
			table, index := "search_items", "search_items_kind_written_at"
			if task == "meaning-vector" {
				index = prepareOtherTaskVector(t, rig.database)
				table = "meaning_vectors"
			}
			var release func()
			var givesBack func()
			if task == "retirement" {
				table, index = "user_threads", "user_threads_unread"
				migrateSQL(t, rig.database, "create index user_threads_unread on user_threads (login, replied_at desc, thread_id desc) where unread")
				_, givesBack, release = holdGivenBackLock(t, rig.database, table)
			} else {
				if task == "search" {
					migrateSQL(t, rig.database, "drop index "+index)
				}
				release = holdOlderSnapshot(t, rig.database)
			}
			process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
			process.waitHealthy(t)
			var pid int32
			if task == "retirement" {
				pid = testwait.Until(t, "the retirement drop waiting on its reader", func() (int32, bool) {
					var pid int32
					err := rig.database.Pool.QueryRow(testwait.Context(t), `select w.pid from pg_locks w join pg_stat_activity a on a.pid = w.pid
						where w.locktype = 'virtualxid' and not w.granted and a.datname = current_database()
						and a.query like 'drop index concurrently%' and exists (select from pg_locks h where h.pid = w.pid
						and h.relation = 'public.user_threads'::regclass and h.granted and h.mode = 'ShareUpdateExclusiveLock')`).Scan(&pid)
					return pid, err == nil
				})
				givesBack()
			} else {
				pid = waitForBuild(t, rig.database, index)
				testwait.Until(t, "the task's old-snapshot wait", func() (string, bool) {
					phase := buildPhase(t, rig.database, pid)
					return phase, phase == "waiting for old snapshots"
				})
			}
			requireBuiltByTheJob(t, rig.database, pid)
			migration := rig.env(indexBuildMigrations(t, "alter table "+table+" add column give_way_process_test integer"), 0)
			migration["DISPATCH_ROLES"] = "api"
			migration[migrateTestRetryBudgetSetting] = "8s"
			code, output, took := rig.migrate(t, migration)
			requireMigrateRan(t, code, output, took, 0, 8*time.Second)
			process.Terminate(t)
			process.WaitExit(t, "SIGTERM")
			release()
			next := maps.Clone(env)
			next["DISPATCH_TEST_MIGRATIONS"] = migration["DISPATCH_TEST_MIGRATIONS"]
			restarted := startDispatchProcessWith(t, rig.url, jobProcessEnv(next))
			restarted.waitHealthy(t)
			if task == "retirement" {
				testwait.Until(t, "the later retirement pass to drop the index", func() (bool, bool) { _, _, found := indexState(t, rig.database, index); return found, !found })
			} else {
				awaitValidIndex(t, rig.database, index)
			}
		})
	}
}

func prepareOtherTaskVector(t *testing.T, database *store.Store) string {
	t.Helper()
	migrateSQL(t, database, `insert into projects (key, name, default_assignee) values ('GWAY', 'Give way', 'operator@example.test')`)
	if err := database.EnsureMeaningVectorPartitions(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	migrateSQL(t, database, "update meaning_vectors_fill set done = true, paused = false, requires_backup = false")
	return "meaning_vectors_p_gway_hnsw"
}

//nolint:paralleltest // the second migrate's 10 s retry budget must outlast the steps before releasing the older snapshot.
func TestIndexOtherTasksBM25NamesItsBuildAndDefersTheNextToTheWaitingRun(t *testing.T) {
	rig := newIndexBuildRig(t)
	const first, second = "search_items_bm25_comment", "search_items_bm25_document"
	migrateSQL(t, rig.database, "drop index "+first+", "+second)
	release := holdOlderSnapshot(t, rig.database)
	env := rig.env("", 0)
	delete(env, "DISPATCH_TEST_MIGRATIONS")
	env["DISPATCH_ROLES"] = "worker"
	env["DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"] = "1"
	env["DISPATCH_TEST_SEARCH_INDEX_RETRY"] = "200ms"
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	pid := waitForBuild(t, rig.database, first)
	testwait.Until(t, "the first bm25 build's old-snapshot wait", func() (string, bool) {
		phase := buildPhase(t, rig.database, pid)
		return phase, phase == "waiting for old snapshots"
	})
	if name := migrateRead[string](t, rig.database, "select application_name from pg_stat_activity where pid = $1", pid); name != store.SearchBM25BuildApplication {
		t.Fatalf("bm25 application_name = %q", name)
	}
	migration := rig.env(indexBuildMigrations(t, "alter table search_items add column bm25_process_test integer"), 0)
	migration["DISPATCH_ROLES"] = "api"
	migration[migrateTestRetryBudgetSetting] = "3s"
	code, output, _ := rig.migrate(t, migration)
	if code == 0 {
		t.Fatal("migrate succeeded while the bm25 build held its table")
	}
	for _, text := range []string{first, second, "nothing can end that build", "The running version goes on serving", "Start the release again"} {
		if !strings.Contains(output, text) {
			t.Errorf("migrate output lacks %q:\n%s", text, output)
		}
	}
	requireBuilds(t, rig.database, first, pid, "after the failed migrate")
	migration[migrateTestRetryBudgetSetting] = "10s"
	command := releaseCommand(t, migration, "migrate")
	var stdout strings.Builder
	command.Stdout, command.Stderr = &stdout, &stdout
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	testwait.UntilBeforeAnswer(t, "the second migrate's first try waiting for search_items", "migrate", ended, func() (bool, bool) {
		waiting := migrateRead[bool](t, rig.database, `select exists (select from pg_locks w where w.database = (select oid from pg_database where datname = current_database())
			and w.locktype = 'relation' and not w.granted and w.relation = 'public.search_items'::regclass)`)
		return waiting, waiting
	})
	const migrationKey int64 = 8150001
	between, err := pgx.ConnectConfig(testwait.Context(t), rig.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer between.Close(testwait.Context(t))
	testwait.UntilBeforeAnswer(t, "the second migrate's retry pause, its run key held and its next try held at the migration key", "migrate", ended, func() (bool, bool) {
		paused := migrateRead[bool](t, rig.database, `select exists (select from pg_locks r where r.database = (select oid from pg_database where datname = current_database())
			and `+pgmigrate.AdvisoryKeyHeld("r", "$1")+` and r.mode = 'ShareLock')`, store.MigrationRunLockKey)
		if !paused {
			return false, false
		}
		var taken bool
		if err := between.QueryRow(testwait.Context(t), "select pg_try_advisory_lock($1)", migrationKey).Scan(&taken); err != nil {
			t.Fatal(err)
		}
		return taken, taken
	})
	holdsSecond := holdOlderSnapshot(t, rig.database)
	const deferral = "a migration run holds its key or waits for search_items, so no bm25 build starts"
	deferrals := len(process.logLines(deferral))
	release()
	if early := testwait.UntilBeforeAnswer(t, "the search task's decision on "+second+" once "+first+" has ended", "migrate", ended, func() (string, bool) {
		if builds := buildsOf(t, rig.database, second); len(builds) != 0 {
			return fmt.Sprintf("process %d", builds[0]), true
		}
		return "", len(process.logLines(deferral)) > deferrals
	}); early != "" {
		t.Fatalf("%s built %s while the second migrate paused between tries, before it applied its migration", early, second)
	}
	if _, err := between.Exec(testwait.Context(t), "select pg_advisory_unlock($1)", migrationKey); err != nil {
		t.Fatal(err)
	}
	builder := waitForBuild(t, rig.database, second)
	applied := migrateRead[bool](t, rig.database, `select exists (select from pg_attribute
		where attrelid = 'public.search_items'::regclass and attname = 'bm25_process_test' and not attisdropped)`)
	holdsSecond()
	if err := testwait.Receive(t, "the second migrate", ended); err != nil {
		t.Fatalf("second migrate: %v\n%s", err, stdout.String())
	}
	if !applied {
		t.Fatalf("process %d built %s before the second migrate applied its migration:\n%s", builder, second, stdout.String())
	}
	awaitValidIndex(t, rig.database, first)
	awaitValidIndex(t, rig.database, second)
	t.Logf("the first failed migrate named both owed builds; the second applied its migration before process %d built %s", builder, second)
}

func TestIndexOtherTasksOverdueStartsAtTheFirstTryAcrossProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	for _, task := range []string{"search", "bm25", "meaning-vector"} {
		t.Run(task, func(t *testing.T) {
			rig := newIndexBuildRig(t)
			index, key := "search_items_kind_written_at", store.SearchIndexLockKey
			if task == "bm25" {
				index = "search_items_bm25_comment"
			}
			if task == "meaning-vector" {
				index, key = prepareOtherTaskVector(t, rig.database), int64(0x4d56454349445842)
			} else {
				migrateSQL(t, rig.database, "drop index "+index)
			}
			holder, err := pgx.ConnectConfig(testwait.Context(t), rig.database.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(testwait.Context(t))
			if _, err := holder.Exec(testwait.Context(t), "select pg_advisory_lock($1)", key); err != nil {
				t.Fatal(err)
			}
			env := rig.env("", 0)
			delete(env, "DISPATCH_TEST_MIGRATIONS")
			env["DISPATCH_ROLES"] = "worker"
			env["DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"] = "1"
			env["DISPATCH_TEST_SEARCH_INDEX_RETRY"] = "200ms"
			env["DISPATCH_TEST_INDEX_BUILD_OVERDUE"] = "10s"
			env["DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY"] = "200ms"
			first := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
			first.waitHealthy(t)
			testwait.Until(t, "the task's first-try declaration before its held key", func() (bool, bool) {
				found := migrateRead[bool](t, rig.database, "select exists (select from index_build_declarations where index_name = $1 and version = 0)", index)
				return found, found
			})
			migrateSQL(t, rig.database, "update index_build_declarations set owed_since = now() - interval '1 hour' where version = 0 and index_name = $1", index)
			second := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
			second.waitHealthy(t)
			heldLine := "dispatch: another session holds the search index build's advisory lock"
			if task == "meaning-vector" {
				heldLine = "dispatch: another session holds the meaning vector index build's advisory lock"
			}
			testwait.Until(t, "the later process's build pass to find its advisory key held", func() (withOutput[[]string], bool) {
				lines := second.logLines(heldLine)
				return readWith(lines, second.Output), len(lines) != 0
			})
			for _, process := range []*dispatchProcess{first, second} {
				lines := awaitOverdueReads(t, process, "public."+index, 1)
				t.Logf("%s: %s", task, lines[0])
			}
			if age := migrateRead[float64](t, rig.database, "select extract(epoch from now() - owed_since)::float8 from index_build_declarations where version = 0 and index_name = $1", index); age < 3500 {
				t.Fatalf("later tries reset the first try's age to %s", fmt.Sprint(age))
			}
		})
	}
}
