//go:build testhooks

package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func freezeScenario(t *testing.T, which string) {
	t.Helper()
	freezeScenarioWith(t, which, false)
}

// freezeLockWaitInTest is the freeze's lock timeout in case d's server
// (freezetest.Harness.LockWait), in place of production's 30 s hnswfreeze.LockTimeout, which
// TestTheFreezesLockTimeoutIsThirtySecondsUnlessATestShortensIt holds.
const freezeLockWaitInTest = 5 * time.Second

// freezeScenarioWith runs one case; checkpointBeforePass forces a CHECKPOINT into case a's window
// between its tables and its pass (freezetest.Harness.CheckpointBeforePass). Case d's server waits
// freezeLockWaitInTest for its lock.
func freezeScenarioWith(t *testing.T, which string, checkpointBeforePass bool) {
	t.Helper()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	if which == "g" {
		dispatchSlots.reserve(t, 2)
	}
	var lockWait time.Duration
	if which == "d" {
		// A zero wait is not a shorter one: it leaves the server production's 30 s and moves case
		// d's expectation to 30 s with it, so the case would pass while waiting out the whole timer
		// this cut removed. freezetest refuses a wait above its 7 s cap; this refuses one at or
		// below zero.
		lockWait = freezeLockWaitInTest
		if lockWait <= 0 {
			t.Fatalf("case d sets a lock wait of %s: a case judges the freeze behind a lock on a positive wait of its own; a wait of zero or less leaves its server production's 30s timer to wait out",
				lockWait)
		}
	}
	h := freezetest.Harness{DB: database, Threshold: 10000, CheckpointBeforePass: checkpointBeforePass, LockWait: lockWait,
		Start: func(label string, env map[string]string) (freezetest.Process, error) {
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: binary, Env: env})
			process.waitHealthy(t)
			var once sync.Once
			return freezetest.Process{Logs: process.Output.String, URL: process.url(""), Stop: func() error {
				once.Do(func() { process.Terminate(t); process.WaitExit(t, "the freeze proof stopped its own server") })
				return nil
			}}, nil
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
	if err := h.Scenario(ctx, which); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // the fixture advances the server-wide xid counter; the inventory row's below-threshold fixture must not run beside that advance.
func TestHNSWFreezeSkipsIndexesAndNonHNSWHeaps(t *testing.T) {
	freezeScenario(t, "a")
}

//nolint:paralleltest // the fixture advances the server-wide xid counter; a checkpoint may run between case a's tables and its pass, and the case judges the freeze whether or not one does.
func TestHNSWFreezeSkipsIndexesAndNonHNSWHeapsWhenACheckpointRunsBeforeThePass(t *testing.T) {
	freezeScenarioWith(t, "a", true)
}

//nolint:paralleltest // the fixture advances the server-wide xid counter.
func TestHNSWFreezeDiscoversATableCreatedAfterItsFirstPass(t *testing.T) {
	freezeScenario(t, "b")
}

//nolint:paralleltest // the fixture advances the server-wide xid counter.
func TestHNSWFreezeLetsPostgresCancelOrdinaryAutovacuum(t *testing.T) {
	freezeScenario(t, "c")
}

//nolint:paralleltest // this row judges the freeze's lock wait (freezeLockWaitInTest) on the wall clock and advances the server-wide xid counter.
func TestHNSWFreezeLeavesWraparoundAutovacuumAndRetriesLater(t *testing.T) {
	freezeScenario(t, "d")
}

//nolint:paralleltest // the fixture advances the server-wide xid counter.
func TestHNSWFreezeReportsTheOldSnapshotCutoffAndUnchangedXID(t *testing.T) {
	freezeScenario(t, "e")
}

func TestHNSWFreezeLogsNoRunWhenNoHeapQualifies(t *testing.T) {
	t.Parallel()
	freezeScenario(t, "f")
}

//nolint:paralleltest // the fixture advances the server-wide xid counter.
func TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses(t *testing.T) {
	freezeScenario(t, "g")
}
