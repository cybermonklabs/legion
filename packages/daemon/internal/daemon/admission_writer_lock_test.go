package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// These writers hold the admission lock and not the tree barrier: an admission pass must
// not wait behind an unrelated tree's lock (TestTaskAdmissionDoesNotWaitOnUnrelatedLegacyTreeLock).
// The admission lock is what serializes them against each other and against every other
// writer of admission state.
var admissionWriterRows = []writerRow{
	onBarrierRig("owed pass: an admission fact (applyAdmissionFact)", withAdmissionRig, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.w.applyAdmissionFact(ctx, "admission-lock", "admission-lock-owed-pass", intake.OwedPass{})
		return err
	}),
	onBarrierRig("task reconcile: the admission of a task wait (reconcileTaskWaitAdmission)", withAdmissionRig, func(ctx context.Context, rig *barrierRig) error {
		snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-1", Project: "LEGION",
			People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &report.TaskWait{}}}}}
		return rig.w.reconcileTaskWaitAdmission(ctx, snapshot, taskgraph.Issue{Runnable: true}, "a person", true)
	}),
	onBarrierRig("Dispatch read: the committed order of the project (readRankOrder)", func(t *testing.T, rig *barrierRig) {
		withAdmissionRig(t, rig)
		rig.w.dispatch = rankOrderStandIn{order: dispatch.RankOrder{Project: "LEGION", Revision: 1}}
	}, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.readRankOrder(ctx)
	}),
}

func withAdmissionRig(t *testing.T, rig *barrierRig) {
	withWorkflowEngine(t, rig)
	rig.w.admission = admit.New(rig.w.records, rig.w.engine, 1, "LEGION", quietLogger())
}

type rankOrderStandIn struct {
	dispatch.Client
	order dispatch.RankOrder
}

func (r rankOrderStandIn) RankOrder(context.Context, string) (dispatch.RankOrder, error) {
	return r.order, nil
}

func TestEveryAdmissionWriterTakesTheAdmissionLock(t *testing.T) {
	t.Parallel()
	for _, row := range admissionWriterRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("with the admission lock held", func(t *testing.T) {
				pool, write := row.prepare(t)
				if !waitsBehindTheAdmissionLock(t, pool, write) {
					t.Errorf("%s did not wait behind the admission lock", row.name)
				}
			})
			t.Run("control: with no lock held", func(t *testing.T) {
				_, write := row.prepare(t)
				if err := write(t.Context()); err != nil {
					t.Errorf("%s with no lock held: %v", row.name, err)
				}
			})
		})
	}
}

// waitsBehindTheAdmissionLock holds the admission lock in a transaction of its own and
// reports whether write waits behind it, as testpg.WaitsBehindTheBarrier does for the barrier.
func waitsBehindTheAdmissionLock(t *testing.T, pool *store.Pool, write func(context.Context) error) bool {
	t.Helper()
	ctx := context.Background()
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = holder.Rollback(context.Background())
		}
	}
	defer release()
	if err := pg.TakeLock(ctx, holder, pg.KeyEngine, "admission"); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	writing, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- write(writing) }()
	early := false
	waited := testwait.Holds(testpg.BarrierWaitBound, testwait.Poll, func() bool {
		select {
		case err := <-done:
			t.Logf("the writer returned while the admission lock was held: %v", err)
			early = true
			return true
		default:
		}
		var blocked bool
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks where not granted and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Errorf("read the waits behind the admission lock: %v", err)
			return true
		}
		return blocked
	})
	release()
	if early {
		return false
	}
	select {
	case err := <-done:
		t.Logf("the writer answered once the admission lock was let go: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the writer did not return once the admission lock was let go")
	}
	return waited
}
