package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A phase worker whose claim fails at every start, each failure after the outbox handed the claim
// its restarted task, is restarted by the workflow only until launch_failure_limit (3) of those
// failures fall within the hour at that run of its step: supervise's retry zeroes the claim's
// budgets and the agent's ready empties its hour of failed launches, so only the workflow core's
// own count of the lost workers (State.LostWorkers) bounds it. The test fails the claim
// launchFailureLimit+3 times, each a new attempt, and counts the starts the workflow queues in
// answer. Its control is the first failure, which the workflow restarts. (Review11263Deep's probe
// of cybermonklabs/legion#11263.)
func TestAWorkerFailingAtEveryStartStopsAtTheLaunchFailureLimit(t *testing.T) {
	t.Parallel()
	const launchFailureLimit = 3
	engine := returnEngine()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	// deliver finishes each start row of the implementer as the outbox does once the claim has its
	// task (the row deleted, the core told its owed effect was delivered), and answers how many it
	// finished.
	deliver := func() int {
		t.Helper()
		n := 0
		for _, row := range issueOutboxOf(t, pool, root.Key, "supervise") {
			request := decodeSupervise(t, row)
			if request.Op != "start" || request.Role != claim.RoleImplementer {
				continue
			}
			n++
			id, owed := row.id, request.OwedEffect
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "delete from outbox where id = $1", id); err != nil {
					return err
				}
				return engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: root.Key, ID: id, OwedEffect: owed})
			})
		}
		return n
	}
	// The move into implementing queued the implementer's start, which the test sees and delivers.
	if n := deliver(); n != 1 {
		t.Fatalf("premise: the move into implementing queued %d starts of the implementer, want one", n)
	}
	var restarts []int
	toldAtBound := -1
	for attempt := 1; attempt <= launchFailureLimit+3; attempt++ {
		applyFacts(t, pool, engine)(fmt.Sprintf("implementer-failed-%d", attempt),
			intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut, StartRow: int64(1000 + attempt)})
		if deliver() > 0 {
			restarts = append(restarts, attempt)
		}
		if attempt == launchFailureLimit {
			toldAtBound = len(noticesOfKind(t, pool, root.Key, "worker-restarts-stopped"))
		}
	}
	if len(restarts) == 0 || restarts[0] != 1 {
		t.Fatalf("the control: the first failure of the implementer was restarted %v, want restarted at failure 1", restarts)
	}
	if len(restarts) != launchFailureLimit-1 {
		t.Fatalf("the workflow restarted a worker that failed at every start after failures %v, want after the first %d only: the %dth failure within the hour stops the restarts",
			restarts, launchFailureLimit-1, launchFailureLimit)
	}
	if toldAtBound != 1 {
		t.Fatalf("at the %dth failure the architect was told the restarts stopped %d times, want once", launchFailureLimit, toldAtBound)
	}
}
