package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/upkeeptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// upkeepSigningKey is DISPATCH_SIGNING_KEY for every server an upkeep case starts, as a deployment
// gives every process one key: a server refuses to join a live peer whose key set it does not share,
// and a killed server's registry row stays live past its successor's start (processes.Register).
const upkeepSigningKey = "index-upkeep-signing-key"

// upkeepGiveWays is every give-way the lock watch of an upkeep harness's own store made, in order.
// The watch tells it on its own goroutine while the case reads it.
type upkeepGiveWays struct {
	mu   sync.Mutex
	gave []pgmigrate.GaveWay
}

func (g *upkeepGiveWays) add(w pgmigrate.GaveWay) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gave = append(g.gave, w)
}

func (g *upkeepGiveWays) all() []pgmigrate.GaveWay {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]pgmigrate.GaveWay(nil), g.gave...)
}

// upkeepHarness is an upkeeptest.Harness over a fresh storetest database and actual envoy-dispatch
// processes of this tree; processes is how many of them the case runs at once. Its store is a
// second one on that database, opened with the give-way as a server opens its own
// (startupState.openStore), since storetest.Open takes no store option: a migration or a retired
// index's drop the case runs through it then cancels a maintenance backend as a release does, and
// GaveWays reads what that watch cancelled. RestartPostgres stays nil: a test shares its server.
// The store's sessions start with max_parallel_maintenance_workers 0, so a case's own index builds
// take no shared-memory segment: a parallel HNSW build takes one of nearly its maintenance_work_mem,
// 64 MB by default, which a 64 MB /dev/shm that other processes also use refuses, and on
// dispatch_posix_dsm_test's server only the rebuild case o provokes may meet that refusal.
func upkeepHarness(t *testing.T, processes int) upkeeptest.Harness {
	t.Helper()
	database := storetest.Open(t)
	dsn := database.Pool.Config().ConnString()
	fixtures, err := url.Parse(dsn)
	if err != nil {
		// url.Parse's error can quote the URL's password.
		t.Fatal("the test database's URL does not parse")
	}
	settings := fixtures.Query()
	settings.Set("max_parallel_maintenance_workers", "0")
	fixtures.RawQuery = settings.Encode()
	gave := &upkeepGiveWays{}
	db, err := store.Open(context.Background(), fixtures.String(), store.WithGiveWay(pgmigrate.GiveWay{Namespace: indexupkeep.KeyNamespace, Key: 0,
		ApplicationPrefix: store.MaintenanceApplicationPrefix, Gave: gave.add}))
	if err != nil {
		t.Fatalf("open the upkeep harness's store with the give-way: %v", err)
	}
	// Registered after storetest.Open's drop, so it runs before it.
	t.Cleanup(db.Pool.Close)
	db.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	if processes > 1 {
		dispatchSlots.reserve(t, processes)
	}
	return upkeeptest.Harness{DB: db, GaveWays: gave.all, GaugeFile: filepath.Join(t.TempDir(), "gauge.json"),
		Start: func(label string, env map[string]string) (upkeeptest.Process, error) {
			process := startDispatchProcessWith(t, dsn, dispatchOptions{Binary: binary, SigningKey: upkeepSigningKey, Env: env})
			// The case's verdict names a predicate; the server's own lines say why it held.
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("server %s's output:\n%s", label, process.Output.String())
				}
			})
			process.waitHealthy(t)
			var once sync.Once
			var stopped error
			// One end for Stop and Kill alike, so a case's deferred Stop after its Kill is a no-op.
			end := func(signal syscall.Signal) error {
				once.Do(func() {
					select {
					case <-process.Exited:
					default:
						if err := process.Cmd.Process.Signal(signal); err != nil && !errors.Is(err, os.ErrProcessDone) {
							stopped = fmt.Errorf("send %s to server %s: %w", signal, label, err)
							return
						}
						process.WaitExit(t, fmt.Sprintf("the upkeep proof sent server %s %s", label, signal))
						if signal == syscall.SIGKILL {
							return
						}
					}
					if state := process.Cmd.ProcessState; !state.Success() {
						stopped = fmt.Errorf("server %s exited %s", label, state)
					}
				})
				return stopped
			}
			return upkeeptest.Process{Logs: process.Output.String, URL: process.url(""),
				Stop: func() error { return end(syscall.SIGTERM) },
				Kill: func() error { return end(syscall.SIGKILL) }}, nil
		},
		Wait: func(wait context.Context, what string, ready func() (bool, error)) error {
			var found error
			testwait.Until(t, what, func() (string, bool) {
				ok, err := ready()
				if err != nil {
					found = err
					return err.Error(), true
				}
				if wait.Err() != nil {
					found = wait.Err()
					return found.Error(), true
				}
				return fmt.Sprintf("ready=%t", ok), ok
			})
			return found
		},
		Record: func(name string, value any) error {
			t.Logf("case %s: %+v", name, value)
			return nil
		},
	}
}

