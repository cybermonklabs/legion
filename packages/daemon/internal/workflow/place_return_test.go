package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// issueAndWalkOf is key as the store holds it now and the walk of its run.
func issueAndWalkOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (record.Issue, Walk) {
	t.Helper()
	return issueOf(t, pool, engine, key), walkOf(t, pool, engine, key)
}

// A failed step is judged by where it stands, not by the first place of its phase: in
// `implementer checker linter critic` three steps run as step, and the critic at step 4 may
// name step 3, which the fail then returns the work to, while step 4 itself is not before the
// step that failed. In `implementer checker linter`, the linter at step 3 may name step 2.
func TestAFailedStepReturnsToThePlaceItNames(t *testing.T) {
	t.Parallel()
	types := map[string]string{"checker": "testing", "linter": "review", "critic": "review"}

	t.Run("the critic at step 4", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 4, types, "implementer", "checker", "linter", "critic")

		issue, w := issueAndWalkOf(t, pool, engine, root.Key)
		from := standingIn(issue.Phase)
		got, why := returnStep(issue, w, from, 3, failReport)
		if why != "" || got != stepPlace(3) {
			t.Fatalf("returnStep(3) at step 4 = %+v, %q; want step 3 and no refusal", got, why)
		}
		const refusal = "returnTo is 4, and step 4 (critic) of task a of LEGION-208 is not before step 4 (critic), the step that failed; " +
			"send the fail again naming an earlier step, or without returnTo; this report moved nothing"
		if got, why := returnStep(issue, w, from, 4, failReport); why != refusal || got != (record.TaskPlace{}) {
			t.Fatalf("returnStep(4) at step 4 = %+v, %q; want the refusal %q", got, why, refusal)
		}

		move(t, pool, engine, root.Key, TriggerStepFailed, stepPlace(3), record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
	})

	t.Run("the linter at step 3", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 3, types, "implementer", "checker", "linter")

		issue, w := issueAndWalkOf(t, pool, engine, root.Key)
		if got, why := returnStep(issue, w, standingIn(issue.Phase), 2, failReport); why != "" || got != stepPlace(2) {
			t.Fatalf("returnStep(2) at step 3 = %+v, %q; want step 2 and no refusal", got, why)
		}
	})
}

// A failed step with no step of the type implementation before it runs again itself, at its own
// place, as one return of its task (R7): in `critic linter implementer` the linter at step 2
// fails, and the critic at step 1, of the type review, cannot take the work back, so the linter
// is started again at step 2, the issue stays at step with no hold, and the task's pass rises by
// one. The critic itself, at step 1, has no step before it at all, so the table holds no row of its
// fail, and its fail runs it again the same way. The run predates task attestations, so neither
// step attests its own task, which would let the task go on instead
// (TestAFailedStepThatAttestsItsOwnTaskWithNoImplementationBeforeItGoesOn).
func TestAStepWithNoImplementationBeforeItRunsAgainAtItsPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   int
		role claim.Role
	}{{"the linter at step 2", 2, "linter"}, {"the critic at step 1", 1, "critic"}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Step)
			seedStepsAt(t, pool, root.Key, root.Generation, tc.at, map[string]string{"critic": "review", "linter": "testing"}, "critic", "linter", "implementer")
			before := taskOf(t, pool, engine, root.Key).Counts

			move(t, pool, engine, root.Key, TriggerStepFailed, record.TaskPlace{}, record.PhaseRow{})

			task := taskOf(t, pool, engine, root.Key)
			if task.State != record.TaskRunning || task.Place != stepPlace(tc.at) || task.Counts.Pass != before.Pass+1 {
				t.Fatalf("task a of %s = %s at %+v with counts %+v (before %+v), want running at step %d with its pass raised by one",
					root.Key, task.State, task.Place, task.Counts, before, tc.at)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Step || issue.Hold != nil {
				t.Fatalf("%s stands in %s with hold %+v, want step with no hold", root.Key, issue.Phase, issue.Hold)
			}
			if starts := roleStartsOf(t, pool, root.Key, tc.role); len(starts) != 1 || starts[0].Phase != phase.Step {
				t.Fatalf("the starts of the %s = %+v, want one, of step", tc.role, starts)
			}
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
				t.Fatalf("the implementer's starts = %+v, want none: no step before the %s takes the work", starts, tc.role)
			}
		})
	}
}

