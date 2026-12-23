//go:build twobuild

package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The native removal step beside the pre-step build (preStepRelease), the newest release before
// the step's protocol, which registers no native removal protocol, so its rows read 0. Each row
// runs only where DISPATCH_PRE_STEP_BUILD names that build, in its own one-test target
// (BUILD.bazel's dispatch_twobuild_pre_step_*_test), and skips in every other two-build target.

// A build below the native removal step's protocol cannot start beside the step's turn-on record:
// the pre-step build, started on a database this tree migrated that holds the record, has its
// first registration refused by server_processes' BEFORE INSERT trigger with check_violation
// naming server_processes and the record, logs the refusal and exits non-zero before it serves
// HTTP, so it never writes its listening line and the registry holds no row of it.
func TestABuildBelowTheStepsProtocolExitsAtItsFirstRegistration(t *testing.T) {
	t.Parallel()
	builds := newPreStepBuilds(t)
	writeTurnOnRecord(t, builds.database)

	options := builds.options(nil)
	options.WebDist = builds.build.path("web")
	process := builds.build.executable().start(t, builds.databaseURL(t), options)
	process.WaitExit(t, "its first registration beside the turn-on record")
	output := process.Output.String()
	if code := process.Cmd.ProcessState.ExitCode(); code == 0 {
		t.Fatalf("the %s exited 0 beside the turn-on record, want a refused start:\n%s", builds.previousName(), output)
	}
	if strings.Contains(output, process.listeningLine()) {
		t.Fatalf("the %s served HTTP before its registration was refused:\n%s", builds.previousName(), output)
	}
	if !process.logged(`msg="dispatch: register this server process"`, "native_removal_latch", "SQLSTATE 23514") {
		t.Fatalf("the %s logged no registration refused with check_violation naming the turn-on record:\n%s", builds.previousName(), output)
	}
	var registered int
	if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from server_processes`).Scan(&registered); err != nil {
		t.Fatalf("count the registered server processes: %v", err)
	}
	if registered != 0 {
		t.Fatalf("the registry holds %d server processes after the refused start, want none", registered)
	}
}

// stepMigrationFiles are the native removal step's migrations that lock a table the release before
// the step reads and writes, server_processes and events, in the order their headers' locks give.
var stepMigrationFiles = []string{
	"migrations/20261221105739_native_removal_protocol.up.sql",
	"migrations/20261221123004_subscription_removed_mark_trigger.up.sql",
}

// storeMigrationSet is every up file of the store at the head, as the package's validated disk
// loader reads them, so the runner applies the bytes this tree embeds.
func storeMigrationSet(t *testing.T) fstest.MapFS {
	t.Helper()
	set := fstest.MapFS{}
	for _, migration := range loadStoreMigrations(t) {
		set["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
	}
	return set
}

// migrateAllButTheStep applies every up file but stepMigrationFiles to the database url names,
// through this tree's store runner, in the form of migrateAllButDeliveryRank: on a database the
// pre-step build migrated, only the step's migrations are left for the measured run.
func migrateAllButTheStep(t *testing.T, url string) error {
	t.Helper()
	set := storeMigrationSet(t)
	for _, name := range stepMigrationFiles {
		delete(set, name)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database.MigrateSet(ctx, set)
}

// stepColumnExists reports whether server_processes holds native_removal_protocol, the column the
// protocol migration adds.
func stepColumnExists(t *testing.T, database *store.Store) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from pg_attribute
			where attrelid = 'public.server_processes'::regclass and attname = 'native_removal_protocol' and not attisdropped)`).Scan(&exists); err != nil {
		t.Fatalf("read whether server_processes holds native_removal_protocol: %v", err)
	}
	return exists
}

// preStepApplication is the application_name of the pre-step build's process i, so the test tells
// its backends apart in pg_stat_activity.
func preStepApplication(i int) string { return fmt.Sprintf("dispatch-pre-step-%d", i) }