// upkeepProcesses is how many servers case which runs at once (upkeeptest's cases*.go): case g's
// search-index arm boots a second server beside the one that rebuilds, case k runs two servers
// with due cycles and a third that freezes, and case q runs a server of a roll's new setting beside
// one of its old. Every other case stops or kills each server before it starts the next.
func upkeepProcesses(which string) int {
	switch which {
	case "g", "q":
		return 2
	case "k":
		return 3
	}
	return 1
}

// upkeepScenario drives case which of cf-rebuild (upkeeptest.Harness.Rebuild) and fails the test on
// its error, which names the predicate that failed.
func upkeepScenario(t *testing.T, which string) {
	t.Helper()
	h := upkeepHarness(t, upkeepProcesses(which))
	if which == "o" {
		requirePosixSharedMemory(t, h.DB)
	}
	if err := h.Rebuild(testwait.Context(t), which); err != nil {
		t.Fatal(err)
	}
}

// requirePosixSharedMemory skips t, and fails it on GitHub Actions (testdb.SkipOutsideCI), where
// the server keeps its dynamic shared memory anywhere but /dev/shm: a parallel build's segment is
// refused only by the size of a /dev/shm, and dispatch_posix_dsm_test's server keeps it there.
func requirePosixSharedMemory(t *testing.T, database *store.Store) {
	t.Helper()
	var kind string
	if err := database.Pool.QueryRow(context.Background(), `select current_setting('dynamic_shared_memory_type')`).Scan(&kind); err != nil {
		t.Fatalf("read dynamic_shared_memory_type: %v", err)
	}
	if kind != "posix" {
		testdb.SkipOutsideCI(t, "dynamic_shared_memory_type is %q, not posix: a build's segment goes where no size of /dev/shm refuses it", kind)
	}
}

// One test for each case of cf-rebuild but (i), which restarts PostgreSQL and so runs only in the
// builds Job (scripts/e2e/index-upkeep-rebuild.sh), never on a server tests share. (h) runs in
// dispatch_alone_test and (o) in dispatch_posix_dsm_test (BUILD.bazel); every other case makes its
// tables in a database of its own and runs beside the other tests.

func TestIndexUpkeepCutsOverEachNamedTableAndLeavesAnUnnamedOneAlone(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "a")
}

func TestIndexUpkeepSizesAnIndexByThePopulationOfItsPredicate(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "b")
}

func TestIndexUpkeepRebuildsOnlyThePartitionWhoseRowsChanged(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "c")
}

func TestIndexUpkeepRefusesARebuildOnEachGuardAndHoldsAnOwedCleanupOnlyForThePause(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "d")
}

func TestIndexUpkeepRunsTheCleanupVacuumWithNoParallelWorker(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "e")
}

func TestIndexUpkeepSuccessorFindsTheEndOfAKilledServersStatement(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "f")
}

func TestIndexUpkeepGivesWayToAReleaseAndTheServersOwnIndexBuilds(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "g")
}

func TestIndexUpkeepCancelsARebuildNearTheFreezeLimit(t *testing.T) {
	// Not parallel: the fixture advances the server-wide transaction-ID counter.
	upkeepScenario(t, "h")
}

// Case (h) holds on a database whose oldest relation is already more than 10000 transaction IDs old
// when the case starts, as a fresh database is after the server it lives on has assigned that many
// since template1 was frozen: cf-rebuild's earlier cases do so before case h in one run. The case
// sets its near-limit bound and freeze threshold 20000 above that age and assigns 30000 under its
// held snapshot; the freeze's vacuum under that snapshot leaves each relation about 30000 old, so
// after the release a starting age above 10000 leaves nothing past the threshold to freeze again.
func TestIndexUpkeepCancelsARebuildNearTheFreezeLimitWhateverTheDatabasesStartingAge(t *testing.T) {
	// Not parallel: the fixture advances the server-wide transaction-ID counter.
	h := upkeepHarness(t, 1)
	ctx := testwait.Context(t)
	const startingAge = 12000
	oldest, err := hnswfreeze.Oldest(ctx, h.DB.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if need := startingAge - oldest.Age; need > 0 {
		if _, err = h.DB.Pool.Exec(ctx, `create table public.start_age_xids (id bigint) with (autovacuum_enabled = false)`); err != nil {
			t.Fatal(err)
		}
		if _, err = h.DB.Pool.Exec(ctx, fmt.Sprintf(`do $$ begin for i in 1..%d loop begin insert into public.start_age_xids values (i);
			raise exception 'xid fixture'; exception when raise_exception then null; end; end loop; end $$`, need)); err != nil {
			t.Fatal(err)
		}
	}
	if oldest, err = hnswfreeze.Oldest(ctx, h.DB.Pool); err != nil {
		t.Fatal(err)
	}
	if oldest.Age < startingAge {
		t.Fatalf("the oldest relation %s is %d transaction IDs old, below the starting age %d the test needs", oldest.Name, oldest.Age, startingAge)
	}
	t.Logf("case h starts with %s %d transaction IDs old", oldest.Name, oldest.Age)
	if err = h.Rebuild(ctx, "h"); err != nil {
		t.Fatal(err)
	}
}

func TestIndexUpkeepEndsARebuildPastItsWaitAsAFailureAndTriesAgain(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "j")
}

