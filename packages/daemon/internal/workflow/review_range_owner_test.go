package workflow

import (
	"fmt"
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

// The commits the working copy of a task with no pull request stands on in turn, in the rows below
// that name three.
const (
	commitX = "1111111111111111111111111111111111111111"
	commitY = "2222222222222222222222222222222222222222"
	commitZ = "3333333333333333333333333333333333333333"
)

// reportsCommit is role's completion of its step of key with verdict, at commit, with the handoff
// record of version version where role writes one (none where version is 0), as the route hands it
// to the engine: the commit the step reports, which its phases row then holds (HandoffCommit).
func reportsCommit(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, verdict, commit string, version, returnTo int) {
	t.Helper()
	agent, err := claim.AgentToken("legion", key, claim.Agent(role))
	if err != nil {
		t.Fatal(err)
	}
	fact := intake.HandoffComplete{Generation: issueOf(t, pool, engine, key).Generation, Issue: key, Role: role, Claim: workerOr(t, pool, key, role, agent),
		Summary: "reported at " + commit, Commit: commit, Verdict: verdict, ReturnTo: returnTo}
	if version > 0 {
		fact.HandoffRecord, fact.HandoffVersion = fmt.Sprintf("%s-%d", role, version), version
	}
	if result := applyFacts(t, pool, engine)(fmt.Sprintf("%s-%s-%s-%d", role, verdict, commit, version), fact); result.Refusal != nil {
		t.Fatalf("the %s's completion of %s at %s was refused: %+v", role, key, commit, result.Refusal)
	}
}

// takenEnd applies an owner's or an architect's end of key's review step, fact, and fails unless
// it is taken.
func takenEnd(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) {
	t.Helper()
	if result := applyFacts(t, pool, engine)(id, fact); result.Refusal != nil {
		t.Fatalf("%s was refused: %+v", id, result.Refusal)
	}
}

// lastOwnerStep is the newest owner-step key's outbox holds, which must be of role.
func lastOwnerStep(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.Notice {
	t.Helper()
	told := ownerSteps(t, pool, key)
	if len(told) == 0 || told[len(told)-1].Role != role {
		t.Fatalf("the owner-steps of %s = %+v, want the newest of the role %s", key, told, role)
	}
	return told[len(told)-1]
}

// handoffCommitLine is the line ` Handoff commit: <commit>.` of task, a step's task, without its
// leading space: the commit of the report the task hands on, "" where it names none.
func handoffCommitLine(task string) string {
	_, after, ok := strings.Cut(task, "Handoff commit: ")
	if !ok {
		return ""
	}
	commit, _, _ := strings.Cut(after, ".")
	return "Handoff commit: " + commit + "."
}

// noCommitRecorded fails unless the acceptance's row of key holds no reviewed commit and no commit
// of its report: an end refused, or taken from an older caller with none, records nothing.
func noCommitRecorded(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	if row := roleRowOf(t, pool, engine, key, claim.RoleAcceptance); row.ReviewedHead != "" || row.HandoffCommit != "" {
		t.Fatalf("the acceptance's row of %s holds the reviewed commit %q and the commit %q, want neither", key, row.ReviewedHead, row.HandoffCommit)
	}
}

// acceptanceAboveChild is LEGION-209, the child of LEGION-208 at generation 4, at step 1 of the plan
// `acceptance:owner tester`, the owner's acceptance, with no pull request record: the acceptance
// that the architect above, LEGION-208's architect, may end as the owner, LEGION-209's architect,
// does, and no step before which holds a commit.
func acceptanceAboveChild(t *testing.T) (*pgxpool.Pool, *Engine) {
	t.Helper()
	owner := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	tester, err := claim.AgentToken("legion", "LEGION-209", claim.Agent(claim.RoleTester))
	if err != nil {
		t.Fatal(err)
	}
	pool := childStandsAt(t, phase.Accepting, 1, nil, []string{"acceptance:owner", "tester"}, []claim.Token{owner, tester})
	dropPullRequest(t, pool, "LEGION-209")
	return pool, returnEngine()
}

// signOffWith is the sign_off of key by by, on the contract that added `commit` (required),
// naming commit ("" for none).
func signOffWith(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, by claim.Token, commit string, required bool) intake.SignOff {
	t.Helper()
	_, generation, entry := treeArchitectsRead(t, pool, engine, key)
	return intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Commit: commit, Direct: true, CommitRequired: required}
}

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
//   - tester:owner, a step of another type: its second owner-step names no commit read, and its
//     row holds none.
//
// In a task with no pull request, where no head of a pull request can stand in:
//
//   - `tester acceptance:owner`, the tester reporting Z and the owner's complete_step fail naming X
//     with returnTo 1: after the tester reports Y, the acceptance's next owner-step names X, the
//     commit the fail named, not Z, the commit the one source held.
//   - `tester acceptance:owner`, the owner's direct request_backward_move naming no commit: the
//     commit the tester's handoff named, X, which its row holds (the one source).
//   - `tester acceptance:owner reviewer:owner`, three commits: the tester reports X and the owner's
//     complete_step pass of the acceptance names Y, so the reviewer's owner-step is told `Handoff
//     commit: Y.`, not X; the owner's direct move at the reviewer's step records Y, the commit the
//     acceptance's row holds, and after the tester reports Z the reviewer's next run names Y.
//   - `implementer acceptance:owner reviewer:owner`, with a pull request: the same, the implementer
//     reporting X and a push moving the head to Z.
//
// And the commit a caller names where no step before the owner's holds one, on `acceptance:owner
// tester` with no pull request record: the owner's sign_off naming no commit, and the architect
// above's, each on the contract that added `commit`, answer 409 OWNER_COMMIT_REQUIRED and record
// nothing; the architect above's sign_off naming X, and the owner's complete_step pass at X, are
// taken, and after the tester fails at Y with returnTo 1 the acceptance's next owner-step names X;
// and the owner's sign_off naming no commit from an older caller is taken, recording nothing.
//
// The controls: the reviewed commit cleared between the two runs fails each row that names one;
// ownersAcceptance dropping the reported commit fails the plan row (the next owner-step names Y,
// by the direct move's rule, or none); a record of the reviewed commit that returns where the run
// has no plan rows fails the default acceptance's row; a direct move that records the pull
// request's head fails the direct move's row (it names Y); a fail of critic:owner that counts a
// round fails that row on the count; a step of another type whose end records the commit its fail
// names, and whose task names it, fails the tester:owner row; a fail by complete_step that records
// the one source in place of the commit it names fails the `tester acceptance:owner` fail's row (it
// names Z); recordOwnersReview that writes nothing with no pull request fails the direct move's row
// of `tester acceptance:owner`; an owner's end that writes ReviewedHead alone, and accept that hands
// on the step before's own commit, fail the `tester acceptance:owner reviewer:owner` row; accept
// that hands on the acceptance's commit only with no pull request record fails the pull request's
// row; a sign_off naming no commit that is taken where the one source is empty fails the two 409
// rows; and the refusal keyed on the empty source alone fails the older caller's row.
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
		back := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the migration is not tested")
		back.Direct, back.CommitRequired = true, true
		takenEnd(t, pool, engine, "the owner's direct move", back)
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
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of the tester's step", told)
		}
		if label := reviewround.CommitLabel + ": "; strings.Contains(told[1].Reason, label) {
			t.Fatalf("the tester's second owner-step's task is %q, want no %q line: the step reviews nothing", told[1].Reason, label)
		}
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleTester); got != "" {
			t.Fatalf("the tester's row at the second run holds %q, want no commit read: the step reviews nothing", got)
		}
	})

	t.Run("tester acceptance:owner, the owner's complete_step fail at X after the tester's report at Z", func(t *testing.T) {
		t.Parallel()
		pool, engine, key := reportsRoot(t, "tester", "acceptance:owner")
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitZ, 1, 0)
		assertWalksAt(t, pool, engine, key, phase.Accepting, stepPlace(2))
		fail := rootsMoveBack(t, pool, engine, key, phase.Testing, "the migration is not tested")
		fail.ReturnTo, fail.Commit, fail.CommitRequired = 1, commitX, true
		takenEnd(t, pool, engine, "the owner's fail", fail)
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitY, 2, 0)
		namesReviewed(t, lastOwnerStep(t, pool, key, claim.RoleAcceptance), commitX)
	})

	t.Run("tester acceptance:owner, the owner's direct move", func(t *testing.T) {
		t.Parallel()
		pool, engine, key := reportsRoot(t, "tester", "acceptance:owner")
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitX, 1, 0)
		move := rootsMoveBack(t, pool, engine, key, phase.Testing, "the migration is not tested")
		move.Direct, move.CommitRequired = true, true
		takenEnd(t, pool, engine, "the owner's direct move", move)
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitY, 2, 0)
		namesReviewed(t, lastOwnerStep(t, pool, key, claim.RoleAcceptance), commitX)
	})

	t.Run("tester acceptance:owner reviewer:owner, three commits", func(t *testing.T) {
		t.Parallel()
		pool, engine, key := reportsRoot(t, "tester", "acceptance:owner", "reviewer:owner")
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitX, 1, 0)
		pass := rootsSignOff(t, pool, engine, key)
		pass.Commit, pass.Summary, pass.CommitRequired = commitY, "accepted at Y", true
		takenEnd(t, pool, engine, "the owner's pass", pass)
		review := lastOwnerStep(t, pool, key, claim.RoleReviewer)
		if line := handoffCommitLine(review.Reason); line != "Handoff commit: "+commitY+"." {
			t.Errorf("the reviewer's owner-step tells %q, want Handoff commit: %s., the commit the acceptance read, not X", line, commitY)
		}
		move := rootsMoveBack(t, pool, engine, key, phase.Testing, "the review found a gap")
		move.Direct, move.CommitRequired = true, true
		takenEnd(t, pool, engine, "the owner's direct move at the review", move)
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitZ, 2, 0)
		again := rootsSignOff(t, pool, engine, key)
		again.Commit, again.Summary, again.CommitRequired = commitZ, "accepted at Z", true
		takenEnd(t, pool, engine, "the owner's second pass", again)
		namesReviewed(t, lastOwnerStep(t, pool, key, claim.RoleReviewer), commitY)
	})

	t.Run("implementer acceptance:owner reviewer:owner, with a pull request", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner", "reviewer:owner")
		reported := record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: commitX, Summary: "implemented"}
		seedPhase(t, pool, reported)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, reported)
		pass := rootsSignOff(t, pool, engine, root.Key)
		pass.Commit, pass.Summary, pass.CommitRequired = commitY, "accepted at Y", true
		takenEnd(t, pool, engine, "the owner's pass", pass)
		if line := handoffCommitLine(lastOwnerStep(t, pool, root.Key, claim.RoleReviewer).Reason); line != "Handoff commit: "+commitY+"." {
			t.Errorf("the reviewer's owner-step tells %q, want Handoff commit: %s., the commit the acceptance read", line, commitY)
		}
		back := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the review found a gap")
		back.Direct, back.CommitRequired = true, true
		takenEnd(t, pool, engine, "the owner's direct move at the review", back)
		ownerStepAgain(t, pool, engine, root.Key, commitZ)
		again := rootsSignOff(t, pool, engine, root.Key)
		again.Commit, again.Summary, again.CommitRequired = commitZ, "accepted at Z", true
		takenEnd(t, pool, engine, "the owner's second pass", again)
		namesReviewed(t, lastOwnerStep(t, pool, root.Key, claim.RoleReviewer), commitY)
	})

	t.Run("acceptance:owner tester, the owner's sign_off naming no commit", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := acceptingFirst(t, pool, engine, "acceptance:owner", "tester")
		owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
		result := applyFacts(t, pool, engine)("sign-off", signOffWith(t, pool, engine, root.Key, owner, "", true))
		if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "OWNER_COMMIT_REQUIRED" {
			t.Fatalf("the owner's sign_off naming no commit = %+v, want 409 OWNER_COMMIT_REQUIRED", result.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(1))
		noCommitRecorded(t, pool, engine, root.Key)
	})

	t.Run("acceptance:owner tester, the architect above's sign_off naming no commit", func(t *testing.T) {
		t.Parallel()
		pool, engine := acceptanceAboveChild(t)
		above := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
		result := applyFacts(t, pool, engine)("sign-off", signOffWith(t, pool, engine, "LEGION-209", above, "", true))
		if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "OWNER_COMMIT_REQUIRED" {
			t.Fatalf("the architect above's sign_off naming no commit = %+v, want 409 OWNER_COMMIT_REQUIRED", result.Refusal)
		}
		if got := issueOf(t, pool, engine, "LEGION-209"); got.Phase != phase.Accepting {
			t.Fatalf("LEGION-209 after the refused sign_off stands in %s, want accepting", got.Phase)
		}
		noCommitRecorded(t, pool, engine, "LEGION-209")
	})

	t.Run("acceptance:owner tester, the architect above's sign_off naming X", func(t *testing.T) {
		t.Parallel()
		pool, engine := acceptanceAboveChild(t)
		above := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
		takenEnd(t, pool, engine, "the architect above's sign_off", signOffWith(t, pool, engine, "LEGION-209", above, commitX, true))
		reportsCommit(t, pool, engine, "LEGION-209", claim.RoleTester, "fail", commitY, 1, 1)
		namesReviewed(t, lastOwnerStep(t, pool, "LEGION-209", claim.RoleAcceptance), commitX)
	})

	t.Run("acceptance:owner tester, the owner's complete_step pass at X", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := acceptingFirst(t, pool, engine, "acceptance:owner", "tester")
		pass := rootsSignOff(t, pool, engine, root.Key)
		pass.Commit, pass.Summary, pass.CommitRequired = commitX, "accepted at X", true
		takenEnd(t, pool, engine, "the owner's pass", pass)
		reportsCommit(t, pool, engine, root.Key, claim.RoleTester, "fail", commitY, 1, 1)
		namesReviewed(t, lastOwnerStep(t, pool, root.Key, claim.RoleAcceptance), commitX)
	})

	t.Run("acceptance:owner tester, an older caller's sign_off naming no commit", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := acceptingFirst(t, pool, engine, "acceptance:owner", "tester")
		owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
		takenEnd(t, pool, engine, "the older caller's sign_off", signOffWith(t, pool, engine, root.Key, owner, "", false))
		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		noCommitRecorded(t, pool, engine, root.Key)
	})
}
