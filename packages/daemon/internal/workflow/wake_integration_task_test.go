package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// What a failed CI settlement at the head of a task that implements nothing does today, observed
// and not changed (INFRA-3570, Main's decision of 2026-12-16 for Part B: build no new wake; the
// engine's settlement wake, wakeOnSettlement and settlementWakeRoles in wake.go, already wakes the
// worker of each running step of the task whose branch the pull request is on, with the failing
// checks). The rig is booted as the daemon boots it (newWakeRigOn: the engine over the project's
// pod records, the issue's pull request sjawhar/legion#42 open at head1) and the settlement is a
// real fact applied through the engine.
//
// The plan: f, `tester`, which needs nothing and implements nothing, runs its tester on the
// issue's own branch, whose pull request is #42; d, `implementer`, the task that merges, needs f and
// waits. f's tester claim is released, as an idle release leaves it. A settlement of head1 that
// fails the check `build` wakes f's released tester once, with the wake kind of a CI settlement,
// and the woken task names the head and the failing check. This is what the case observed on the
// first run, and it asserts it: one start row of the tester, its wake kind pods.WakeChecks, its
// task ending "The wake is a CI settlement on your pull request's head: head1 failed build. Read the
// checks before you decide …". Its control: with no released claim of f's tester seeded, nothing is
// woken and the case fails ("supervise start rows = [], want the one wake of LEGION-208's tester"),
// so the case reads the wake and not a row some other path wrote.
func TestAFailedSettlementAtAnIntegrationTasksHeadWakesItsTester(t *testing.T) {
	t.Parallel()
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, "LEGION-208", wakeIssueGeneration,
			planTask{id: "f", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"f"}, state: record.TaskWaiting})
	})
	seedTaskBranch(t, rig.pool, "LEGION-208", "f", "legion/LEGION-208")
	seedTaskBranch(t, rig.pool, "LEGION-208", "d", "legion/LEGION-208.d")
	seedReleasedClaim(t, rig.pool, claim.RoleTester, "session-tester")

	rig.apply("settled", settlement("head1", "build"))

	start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleTester, pods.WakeChecks, "head1", "build")
	t.Logf("the woken tester's task: %q", start.Task)
}