func TestIndexUpkeepRunsOneStatementAtATimeAcrossServersBesideAFreeze(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "k")
}

func TestIndexUpkeepCycleRebuildsEachGraphSmallestFirstThenCleansUp(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "l")
}

func TestIndexUpkeepNeverRebuildsARetiredIndexOrAnythingWithoutAGauge(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "m")
}

func TestIndexUpkeepWarningsKeepTheirAgesAndReasonAcrossRestarts(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "n")
}

func TestIndexUpkeepRetriesARebuildWhoseSharedMemoryIsRefused(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "o")
}

// A cycle copy whose build setting asks for a parallel segment the scratch server cannot hold is
// refused before its copy is built, as a prerequisite that names what it read. Otherwise each
// rebuild of the cycle ends at once with SQLSTATE 53100, the cycle never completes, and the run
// reports cycle_within_limit as the head's behaviour. The server's default build setting, 4 workers
// and 44 GB, is such a setting on any server whose segments go to a /dev/shm smaller than 44 GiB,
// as the builds runner's sidecar's 1 GiB /dev/shm and this test's server's are.
func TestACycleCopyWhoseBuildSegmentTheServerCannotHoldIsAPrerequisiteFailure(t *testing.T) {
	t.Parallel()
	h := upkeepHarness(t, 1)
	requirePosixSharedMemory(t, h.DB)
	evidence := t.TempDir()
	err := h.CycleCopy(testwait.Context(t), upkeeptest.CycleCopyOptions{
		Copy: upkeeptest.CopyOptions{Root: t.TempDir(), Dir: evidence, LiveRows: 1000, Parts: 1, SetupMemory: "64MB",
			Migrated: true, Output: io.Discard},
		Mix: "today", Scale: 1, CycleLimit: time.Minute})
	var failure *upkeeptest.Failure
	if err == nil || errors.As(err, &failure) {
		t.Fatalf("a cycle copy at the default build setting on a server whose /dev/shm cannot hold its segment returned %v, want a prerequisite refusal", err)
	}
	for _, read := range []string{"dynamic_shared_memory_type", "/dev/shm"} {
		if !strings.Contains(err.Error(), read) {
			t.Fatalf("the refusal does not name %s: %v", read, err)
		}
	}
	if started, readErr := os.ReadDir(evidence); readErr != nil || len(started) > 0 {
		t.Fatalf("the copy began before the refusal: %d files in its evidence directory (%v)", len(started), readErr)
	}
}

// The control of the test above: on the same server, a build setting whose segment that server can
// hold is admitted, and so is one with no workers, which takes no segment. Both go on to the copy,
// which needs minutes of work and a python3 with numpy and psycopg2, so each runs under a context
// already ended and is judged by what it did not answer: the refusal above names
// dynamic_shared_memory_type, and a check that refused every server would answer it here too.
func TestACycleCopyWhoseBuildSegmentTheServerHoldsIsAdmitted(t *testing.T) {
	t.Parallel()
	h := upkeepHarness(t, 1)
	requirePosixSharedMemory(t, h.DB)
	for _, row := range []struct{ name, workers, memory string }{
		{"a segment the /dev/shm holds", "2", "16MB"},
		{"no workers, so no segment", "0", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ended, cancel := context.WithCancel(testwait.Context(t))
			cancel()
			err := h.CycleCopy(ended, upkeeptest.CycleCopyOptions{
				Copy: upkeeptest.CopyOptions{Root: t.TempDir(), Dir: t.TempDir(), LiveRows: 1000, Parts: 1, SetupMemory: "64MB",
					Migrated: true, Output: io.Discard},
				Mix: "today", Scale: 1, CycleLimit: time.Minute,
				BuildWorkers: row.workers, BuildMemory: row.memory})
			if err == nil || strings.Contains(err.Error(), "dynamic_shared_memory_type") {
				t.Fatalf("a cycle copy at %s answered %v, want the copy's own error: the check must admit this server", row.name, err)
			}
		})
	}
}

func TestIndexUpkeepLetsARebuildRunPastTheCycleDeadline(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "p")
}

func TestIndexUpkeepLeavesATableAnotherServerNamesAloneThroughARoll(t *testing.T) {
	t.Parallel()
	upkeepScenario(t, "q")
}
