//go:build multiprocess

package main

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // bounded by wall time, migrate's exit within 8 s of its start.
func TestIndexOtherTasksGiveWayToMigrateAndFinishOnALaterPass(t *testing.T) {
	for _, mode := range []struct {
		task     string
		restarts bool
	}{{"search", false}, {"meaning-vector", true}, {"retirement", true}} {
		task, name := mode.task, mode.task+" in the same worker"
		if mode.restarts {
			name = task + " after a restart"
		}
		t.Run(name, func(t *testing.T) {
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
			if !mode.restarts {
				release()
				awaitValidIndex(t, rig.database, index)
				select {
				case <-process.Exited:
					t.Fatalf("the worker exited before its later try built %s:\n%s", index, process.Output.String())
				default:
				}
				t.Logf("%s: the worker that gave way built %s on its own later try, with no restart", task, index)
				return
			}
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
			t.Logf("%s: a restarted worker finished the work, since this task's next pass in the same worker comes a minute later", task)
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
	return store.MeaningGraphName("meaning_vectors_p_gway", store.MeaningGraphKinds[0].Key)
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
	deferral := logLineStarting("dispatch: the background build of the search indexes waits").holding("why", "a migration run holds its key or waits for search_items, so no bm25 build starts")
	deferrals := len(process.linesMatching(deferral))
	release()
	if early := testwait.UntilBeforeAnswer(t, "the search task's decision on "+second+" once "+first+" has ended", "migrate", ended, func() (string, bool) {
		if builds := buildsOf(t, rig.database, second); len(builds) != 0 {
			return fmt.Sprintf("process %d", builds[0]), true
		}
		return "", len(process.linesMatching(deferral)) > deferrals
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
	const overdueAfter = 8 * time.Second
	for _, task := range []string{"search", "bm25", "meaning-vector"} {
		t.Run(task, func(t *testing.T) {
			rig := newIndexBuildRig(t)
			declareReadMarker(t, rig.database)
			index, key := "search_items_kind_written_at", store.SearchIndexLockKey
			if task == "bm25" {
				index = "search_items_bm25_comment"
			}
			if task == "meaning-vector" {
				index, key = prepareOtherTaskVector(t, rig.database), store.OwedIndexLockKey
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
			env["DISPATCH_TEST_INDEX_BUILD_OVERDUE"] = overdueAfter.String()
			env["DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY"] = "200ms"
			first := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
			first.waitHealthy(t)
			testwait.Until(t, "the task's first-try declaration before its held key", func() (bool, bool) {
				found := migrateRead[bool](t, rig.database, "select exists (select from index_build_declarations where index_name = $1 and version = 0)", index)
				return found, found
			})
			const firstTrySQL = "select owed_since from index_build_declarations where version = 0 and index_name = $1"
			firstTry := migrateRead[time.Time](t, rig.database, firstTrySQL, index)
			early := overdueReads(t, first, 2)
			if age := migrateRead[float64](t, rig.database, "select extract(epoch from now() - $1::timestamptz)::float8", firstTry); age >= overdueAfter.Seconds() {
				t.Fatalf("the first process's two reads ended %.1f s after the first try, past the %s threshold, so they cannot show that no read reports it before then", age, overdueAfter)
			}
			requireNoOverdue(t, early, index, "before the first try was "+overdueAfter.String()+" old")
			testwait.Until(t, "half the overdue bound to pass before the later process starts", func() (bool, bool) {
				aged := migrateRead[bool](t, rig.database, "select now() - $1::timestamptz >= $2::interval", firstTry, (overdueAfter / 2).String())
				return aged, aged
			})
			laterStarted := time.Now()
			second := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
			second.waitHealthy(t)
			held := logLineStarting("dispatch: another session holds the search index build's advisory lock")
			if task == "meaning-vector" {
				held = logLineStarting("dispatch: the meaning vector index build waits")
			}
			testwait.Until(t, "the later process's build pass to find its advisory key held", func() (withOutput[[]dispatchlog.Line], bool) {
				lines := second.linesMatching(held)
				return readWith(lines, second.Output), len(lines) != 0
			})
			testwait.Until(t, "the first try to exceed the overdue bound", func() (bool, bool) {
				aged := migrateRead[bool](t, rig.database, "select now() - $1::timestamptz > $2::interval", firstTry, overdueAfter.String())
				return aged, aged
			})
			overdue := make([]dispatchlog.Line, 2)
			for i, process := range []*dispatchProcess{second, first} {
				lines := requireOverdueAtEachRead(t, overdueReads(t, process, 2), index)
				if len(lines) != 2 {
					t.Fatalf("%s: the process wrote no overdue line in each read after the first try exceeded %s", task, overdueAfter)
				}
				overdue[i] = lines[0]
				raw, _ := overdue[i].Field("owed_since")
				if logged, err := time.Parse(time.RFC3339Nano, raw); err != nil || !logged.Equal(firstTry) {
					t.Errorf("%s: the overdue line names owed_since %q (%v); want the first try's %s:\n%s", task, raw, err, firstTry, overdue[i].Raw)
				}
				t.Logf("%s: %s", task, overdue[i].Raw)
			}
			for name, process := range map[string]*dispatchProcess{"first": first, "later": second} {
				reports := linesHolding(process.serverLines(), overdueLineOf(index))
				if age := lineTime(t, reports[0]).Sub(firstTry); age < overdueAfter {
					t.Errorf("%s: the %s process first reported the index overdue %s after its first try, before %s:\n%s", task, name, age, overdueAfter, reports[0].Raw)
				}
			}
			var heldTry dispatchlog.Line
			for _, line := range second.serverLines() {
				if line.Raw == overdue[0].Raw {
					break
				}
				if held.holds(line) {
					heldTry = line
				}
			}
			if heldTry.Raw == "" {
				t.Fatalf("%s: the later process logged no held try before its overdue line %q", task, overdue[0].Raw)
			}
			reported := lineTime(t, overdue[0])
			if age := reported.Sub(laterStarted); age < 0 || age >= overdueAfter {
				t.Errorf("%s: the later process reported the index overdue %s after its start; want under %s, so the age it reports is not its own", task, age, overdueAfter)
			}
			if age := reported.Sub(lineTime(t, heldTry)); age < 0 || age >= overdueAfter {
				t.Errorf("%s: the later process reported the index overdue %s after its last held try %q; want under %s, so that try did not start the age", task, age, heldTry.Raw, overdueAfter)
			}
			if since := migrateRead[time.Time](t, rig.database, firstTrySQL, index); !since.Equal(firstTry) {
				t.Fatalf("the later process's try moved the first try from %s to %s", firstTry, since)
			}
		})
	}
}

const unneededSearchFirstTry = "search_items_unneeded_by_this_build"

func TestAWorkerWhoseSearchIndexesAreBuiltClearsAStaleFirstTryWithoutABuildPass(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		step string
		jobs int
	}{{"off", 0}, {"on", 1}} {
		t.Run("migrate step "+mode.step, func(t *testing.T) {
			rig := newIndexBuildRig(t)
			env := rig.env("", 0)
			delete(env, "DISPATCH_TEST_MIGRATIONS")
			options := jobProcessEnv(env)
			if mode.step == "on" {
				rig.mustMigrate(t, env)
				options = stepOnProcessEnv(env)
			}
			migrateSQL(t, rig.database, `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
				values (0, 'public', 'search_items', $1, false, now())`, unneededSearchFirstTry)
			process := startDispatchProcessWith(t, rig.url, options)
			if mode.step == "on" {
				waitReadyz(t, process)
			} else {
				process.waitHealthy(t)
			}
			started := strings.Split(roleLogFields(t, process, roleJobsLog)["jobs"], ", ")
			registered := 0
			for _, job := range started {
				if job == jobs[jobSearchIndexBuild].name {
					registered++
				}
			}
			if registered != mode.jobs {
				t.Errorf("a worker with the migrate step %s started the %s job %d times (jobs %q); want %d", mode.step, jobs[jobSearchIndexBuild].name, registered, started, mode.jobs)
			}
			testwait.Until(t, "the worker's start to clear the first try of "+unneededSearchFirstTry, func() (bool, bool) {
				stale := migrateRead[bool](t, rig.database, "select exists (select from index_build_declarations where version = 0 and index_name = $1)", unneededSearchFirstTry)
				return stale, !stale
			})
			for _, message := range []string{"dispatch: building a search index", searchIndexesOnceReadyLine, searchIndexesBackgroundLine} {
				if lines := process.linesMatching(logLine(message)); len(lines) != 0 {
					t.Errorf("a worker with every search index built logged %q; want no build pass", rawLines(lines))
				}
			}
		})
	}
}
