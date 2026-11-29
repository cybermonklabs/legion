package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ownerStepAgain moves key's work, back at step 1 after the owner's step returned it, on to the
// owner's step 2 again at newHead: the implementer pushes newHead and completes, as it does before
// a later review round, which is told the commit the round before it read.
func ownerStepAgain(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, newHead string) {
	t.Helper()
	assertWalksAt(t, pool, engine, key, phase.Implementing, stepPlace(1))
	pushTo(t, pool, engine, key, newHead)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
}

// pushTo moves the head of key's pull request #42 to head, as GitHub's synchronize reports it.
func pushTo(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, head string) {
	t.Helper()
	applyFacts(t, pool, engine)("push-"+head, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key, HeadSHA: head})
}

// reviewedHead is the commit role's row of key holds as the one its step's run before read
// (record.PhaseRow.ReviewedHead), which the owner-step of that step's next run names.
func reviewedHead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) string {
	t.Helper()
	return roleRowOf(t, pool, engine, key, role).ReviewedHead
}

// namesReviewed fails the test unless told, an owner-step, holds the line of the commit the step's
// run before read, ` Last reviewed commit: <commit>.`, in its task.
func namesReviewed(t *testing.T, told record.Notice, commit string) {
	t.Helper()
	if line := reviewround.CommitLabel + ": " + commit + "."; !strings.Contains(told.Reason, line) {
		t.Fatalf("the owner-step's task is %q, want it to hold %q", told.Reason, line)
	}
}

// reportedCommit is the commit the implementer's report names on the rows below, spelled as a
// head is: the commit the owner's step is given to read.
const reportedCommit = "5555555555555555555555555555555555555555"

