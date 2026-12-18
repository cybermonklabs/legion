package main

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func freezeScenario(t *testing.T, which string) {
	t.Helper()
	freezeScenarioWith(t, which, nil)
}

// freezeScenarioWith runs case which. onWait, when not nil, is called before each of the case's
// waits with what the wait is for and its condition.
func freezeScenarioWith(t *testing.T, which string, onWait func(what string, ready func() (bool, error))) {
	t.Helper()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch")
	if which == "g" {
		dispatchSlots.reserve(t, 2)
	}
	h := freezetest.Harness{DB: database, Threshold: 10000,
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
			if onWait != nil {
				onWait(what, ready)
			}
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

// xidHolder holds a transaction id open in a database of its own on the test server, as a test
// binary of another package on that server can (the docs package's did across these rows in a
// shared run). While it runs it is the oldest running xid: the relfrozenxid every new table starts
// at, and the xmin of every snapshot taken in any database.
type xidHolder struct {
	t       *testing.T
	db      *store.Store
	tx      pgx.Tx
	xid     string
	renewed int
}

func holdXidElsewhere(t *testing.T) *xidHolder {
	t.Helper()
	holder := &xidHolder{t: t, db: storetest.Open(t)}
	holder.begin()
	t.Cleanup(func() { _ = holder.tx.Rollback(context.Background()) })
	return holder
}

func (h *xidHolder) begin() {
	h.t.Helper()
	ctx := testwait.Context(h.t)
	tx, err := h.db.Pool.Begin(ctx)
	if err != nil {
		h.t.Fatalf("begin the transaction of another database: %v", err)
	}
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&h.xid); err != nil {
		h.t.Fatalf("assign an xid in another database: %v", err)
	}
	h.tx = tx
}

// renew commits the held transaction and at once holds a new one, younger than every xid before it.
func (h *xidHolder) renew() {
	h.t.Helper()
	if err := h.tx.Commit(testwait.Context(h.t)); err != nil {
		h.t.Fatalf("end the transaction of another database: %v", err)
	}
	h.renewed++
	h.begin()
}

func TestHNSWFreezeSkipsIndexesAndNonHNSWHeaps(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter; the inventory row's
	// below-threshold fixture must not run beside that advance.
	freezeScenario(t, "a")
}

func TestHNSWFreezeDiscoversATableCreatedAfterItsFirstPass(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	freezeScenario(t, "b")
}

// quietWait is what the harness's wait for a quiet horizon says it waits for.
const quietWait = "no transaction of any database holding the freeze cutoff back"

// While a transaction of another database holds an xid, every snapshot this database takes has it
// for xmin, so a pass then freezes a heap no further than that xid. A heap the fixture aged past
// the threshold after the xid was taken stays past it, and the next pass vacuums it again. Case b
// waits that out before each pass it judges: this row holds an xid elsewhere across each of its
// fixtures, checks that the wait sees it, and lets it go only then, holding a newer one at once.
func TestHNSWFreezeWaitsOutAnXidAnotherDatabaseHolds(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter.
	holder := holdXidElsewhere(t)
	freezeScenarioWith(t, "b", func(what string, ready func() (bool, error)) {
		if what != quietWait {
			return
		}
		quiet, err := ready()
		if err != nil {
			t.Fatalf("read whether the horizon is quiet: %v", err)
		}
		if quiet {
			t.Errorf("the wait found the horizon quiet while another database held xid %s, taken before the fixture aged its heap", holder.xid)
		}
		holder.renew()
	})
	if holder.renewed != 2 {
		t.Errorf("case b waited out another database's xid before %d passes, want 2: the first pass and the third heap's", holder.renewed)
	}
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
