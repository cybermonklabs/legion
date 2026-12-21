package main

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freezeHarness is a freezetest.Harness over a fresh storetest database and actual envoy-dispatch
// processes of this tree, with an absolute age threshold of 10000; processes is how many of them
// the case runs at once.
func freezeHarness(t *testing.T, processes int) freezetest.Harness {
	t.Helper()
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch")
	if processes > 1 {
		dispatchSlots.reserve(t, processes)
	}
	return freezetest.Harness{DB: database, Threshold: 10000,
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
}

func freezeScenario(t *testing.T, which string) {
	t.Helper()
	processes := 1
	if which == "g" {
		processes = 2
	}
	ctx := testwait.Context(t)
	if err := freezeHarness(t, processes).Scenario(ctx, which); err != nil {
		t.Fatal(err)
	}
}

func freezeAllCase(t *testing.T, which string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := freezeHarness(t, 1).FreezeAll(ctx, which); err != nil {
		t.Fatal(err)
	}
}

func TestHNSWFreezeSkipsIndexCleanupAndFreezesEveryTable(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter; the inventory row's
	// below-threshold fixture must not run beside that advance.
	freezeScenario(t, "a")
}

func TestHNSWFreezeDiscoversATableCreatedAfterItsFirstPass(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	freezeScenario(t, "b")
}

func TestHNSWFreezeLetsPostgresCancelOrdinaryAutovacuum(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	freezeScenario(t, "c")
}

func TestHNSWFreezeLeavesWraparoundAutovacuumAndRetriesLater(t *testing.T) {
	// Not parallel: this row judges the production 30-second lock wait on the wall clock
	// and advances the server-wide xid counter.
	freezeScenario(t, "d")
}

func TestHNSWFreezeReportsTheOldSnapshotCutoffAndUnchangedXID(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	freezeScenario(t, "e")
}

func TestHNSWFreezeLogsNoRunWhenNoHeapQualifies(t *testing.T) {
	t.Parallel()
	freezeScenario(t, "f")
}

func TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	freezeScenario(t, "g")
}

func TestTheFreezeCoversEveryTableItMayVacuumButNoSharedCatalog(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	freezeAllCase(t, "a")
}

func TestTheFreezeJudgesATableByItsToastAge(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter, and its heap must stay below
	// the threshold until the first pass.
	freezeAllCase(t, "b")
}

func TestTheOldestRelationLineFollowsThePass(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter before each pass.
	freezeAllCase(t, "c")
}