// A review step the owner does is told, at its next run, the commit its run before read, as a
// reviewer's later round is told the commit the round before it read: the line ` Last reviewed
// commit: X.` stands in the task of the step's second owner-step.
//
//   - reviewer:owner: the commit its complete_step fail named.
//   - acceptance:owner, its fail by complete_step: the commit the report named (the route passes it
//     on its move back), though the pull request's head moved to Y before the report.
//   - The default acceptance of a run with no plan rows, its fail by complete_step (step 5): the
//     commit the report named.
//   - acceptance:owner, the owner's direct request_backward_move with no complete_step, after a push
//     moved the head to Y: the commit the implementer reported, which the acceptance's task named
//     (`Handoff commit: X.`), not the head at the move.
//   - critic:owner, a review role the plan defines whose step runs as step: the commit its
//     complete_step fail named, and the fail counts no review round.
//   - tester:owner, a step of another type, names no commit read.
//
// The controls: the reviewed commit cleared between the two runs fails each row that names one;
// ownersAcceptance dropping the reported commit fails the plan row (the next owner-step names Y,
// by the direct move's rule, or none); a record of the reviewed commit that returns where the run
// has no plan rows fails the default acceptance's row; a direct move that records the pull
// request's head fails the direct move's row (it names Y); a fail of critic:owner that counts a
// round fails that row on the count.
func TestAReviewStepOfTheOwnerGetsTheCommitItsRunBeforeRead(t *testing.T) {
	t.Parallel()
	t.Run("reviewer:owner", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := ownerAtReviewStep(t, pool, engine)
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleReviewer); got != "" {
			t.Fatalf("the reviewer's row before the owner's first run ended holds %q, want no commit read", got)
		}
		if result := applyFacts(t, pool, engine)("fail", ownersReview(t, pool, engine, root.Key, "fail", 1)); result.Refusal != nil {
			t.Fatalf("the owner's fail was refused: %+v", result.Refusal)
		}
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of step 2", told)
		}
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleReviewer); got != ownersReviewCommit {
			t.Fatalf("the reviewer's row at the second run holds %q, want %q, the commit the owner's fail named", got, ownersReviewCommit)
		}
		namesReviewed(t, told[1], ownersReviewCommit)
	})

	t.Run("acceptance:owner, its fail by complete_step after a push", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner")
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleAcceptance); got != "" {
			t.Fatalf("the acceptance's row at its first run holds %q, want no commit read", got)
		}
		pushTo(t, pool, engine, root.Key, "head-y")
		fail := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the migration is not tested")
		fail.ReturnTo, fail.Commit = 1, reportedCommit
		if result := applyFacts(t, pool, engine)("owner-fails", fail); result.Refusal != nil {
			t.Fatalf("the owner's fail was refused: %+v", result.Refusal)
		}
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 || told[1].Role != claim.RoleAcceptance {
			t.Fatalf("the owner was told %+v, want two owner-steps of the acceptance", told)
		}
		namesReviewed(t, told[1], reportedCommit)
	})

	t.Run("the default acceptance of a run with no plan rows, its fail by complete_step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		if got := issueAt(t, pool, root.Key); got != phase.Accepting {
			t.Fatalf("%s stands at %s after the approval, want accepting", root.Key, got)
		}
		pushTo(t, pool, engine, root.Key, "head-y")
		fail := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the migration is not tested")
		fail.Commit = reportedCommit
		if result := applyFacts(t, pool, engine)("owner-fails", fail); result.Refusal != nil {
			t.Fatalf("the owner's fail was refused: %+v", result.Refusal)
		}
		for _, trigger := range []TriggerKind{TriggerImplementationReady, TriggerTesterPassed, TriggerReviewApproved} {
			move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
		}
		if got := issueAt(t, pool, root.Key); got != phase.Accepting {
			t.Fatalf("%s stands at %s after the work came back, want accepting", root.Key, got)
		}
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of the default acceptance", told)
		}
		namesReviewed(t, told[1], reportedCommit)
	})

	t.Run("acceptance:owner, the owner's direct move after a push", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner")
		reported := record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: reportedCommit,
			Verdict: "", Summary: "implemented"}
		seedPhase(t, pool, reported)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, reported)
		first := ownerSteps(t, pool, root.Key)
		if len(first) != 1 || !strings.Contains(first[0].Reason, "Handoff commit: "+reportedCommit+".") {
			t.Fatalf("the acceptance's first owner-step = %+v, want one naming the implementer's commit: this case proves nothing", first)
		}
		pushTo(t, pool, engine, root.Key, "head-y")
		if result := applyFacts(t, pool, engine)("move-back", rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the migration is not tested")); result.Refusal != nil {
			t.Fatalf("the owner's move back was refused: %+v", result.Refusal)
		}
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 || told[1].Role != claim.RoleAcceptance {
			t.Fatalf("the owner was told %+v, want two owner-steps of the acceptance", told)
		}
		namesReviewed(t, told[1], reportedCommit)
	})

	t.Run("critic:owner, a review role the plan defines", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"critic": plan.TypeReview}, "implementer", "critic:owner")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MoveTask(t.Context(), tx, root.Key, root.Generation, "a", stepPlace(1), record.TaskRunning)
		})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		fail := ownersReport(root.Key, claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), "critic", 2, "")
		fail.Verdict, fail.ReturnTo, fail.Commit, fail.HandoffVersion = "fail", 1, ownersReviewCommit, 0
		fail.Entry = roleRowOf(t, pool, engine, root.Key, "critic").Entry
		if result := applyFacts(t, pool, engine)("fail", fail); result.Refusal != nil {
			t.Fatalf("the owner's fail of the critic's step was refused: %+v", result.Refusal)
		}
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of step 2", told)
		}
		namesReviewed(t, told[1], ownersReviewCommit)
		if rounds := taskCounts(t, pool, engine, root.Key, root.Generation).Rounds; rounds != 0 {
			t.Fatalf("task a counts %d review rounds after the owner's fail of its critic step, want 0", rounds)
		}
	})

	t.Run("tester:owner", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester:owner")
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		fail := ownersReport(root.Key, claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), claim.RoleTester, 2, "test-1")
		fail.Verdict, fail.ReturnTo, fail.Commit = "fail", 1, ownersReviewCommit
		fail.Entry = roleRowOf(t, pool, engine, root.Key, claim.RoleTester).Entry
		if result := applyFacts(t, pool, engine)("fail", fail); result.Refusal != nil {
			t.Fatalf("the owner's test fail was refused: %+v", result.Refusal)
		}
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		if told := ownerSteps(t, pool, root.Key); len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of the tester's step", told)
		}
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleTester); got != "" {
			t.Fatalf("the tester's row at the second run holds %q, want no commit read: the step reviews nothing", got)
		}
	})
}
