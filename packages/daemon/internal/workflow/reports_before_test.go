package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// holdsOnce fails the test unless the reviewer's task holds each of lines exactly once.
func holdsOnce(t *testing.T, task string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if n := strings.Count(task, line); n != 1 {
			t.Fatalf("the reviewer's task holds %q %d times, want once:\n%s", line, n, task)
		}
	}
}

// reportsRoot is LEGION-208 with no pull request record, its plan words seeded as rows, its gate
// opened, under an engine that places its working copy (textEngine) and whose deployment defines
// checker, of the type testing.
func reportsRoot(t *testing.T, words ...string) (*pgxpool.Pool, *Engine, string) {
	t.Helper()
	pool := migratedPool(t)
	engine := withDeployment(textEngine())
	root := stepRoot(t, pool, phase.Admitted)
	removeFeaturePR(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, words...)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	return pool, engine, root.Key
}

// reportsStep applies role's completion of key at its generation 1 with verdict ("" for none),
// summary and the handoff record handoffRecord ("" for none), from the role's own claim, as the
// route hands it to the engine, and fails the test on a refusal: the tester's pass names both a
// verdict and a record.
func reportsStep(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, verdict, summary, handoffRecord string) {
	t.Helper()
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: wakeTokenOf(t, key, role), Summary: summary, Commit: stepHead,
		Verdict: verdict, HandoffRecord: handoffRecord, HandoffVersion: 1}
	if result := applyFacts(t, pool, engine)(string(role)+"-"+verdict+"-"+handoffRecord+"-"+summary, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion of %s was refused: %+v", role, key, result.Refusal)
	}
}

// A step that reads work, in a task with no pull request, reads the report of each step before it
// once: an earlier step that wrote a handoff record by its record (`Step j (<step>) reported: test
// version v.`), and an earlier step whose row holds a verdict and no record by that verdict and its
// summary (`Step j (<step>) reported: pass.` and the summary), whether it is a step of a role the
// deployment defines or the owner's report, which writes its verdict and summary on its step's row
// (recordOwnersReview). The report handed to the task is named once, by the task's own line
// (handedOnce, task). The controls: reportsBefore that names only a step whose row holds a record
// fails the `checker tester reviewer` row, and a pass of the owner's acceptance that writes no
// verdict and summary on its row fails the `acceptance:owner tester reviewer` row.
func TestALaterStepOfATaskWithNoPullRequestIsGivenTheReportsBeforeIt(t *testing.T) {
	t.Parallel()
	const checked = "The schema checks out."
	t.Run("tester reviewer", func(t *testing.T) {
		t.Parallel()
		pool, engine, key := reportsRoot(t, "tester", "reviewer")
		reportsStep(t, pool, engine, key, claim.RoleTester, "pass", "tests pass", "test-1")
		assertWalksAt(t, pool, engine, key, phase.Reviewing, stepPlace(2))
		task := lastStart(t, pool, key, claim.RoleReviewer)
		hasPrefix(t, "reviewer", task, "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.")
		holdsOnce(t, task, " Step 1 (tester) reported: test version 1.")
		lacks(t, "reviewer", task, pullRequestLabel+":")
	})

	t.Run("checker tester reviewer", func(t *testing.T) {
		t.Parallel()
		pool, engine, key := reportsRoot(t, "checker", "tester", "reviewer")
		reportsStep(t, pool, engine, key, "checker", "pass", checked, "")
		reportsStep(t, pool, engine, key, claim.RoleTester, "pass", "tests pass", "test-1")
		assertWalksAt(t, pool, engine, key, phase.Reviewing, stepPlace(3))
		holdsOnce(t, lastStart(t, pool, key, claim.RoleReviewer), " Step 1 (checker) reported: pass. "+checked, " Step 2 (tester) reported: test version 1.")
	})

	t.Run("tester checker reviewer", func(t *testing.T) {
		t.Parallel()
		pool, engine, key := reportsRoot(t, "tester", "checker", "reviewer")
		reportsStep(t, pool, engine, key, claim.RoleTester, "pass", "tests pass", "test-1")
		reportsStep(t, pool, engine, key, "checker", "pass", checked, "")
		assertWalksAt(t, pool, engine, key, phase.Reviewing, stepPlace(3))
		holdsOnce(t, lastStart(t, pool, key, claim.RoleReviewer), " Step 1 (tester) reported: test version 1.", " Step 2 (checker) reported: pass. "+checked)
	})

	t.Run("acceptance:owner tester reviewer", func(t *testing.T) {
		t.Parallel()
		const accepted = "The design reads right."
		pool, engine, key := reportsRoot(t, "acceptance:owner", "tester", "reviewer")
		assertWalksAt(t, pool, engine, key, phase.Accepting, stepPlace(1))
		pass := rootsSignOff(t, pool, engine, key)
		pass.Commit, pass.Summary = stepHead, accepted
		if result := applyFacts(t, pool, engine)("owner-passes", pass); result.Refusal != nil {
			t.Fatalf("the owner's pass of its acceptance was refused: %+v", result.Refusal)
		}
		reportsStep(t, pool, engine, key, claim.RoleTester, "pass", "tests pass", "test-1")
		assertWalksAt(t, pool, engine, key, phase.Reviewing, stepPlace(3))
		holdsOnce(t, lastStart(t, pool, key, claim.RoleReviewer), " Step 1 (acceptance:owner) reported: pass. "+accepted, " Step 2 (tester) reported: test version 1.")
	})
}
