package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// bootSweepToItsBudget is the fake runtime whose first orphan reconciliation with grace zero, the
// boot's, sweeps until the context it runs on ends, then returns no error, as the Sandbox runtime's
// does on a boot that finds every repository cache's pod on another image: its pass over the
// caches (sweepCaches) replaces the pods one after another, waiting for each to go, and drops the
// replacement its context cuts short with no line and no error (ReconcileOrphans). It tells on
// ended when that call began and returned, the deadline of the context it was given and why that
// context ended. Every later reconciliation is the fake's own and waits for nothing: the
// periodic sweep's (a grace above zero), and the retries with grace zero that relaunchUnfinished
// makes, on a context with no deadline, after a boot whose reconciliation failed.
type bootSweepToItsBudget struct {
	*fake.Runtime
	once  sync.Once
	ended chan bootSweepEnded
}

// bootSweepEnded is how the boot's orphan reconciliation of a bootSweepToItsBudget ended.
type bootSweepEnded struct {
	began, returned, deadline time.Time
	err                       error
}

func (r *bootSweepToItsBudget) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	if err := r.Runtime.ReconcileOrphans(ctx, known, grace); err != nil || grace != 0 {
		return err
	}
	r.once.Do(func() {
		began := time.Now()
		deadline, _ := ctx.Deadline()
		<-ctx.Done()
		r.ended <- bootSweepEnded{began: began, returned: time.Now(), deadline: deadline, err: ctx.Err()}
	})
	return nil
}

// A boot whose orphan reconciliation spends the whole of its own bound (bootOrphanReconcileBound)
// still restores the catch-ups the previous daemon left held, and serves: the reconciliation ends
// without failing the boot, and the restore runs on a bound of its own (plan.heldCatchUpsRestore).
// Here one held catch-up waits in the outbox, the pacing is off, so the restore makes the row due
// at once (catchUpPacing.join), and the outbox holds every notice row, so the row is not delivered
// and stays to be read.
//
// The reconciliation waits out its real bound, bootTimeout, as
// TestALiveTerminalFactQueuedPastTheBootBudgetDoesNotStopTheWorkflow waits out the replay's, so
// the test takes a little longer than that. The test reads the deadline the call was given against
// the moment it began, and that the call returned no earlier than that deadline: starting, the
// context supervision's start runs on, has no deadline, so the call's is its own bound. It never
// reads how long the call took, so the seconds a loaded machine spends on the boot's steps before
// the call move nothing it reads.
func TestABootWhoseOrphanSweepSpendsItsBudgetStillRestoresItsHeldCatchUps(t *testing.T) {
	// Not parallel: it holds the reconciliation to be given its whole bound less at most 3 s, the
	// real time its boot spends on the steps before the call, which the load of the package's
	// parallel tests could stretch.
	cfg := workflowConfig(t, workflowNATS(t))
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issue := cfg.Project + "-1"
	row := mustOutboxRow(t, issue, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of " + issue,
		PacedAt: record.CatchUpHeldAt, PacedFrom: time.Now().UTC(), CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, record.CatchUpHeldAt)
	var id int64
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("hold a catch-up in the outbox: %v", err)
	}

	rt := &bootSweepToItsBudget{Runtime: fake.NewRuntime(), ended: make(chan bootSweepEnded, 1)}
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindNotice }
	startDaemonLogging(t, cfg, o, quietLogger())

	select {
	case ended := <-rt.ended:
		// The call is given its whole bound, less the moment between the bound's start and the
		// call, and never more, and its context cut it no earlier than the deadline it was given.
		bound := bootOrphanReconcileBound()
		given := ended.deadline.Sub(ended.began)
		if !errors.Is(ended.err, context.DeadlineExceeded) || given > bound || given < bound-3*time.Second ||
			ended.returned.Before(ended.deadline) {
			t.Fatalf("the boot's orphan reconciliation was given %s and returned at %s with %v; want it to wait out its whole bound of %s, until its deadline %s, which is the boot under test",
				given, ended.returned.UTC().Format(time.RFC3339Nano), ended.err, bound, ended.deadline.UTC().Format(time.RFC3339Nano))
		}
	default:
		t.Fatal("the daemon served before its boot's orphan reconciliation ended")
	}
	var nextAt time.Time
	if err := st.Pool().QueryRow(ctx, "select next_at from outbox where id = $1", id).Scan(&nextAt); err != nil {
		t.Fatalf("read the held catch-up's row %d: %v", id, err)
	}
	if record.CatchUpIsHeld(nextAt) {
		t.Fatalf("the catch-up's row %d is still held at %s after the boot; want it restored, which with the pacing off makes it due", id, nextAt)
	}
}
