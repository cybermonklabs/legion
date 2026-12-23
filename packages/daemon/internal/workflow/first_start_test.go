package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnAttestersFirstStartIsAStartNotARejoin(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin || c.Counts.Pass != 0 ||
		c.WaitedStart.StartMovedBack || strings.Contains(c.WaitedStart.StartReason, "corrected joined inputs") {
		t.Fatalf("C after A passed = %+v; want it at its first step waiting for its join, no pass counted, not moved back, "+
			"and no rejoin's reason", c)
	}
	for _, start := range startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c") {
		if strings.Contains(start.Task, "corrected joined inputs") {
			t.Fatalf("C's first start is a rejoin's: %+v", start)
		}
	}
}
