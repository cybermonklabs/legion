package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// When A passes, C starts its first step with A's commit pinned. The settle must not
// treat this as a restart: it counts no new attempt or pass and sends no restart reason.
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
	if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.Counts.Pass != 0 ||
		c.JoinAttempt != 0 || c.JoinedInputs["a"] != "head-a" {
		t.Fatalf("C after A passed = %+v; want its first step reading head-a, no wait, no restart attempt or pass counted", c)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c"); len(starts) != 1 ||
		strings.Contains(starts[0].Task, "Check that the recorded pull request's head contains every pinned input commit.") {
		t.Fatalf("C's first starts = %+v, want one fresh start and no restart instructions", starts)
	}
}