// A missing place of the failed phase is an error: every failed step has somewhere to go, an
// earlier step of the type implementation, the step itself, or the next step for a step that
// attests its own task (Walk.returnTarget, transitionReporting). This direct
// input exercises returnOf's guard without an inconsistent seed.
func TestAFailWhereTheTaskStandsAtNoPlaceOfItsPhaseIsAnError(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}}
	w := Walk{Stored: true, Task: "a", Steps: steps, Line: record.Line(steps, true), Merges: true}
	if _, unreturned, err := w.returnOf("LEGION-208", phase.Testing, TriggerTesterFailed, record.TaskPlace{}, Row{}, Snapshot{}); err == nil || unreturned {
		t.Fatalf("the return of a missing testing place = unreturned %t, %v; want an error, and no step read as one no step can take the work of", unreturned, err)
	}
}

// A held reviewing that comes back past the implementer's step on an open pull request starts the
// first step after it, at its place and under the role the plan names there: in `checker
// implementer linter reviewer` two steps of roles the deployment defines run as step, the
// checker's at step 1 and the linter's at step 3. LEGION-208 waits in awaiting_children holding
// the start of reviewing, its task at step 4, and the linter's row still holds the handoff of its
// last run. The return takes the task to step 3 with the linter running, starts the linter once,
// on a task that names the start it held, and clears the linter's handoff; it starts neither the
// checker, the first place that runs as step, nor the reviewer, and tells the architect of no wait
// on its sign_off.
func TestAReturnToTheSecondOfTwoStepsOfStepStartsItsRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	waiting := cwSeedWaitingOn(t, pool, cwParent, phase.Reviewing, func() {
		seedStepsAt(t, pool, cwParent, 1, 4, map[string]string{"checker": "testing", "linter": "testing"},
			"checker", "implementer", "linter", "reviewer")
	})
	seedTreeLifecycle(t, pool, waiting.Key)
	seedPhase(t, pool, record.PhaseRow{Issue: waiting.Key, Role: "linter", Claim: "linter-claim", HandoffCommit: "head", Verdict: "pass",
		Summary: "Linted."})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, waiting.Key)
		if err != nil {
			return err
		}
		return engine.ReturnFromChildren(ctx, tx, *issue)
	})

	assertWalksAt(t, pool, engine, waiting.Key, phase.Step, stepPlace(3))
	if got := workerAt(t, pool, engine, waiting.Key, phase.Step); got != "linter" {
		t.Fatalf("the running role = %q, want linter", got)
	}
	linters := roleStartsOf(t, pool, waiting.Key, "linter")
	if len(linters) != 1 || linters[0].Phase != phase.Step {
		t.Fatalf("the linter's starts = %+v, want one of step", linters)
	}
	if want := "and starts the linter's step in place of the start of reviewing it held"; !strings.Contains(linters[0].Task, want) {
		t.Fatalf("the linter's task %q does not say %q", linters[0].Task, want)
	}
	for _, role := range []claim.Role{"checker", claim.RoleReviewer} {
		if starts := roleStartsOf(t, pool, waiting.Key, role); len(starts) != 0 {
			t.Fatalf("the return started the %s %+v, want never", role, starts)
		}
	}
	if got := handoffOf(roleRowOf(t, pool, engine, waiting.Key, "linter")); got != (phaseHandoff{}) {
		t.Fatalf("the linter's handoff after the return = %+v, want it cleared", got)
	}
	if told := noticesOfKind(t, pool, waiting.Key, AwaitingChildrenNoticeKind); len(told) != 0 {
		t.Fatalf("the awaiting-children notices = %+v, want none: the return started the linter", told)
	}
}

// rolesOf is the role each notice names, in order.
func rolesOf(notices []record.Notice) []claim.Role {
	roles := make([]claim.Role, len(notices))
	for i, notice := range notices {
		roles[i] = notice.Role
	}
	return roles
}