// lockWaitSampler reads, every few milliseconds until it is stopped, which backends of the pre-step
// build's processes wait on a lock (lockwaittest.Waiting), and keeps the longest unbroken wait it saw
// of each.
type lockWaitSampler struct {
	mu      sync.Mutex
	longest time.Duration
	who     string
	err     error
	stop    context.CancelFunc
	done    chan struct{}
}

// sampleLockWaits starts a lockWaitSampler on database.
func sampleLockWaits(database *store.Store) *lockWaitSampler {
	ctx, cancel := context.WithCancel(context.Background())
	s := &lockWaitSampler{stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		since := map[uint32]time.Time{}
		names := map[uint32]string{}
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for ctx.Err() == nil {
			rows, err := database.Pool.Query(ctx, `
				select pid, application_name || ': ' || query from pg_stat_activity
				where datname = current_database() and application_name like 'dispatch-pre-step-%' and `+lockwaittest.Waiting)
			if err != nil {
				if ctx.Err() == nil {
					s.mu.Lock()
					s.err = err
					s.mu.Unlock()
				}
				return
			}
			now := time.Now()
			waiting := map[uint32]bool{}
			for rows.Next() {
				var pid uint32
				var name string
				if err := rows.Scan(&pid, &name); err != nil {
					break
				}
				waiting[pid] = true
				names[pid] = name
				if _, known := since[pid]; !known {
					since[pid] = now
				}
			}
			rows.Close()
			s.mu.Lock()
			for pid, start := range since {
				if wait := now.Sub(start); wait > s.longest {
					s.longest, s.who = wait, names[pid]
				}
				if !waiting[pid] {
					delete(since, pid)
				}
			}
			s.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
	}()
	return s
}

// result stops the sampler and answers the longest wait it saw, whose backend it was, and the
// error that stopped it early, if any.
func (s *lockWaitSampler) result() (time.Duration, string, error) {
	s.stop()
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.longest, s.who, s.err
}

// heartbeatBound is the bound of one heartbeat's transaction (processes.heartbeatTimeout), the
// bound each wait of the pre-step build's processes on the step's migrations stays inside.
const heartbeatBound = 2 * time.Second

// The native removal step's migrations let the release before the step serve on while they apply:
// processes of the pre-step build serve on a database this tree's runner migrated through every
// migration but the step's; while the step's migrations apply through this tree's runner, in the
// order of their headers' locks, those processes heartbeat (each renew takes the registry's lock,
// reads its row and updates it), one deregisters, and one reads the registry (processes.Live) for
// GET /api/v2/server-processes. No backend of theirs waits on a lock for the heartbeat's 2-second
// bound, no heartbeat fails, the registry read answers within it, the deregistration lands, the
// processes that serve on heartbeat again, and the migrations commit within the runner's
// lock_timeout, with a retry budget of one second.
func TestTheStepMigrationsLetTheLastReleaseHeartbeatAndDeregister(t *testing.T) {
	t.Parallel()
	earlier := openPreStepBuild(t)
	database := storetest.OpenFrom(t, "native removal step migrations after "+earlier.commit, func(url string) error {
		migrateInOrder(t, url, laneStep{earlier.executable(), "boot"})
		return migrateAllButTheStep(t, url)
	})
	if stepColumnExists(t, database) {
		t.Fatal("server_processes already holds native_removal_protocol before the step's migrations ran, so the row measures nothing")
	}

	_, nats := multiprocessNATS(t)
	dispatchSlots.reserve(t, 3)
	processes := make([]*dispatchProcess, 3)
	for i := range processes {
		processes[i] = earlier.executable().start(t, databaseURLOf(t, database)+"&application_name="+preStepApplication(i), dispatchOptions{
			NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: earlier.path("web"),
			Env: map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": quickProcessHeartbeat.String()},
		})
	}
	for _, process := range processes {
		waitTwoBuildHealthy(t, process)
	}
	reader, leaving := processes[0], processes[1]

	sampler := sampleLockWaits(database)
	migrated := make(chan error, 1)
	set := storeMigrationSet(t)
	url := databaseURLOf(t, database)
	go func() {
		ctx := context.Background()
		runner, err := store.Open(ctx, url)
		if err != nil {
			migrated <- err
			return
		}
		defer runner.Pool.Close()
		runner.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
		runner.SetLockingRetryBudgetForTest(time.Second)
		migrated <- runner.MigrateSet(ctx, set)
	}()

	// The read and the deregistration go once the migration holds server_processes ACCESS
	// EXCLUSIVE, or once it has committed, when it held the lock too briefly to be seen.
	var migrateErr error
	finished := false
	for !finished {
		var held bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_locks
				where locktype = 'relation' and relation = 'public.server_processes'::regclass
					and mode = 'AccessExclusiveLock' and granted
					and database = (select oid from pg_database where datname = current_database()))`).Scan(&held); err != nil {
			t.Fatalf("read whether the migration holds server_processes: %v", err)
		}
		if held {
			break
		}
		select {
		case migrateErr = <-migrated:
			finished = true
		case <-time.After(2 * time.Millisecond):
		}
	}
	leaving.Terminate(t)
	started := time.Now()
	read := reader.send(t, http.MethodGet, "/api/v2/server-processes", "", asUser(dispatchTestLogin))
	readTook := time.Since(started)
	if !finished {
		migrateErr = testwait.Receive(t, "the step's migrations to commit", migrated)
	}
	leaving.WaitExit(t, "SIGTERM")
	if migrateErr != nil {
		t.Fatalf("the step's migrations did not commit within the runner's lock_timeout: %v", migrateErr)
	}
	// The processes that serve on each beat again after the migrations committed.
	var committedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select now()`).Scan(&committedAt); err != nil {
		t.Fatalf("read the database's clock after the migrations: %v", err)
	}
	testwait.Until(t, "the pre-step processes that serve on to heartbeat after the migrations", func() (int, bool) {
		var beaten int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from server_processes where heartbeat_at > $1`, committedAt).Scan(&beaten); err != nil {
			t.Fatalf("read the registry after the migrations: %v", err)
		}
		return beaten, beaten == len(processes)-1
	})
	longest, who, sampleErr := sampler.result()

	if !stepColumnExists(t, database) {
		t.Fatal("the runner returned, but server_processes holds no native_removal_protocol")
	}
	if sampleErr != nil {
		t.Fatalf("read the lock waits of the pre-step build's backends: %v", sampleErr)
	}
	if longest >= heartbeatBound {
		t.Fatalf("a backend of the pre-step build waited on a lock for %v while the step's migrations applied (%s), want less than the heartbeat's %v bound",
			longest, who, heartbeatBound)
	}
	if read.status != http.StatusOK || readTook >= heartbeatBound {
		t.Fatalf("the pre-step build's registry read answered %s after %v, want 200 within the heartbeat's %v bound", read, readTook, heartbeatBound)
	}
	if !leaving.logged(`msg="dispatch: deregistered this server process"`) || leaving.logged(`msg="dispatch: deregister this server process"`) {
		t.Fatalf("the pre-step build's stopping process did not deregister:\n%s", leaving.Output.String())
	}
	for _, process := range processes {
		if process.logged(`msg="dispatch: server process heartbeat"`) {
			t.Fatalf("a heartbeat of the pre-step build failed while the step's migrations applied:\n%s", process.Output.String())
		}
	}
	var live, rows int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where heartbeat_at > now() - make_interval(secs => $1)), count(*) from server_processes`,
		(3*quickProcessHeartbeat).Seconds()).Scan(&live, &rows); err != nil {
		t.Fatalf("read the registry after the migrations: %v", err)
	}
	if live != 2 || rows != 2 {
		t.Fatalf("after the migrations the registry holds %d rows, %d of them live, want the two pre-step processes that serve on, live", rows, live)
	}
}
