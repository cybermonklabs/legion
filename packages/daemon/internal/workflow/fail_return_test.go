package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed step whose report names no step and that has no step of the type implementation
// before it runs again itself (R7 of the amendment, dispatch://INFRA-3570/comment/cc4ed4c8-6817-4d74-9144-2e779edfc585):
// its agent is started again with its report, and the rerun counts no pass, no round and no move
// pair and tells no owner; the prompt carries the limit
// (dispatch://INFRA-3570/comment/c8416581-2cac-492c-85ef-d7502c095c32). In `critic implementer`, the
// critic's fail leaves the task at the critic's step, running, starts the critic once more with
// its report and not the implementer, and the critic's step record says failed, returned to step
// 1. Three such fails leave every count at zero and send no pr-blocked notice, though the critic's
// type is review and review_round_cap is 3. In `tester implementer`, the tester's fail starts the
// tester again, its counts at zero.
//
// The faults it catches are a failed step with no step to return to that its task leaves standing
// where no agent works it (its control: Walk.returnTarget answering no place for a step with no
// step of the type implementation before it, under which no start of the critic is written), and
// a rerun counted as a return (its control: Walk.reruns answering false, under which the counts
// rise and the third fail tells the owner).
func TestAFailedStepWithNoImplementationBeforeItRunsAgainItself(t *testing.T) {
	t.Parallel()
	t.Run("a step of a role the deployment defines, of the type review", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"critic": "review"}, "critic", "implementer")
		const report = "The design misses the rollback."

		stepVerdict(t, pool, engine, root.Key, "critic", "fail", report)

		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
		starts := roleStartsOf(t, pool, root.Key, "critic")
		if len(starts) != 1 || !strings.Contains(starts[0].Task, report) {
			t.Fatalf("the critic's starts = %+v, want one whose task holds its report %q", starts, report)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the implementer's starts = %+v, want none: no step of the type implementation stands before the critic", starts)
		}
		if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 0 || counts.Rounds != 0 || len(counts.BackwardMoves) != 0 {
			t.Fatalf("the task counts %+v, want none: a rerun counts nothing", counts)
		}
		if end := lastEndOfStep(t, pool, root.Key, 1); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 1 {
			t.Fatalf("the critic's step record = %+v (result %q), want failed and returned to step 1", end, resultOf(end))
		}

		stepVerdict(t, pool, engine, root.Key, "critic", "fail", report+" Again.")
		stepVerdict(t, pool, engine, root.Key, "critic", "fail", report+" Still.")
		if blocked := noticesOf(t, pool, root.Key, "pr-blocked"); len(blocked) != 0 {
			t.Fatalf("the pr-blocked notices = %+v, want none: a rerun tells no owner", blocked)
		}
		if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 0 || counts.Rounds != 0 {
			t.Fatalf("the task counts after three reruns %+v, want none", counts)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	})

	t.Run("Legion's tester before the implementer", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "tester", "implementer")

		if result := applyFacts(t, pool, engine)("tester-fail", failedTest(t, root.Key, 0, "test-1")); result.Refusal != nil {
			t.Fatalf("the tester's fail was refused: %+v", result.Refusal)
		}

		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(1))
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 || !strings.Contains(starts[0].Task, "Tester's verdict: fail.") {
			t.Fatalf("the tester's starts = %+v, want one whose task holds its own fail", starts)
		}
		if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 0 || counts.Rounds != 0 {
			t.Fatalf("the task counts %+v, want none: a rerun counts nothing", counts)
		}
	})
}

// A step that attests the tasks its task needs, whose run attests none of them, has no work to
// return when it fails: its run is of the rules before task attestation (record.RunRetro.TaskAttestations
// false, which migratedPool's runs take), so its report names no input. Its fail records a defect
// of the issue, as report_defect records one, which the issue's next change carries (R22 of the
// amendment, dispatch://INFRA-3570/comment/cc4ed4c8-6817-4d74-9144-2e779edfc585), and its step
// counts as passed: task b, `tester` needing a, which is done, moves on from its tester's step to
// its owner's retro, its tester is started nothing, and the tester's step record ends passed, with
// the defect carrying what failed.
//
// The fault it catches is an attesting step's fail that leaves its task standing at that step (its
// control: the defect's path left out of transition, under which task b stands at its tester's
// step and no defect is recorded).
func TestAFailOfAnAttestingStepWhoseRunAttestsNoTaskRecordsADefect(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	testerBefore := len(roleStartsOf(t, pool, root.Key, claim.RoleTester))

	taskMovesRaw(t, pool, engine, root.Key, "b", TriggerTesterFailed, "the widget does not render")

	if b := tasksOf(t, pool, engine, root.Key)["b"]; b.Place.Kind == record.PlaceStep {
		t.Fatalf("task b is %s at %+v, want it past its tester's step: the fail counts as the step's pass", b.State, b.Place)
	}
	if got := len(roleStartsOf(t, pool, root.Key, claim.RoleTester)); got != testerBefore {
		t.Fatalf("the fail wrote %d starts of the tester, want none", got-testerBefore)
	}
	var open []record.Defect
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = engine.store.OpenDefects(ctx, tx, root.Key)
		return err
	})
	if len(open) != 1 || open[0].Kind != record.DefectKindDefect || open[0].Generation != root.Generation || open[0].Role != claim.RoleTester ||
		!strings.Contains(open[0].Text, "task b") || !strings.Contains(open[0].Text, "step 1 (tester)") {
		t.Fatalf("the open defects of %s = %+v, want one reported defect of generation %d by the tester naming task b and step 1 (tester)", root.Key, open, root.Generation)
	}
	if end := lastEndOfStep(t, pool, root.Key, 1); resultOf(end) != "passed" || end.ReturnedTo != nil {
		t.Fatalf("the tester's step record = %+v (result %q), want passed and returned nowhere", end, resultOf(end))
	}
}
