package daemon

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The sweep's teller reads a held claim's published view, then tells in a transaction of the
// workflow's store (tellHeldRefreshes, plan.enqueueDecided). A task the machine takes between that
// view and the telling is not in the claim the teller was handed, so the telling names no task; it
// is a waiting task that no telling named, and once it has waited past the limit a telling of its
// own names it. Here the task arrives as the telling's transaction is asked for, a second after the
// sweep took its clock.
func TestATaskTakenAfterTheSweepReadItsHeldClaimIsToldByATellingOfItsOwn(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	var armed atomic.Bool
	posts := &stalePosts{triggers: map[claim.Token][]string{}}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: posts.note}, staleIdle(worker))
	tellsHeldRefreshes(rig)
	enqueue := rig.s.plan.enqueueDecided
	rig.s.plan.enqueueDecided = func(ctx context.Context, issue string, decide func(context.Context, pgx.Tx, record.Store) (record.OutboxPayload, error)) (bool, error) {
		if armed.CompareAndSwap(true, false) {
			rig.clock.advance(time.Second)
			rig.handle(worker, supervise.RequestDeliver{Claim: rig.tokens[worker], Task: "implement the plan", ID: tellerTask,
				Phase: phase.Implementing, Generation: 1})
		}
		return enqueue(ctx, issue, decide)
	}
	rig.reportsBackgroundWork(worker, "async-job")
	rig.reregistersStale(worker)
	rig.wantPublished(worker, supervise.HoldBackground)
	rig.sweepTells()
	rig.clock.advance(tellerLimit + time.Second)

	armed.Store(true)
	rig.sweepTells()
	if armed.Load() {
		t.Fatal("the sweep never asked for the telling's transaction, so no task arrived between its view and its telling")
	}
	told := rig.tellings()
	if len(told) != 1 || !strings.Contains(told[0].notice.Reason, "No task waits for the refresh.") {
		t.Fatalf("past the limit the outbox holds the tellings %+v, want one that names no task: the claim the sweep read held none", told)
	}
	if p := rig.claimOf(worker).Pending; p == nil || p.ID != tellerTask || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task that arrived during the sweep = %+v, want %s waiting", p, tellerTask)
	}

	rig.clock.advance(tellerLimit + time.Second)
	rig.sweepTells()
	told = rig.tellings()
	if len(told) != 2 || !strings.Contains(told[1].notice.Reason, "Task "+tellerTask+" (implementing) waits for the refresh.") {
		t.Fatalf("once the task had waited past the limit the outbox holds %d tellings %+v, want a second one that names %s", len(told), told, tellerTask)
	}
}
