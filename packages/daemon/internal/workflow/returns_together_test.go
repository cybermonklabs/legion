package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type returnWalk struct {
	*attestationFixture
}

func (w *returnWalk) working(task string, at phase.Phase, run record.Run) string {
	w.t.Helper()
	ctx := w.t.Context()
	st, err := testpg.OpenStore(ctx, w.pool.Config().ConnString())
	if err != nil {
		w.t.Fatal(err)
	}
	defer st.Close()
	loc, err := fake.NewRuntime().Spawn(ctx, runtime.SpawnSpec{Claim: run.Claim, Generation: w.issue.Generation})
	if err != nil {
		w.t.Fatal(err)
	}
	session := "session-" + task
	delivery := supervise.Delivery{ID: fmt.Sprintf("turn:%s:%d", task, run.Entry.Entry),
		Phase: at, PlanTask: task, Generation: w.issue.Generation, Entry: run.Entry.Entry, Task: run.Entry.Task,
		QueuedAt: stepClock, DeliveredAt: stepClock, ConfirmedAt: stepClock, Prompted: true, Ran: true}
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: run.Claim, Project: "legion", Tree: w.issue.Tree, Issue: w.issue.Key,
		Role: run.Role, Generation: w.issue.Generation, State: supervise.StateWorking, Locator: &loc, Session: session,
		GivenEntry: run.Entry.Entry, LastTurnStart: stepClock, Pending: &delivery})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := st.PutClaimAndDelivery(ctx, c, delivery); err != nil {
		w.t.Fatal(err)
	}
	return session
}
