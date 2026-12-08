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
)

// bootSweepToItsBudget is the fake runtime whose first orphan reconciliation with grace zero, the
// boot's, sweeps until the context it runs on ends, then returns no error, as the Sandbox runtime's
// does on a boot that finds every repository cache's pod on another image: its pass over the
// caches (sweepCaches) replaces the pods one after another, waiting for each to go, and drops the
// replacement its context cuts short with no line and no error (ReconcileOrphans). It sends why its
// context ended on ended. Every later reconciliation is the fake's own and waits for nothing: the
// periodic sweep's (a grace above zero), and the retries with grace zero that relaunchUnfinished
// makes, on a context with no deadline, after a boot whose reconciliation failed.
type bootSweepToItsBudget struct {
	*fake.Runtime
	once  sync.Once
	ended chan error
}

func (r *bootSweepToItsBudget) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	if err := r.Runtime.ReconcileOrphans(ctx, known, grace); err != nil || grace != 0 {
		return err
	}
	r.once.Do(func() {
		<-ctx.Done()
		r.ended <- ctx.Err()
	})
	return nil
}

// A boot whose orphan reconciliation spends the whole of the budget supervision's start runs on
// still restores the catch-ups the previous daemon left held, and serves. Here one held catch-up
// waits in the outbox, the pacing is off, so the restore makes the row due at once
// (catchUpPacing.join), and the outbox holds every notice row, so the row is not delivered and
// stays to be read.
//
// The reconciliation waits out the boot's budget, so the test takes a little longer than that. The
// budget here is 2 s in place of production's thirty seconds (overrides.bootTimeout), as
// TestBootServesAfterAdmissionReconcileTakesMoreThanThirtySeconds shortens it to 500 ms: what the
// test holds is that the budget's end leaves the restore to run, not how long the budget is.
func TestABootWhoseOrphanSweepSpendsItsBudgetStillRestoresItsHeldCatchUps(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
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

	rt := &bootSweepToItsBudget{Runtime: fake.NewRuntime(), ended: make(chan error, 1)}
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindNotice }
	o.bootTimeout = 2 * time.Second
	startDaemonLogging(t, cfg, o, quietLogger())

	select {
	case err := <-rt.ended:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the boot's orphan reconciliation ended on %v; want its budget run out, which is the boot under test", err)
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
