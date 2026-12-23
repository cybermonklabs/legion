package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func issueAndWalkOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (record.Issue, Walk) {
	t.Helper()
	return issueOf(t, pool, engine, key), walkOf(t, pool, engine, key)
}

func TestAFailedStepReturnsToThePlaceItNames(t *testing.T) {
	t.Parallel()
	types := map[string]string{"checker": "testing", "linter": "review", "critic": "review"}
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 4, types, "implementer", "checker", "linter", "critic")

	move(t, pool, engine, root.Key, TriggerStepFailed, stepPlace(3), record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
}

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

func TestAFailWhereTheTaskStandsAtNoPlaceOfItsPhaseIsAnError(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}}
	w := Walk{Stored: true, Task: "a", Steps: steps, Line: record.Line(steps, true), Merges: true}
	_, stops, err := w.returnOf("LEGION-208", phase.Testing, TriggerTesterFailed, record.TaskPlace{}, Row{}, Snapshot{})
	if err == nil || stops {
		t.Fatalf("the return of a missing testing place = stop %t, %v; want an error and no stop", stops, err)
	}
}

func TestAReturnToTheSecondOfTwoStepsOfStepStartsItsRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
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

func rolesOf(notices []record.Notice) []claim.Role {
	roles := make([]claim.Role, len(notices))
	for i, notice := range notices {
		roles[i] = notice.Role
	}
	return roles
}
