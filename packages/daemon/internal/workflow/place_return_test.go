package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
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

// A failed step with no step of the type implementation before it stops its task, and the stop
// names the step that failed by where it stands: in `critic linter implementer` the linter at
// step 2 fails, and the critic at step 1, of the type review, cannot take the work back, so task a
// stops naming step 2 (linter), the issue is held from step for the stopped task, and the owner is
// told once, in a notice that names the linter. The critic itself, at step 1, has no step before
// it at all, so the table holds no row of its fail, and its fail stops the task the same way.
func TestAStepWithNoImplementationBeforeItStopsNamingItsPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   int
		role claim.Role
	}{{"the linter at step 2", 2, "linter"}, {"the critic at step 1", 1, "critic"}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Step)
			seedStepsAt(t, pool, root.Key, root.Generation, tc.at, map[string]string{"critic": "review", "linter": "testing"}, "critic", "linter", "implementer")

			move(t, pool, engine, root.Key, TriggerStepFailed, record.TaskPlace{}, record.PhaseRow{})

			why := fmt.Sprintf("step %d (%s) failed and no earlier step of the type implementation can take the work", tc.at, tc.role)
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why || task.Place != stepPlace(tc.at) {
				t.Fatalf("task a of %s = %s at %+v stopped with %q, want stopped at step %d with %q", root.Key, task.State, task.Place, task.StoppedReason, tc.at, why)
			}
			want := &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped, Since: new(stepClock)}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, want) {
				t.Fatalf("%s stands in %s with hold %+v, want held %+v", root.Key, issue.Phase, issue.Hold, want)
			}
			if roles := rolesOf(noticesOf(t, pool, root.Key, "task-stopped")); !reflect.DeepEqual(roles, []claim.Role{tc.role}) {
				t.Fatalf("the task-stopped notices name %v, want the %s once", roles, tc.role)
			}
		})
	}
}

// A fail of a step its task does not stand at is an error, not a stop: LEGION-208 stands in
// testing while the task of its plan `implementer reviewer`, whose line holds no testing, waits at
// no act, so no place of the line is where the tester's step stands (Walk.placeIn). The tester's
// fail that names no step finds no row of the walk's table, and returnOf answers that the line
// holds no such return; it does not read the miss as a step with no step before it, which would
// stop the task at no step (stopUnreturned).
func TestAFailWhereTheTaskStandsAtNoPlaceOfItsPhaseIsAnError(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")

	err := tryInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		pr, err := engine.store.PullRequest(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, *issue)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	})
	const want = "return the work of LEGION-208 from testing, where task a stands at {Kind: Position:0}: its line [implementing reviewing retro merging] holds no such return"
	if err == nil || err.Error() != want {
		t.Fatalf("the tester's fail of %s in testing on `implementer reviewer` = %v, want the error %q", root.Key, err, want)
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
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Reviewing)
	seedTreeLifecycle(t, pool, waiting.Key)
	seedStepsAt(t, pool, waiting.Key, waiting.Generation, 4, map[string]string{"checker": "testing", "linter": "testing"},
		"checker", "implementer", "linter", "reviewer")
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
	if got := issueOf(t, pool, engine, waiting.Key).WorkerAt(phase.Step); got != "linter" {
		t.Fatalf("the running role = %q, want linter", got)
	}
	linters := roleStartsOf(t, pool, waiting.Key, "linter")
	if len(linters) != 1 || linters[0].Phase != phase.Step {
		t.Fatalf("the linter's starts = %+v, want one of step", linters)
	}
	if returned := readTaskOf(t, linters[0].Task); returned.fields["phase"] != string(phase.Step) || returned.fields["held_start"] != string(phase.Reviewing) {
		t.Fatalf("the linter's task names %v, want it to start step in place of the start of reviewing it held (phase step, held_start reviewing)", returned.fields)
	}
	for _, role := range []claim.Role{"checker", claim.RoleReviewer} {
		if starts := roleStartsOf(t, pool, waiting.Key, role); len(starts) != 0 {
			t.Fatalf("the return started the %s %+v, want never", role, starts)
		}
	}
	if got := handoffOf(roleRowOf(t, pool, engine, waiting.Key, "linter")); got != (phaseHandoff{}) {
		t.Fatalf("the linter's handoff after the return = %+v, want it cleared", got)
	}
	if told := noticesOfKind(t, pool, waiting.Key, texts.AwaitingChildren); len(told) != 0 {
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
