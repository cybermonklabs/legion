package workflow

import (
	"fmt"
	"strings"
	"testing"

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
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key, HeadSHA: head})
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

// ownersReviewCommit is the commit the owner's report of its review step names as the one its
// review read. It is spelled as a head is (reviewround.IsHead): a review step's completion writes
// only a commit of that spelling onto its row.
const ownersReviewCommit = "4444444444444444444444444444444444444444"

// The commits the working copy of a task with no pull request stands on in turn, in the rows below
// that name three.
const (
	commitX = "1111111111111111111111111111111111111111"
	commitY = "2222222222222222222222222222222222222222"
	commitZ = "3333333333333333333333333333333333333333"
)

// ownerAtReviewStep is the root LEGION-208 on the plan implementer reviewer:owner, with its open
// pull request #42: the implementer's work is done and the task stands at step 2, the review step
// the owner does, which the move into it told the owner.
func ownerAtReviewStep(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "reviewer:owner")
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	if told := ownerSteps(t, pool, root.Key); len(told) != 1 || told[0].Role != claim.RoleReviewer {
		t.Fatalf("the move into the owner's review step told %+v, want one owner-step of the reviewer's step", told)
	}
	return root
}

// ownersReview is the owner's report of its review step 2 of key's task a, as complete_step applies
// it: verdict, the step returnTo names (0 for none), the commit the review read
// (ownersReviewCommit), and the run and entry its start recorded (ownerReportAt).
func ownersReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, verdict string, returnTo int) intake.HandoffComplete {
	t.Helper()
	owner := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
	fact := ownerReportAt(t, pool, engine, key, owner, claim.RoleReviewer, 2, "review-1")
	fact.Summary, fact.Commit, fact.Verdict, fact.ReturnTo = "The rollback path is unnamed.", ownersReviewCommit, verdict, returnTo
	return fact
}

// reportsCommit is role's completion of its step of key with verdict, at commit, with the handoff
// record of version version where role writes one (none where version is 0), as the route hands it
// to the engine: the commit its report names, which its phases row then holds (HandoffCommit).
// Its worker, generation, task and entry come from the actual stored run (roleEntryOf), not from a
// row that may name the worker of another run.
func reportsCommit(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, verdict, commit string, version, returnTo int) {
	t.Helper()
	run := roleEntryOf(t, pool, engine, key, role)
	fact := intake.HandoffComplete{Issue: key, Task: run.Ref.Task().String(), Generation: run.Ref.Generation(),
		Role: role, Claim: run.Claim, Entry: run.Entry.Entry, Summary: "reported at " + commit, Commit: commit, Verdict: verdict, ReturnTo: returnTo}
	if version > 0 {
		fact.HandoffRecord, fact.HandoffVersion = fmt.Sprintf("%s-%d", role, version), version
	}
	mustTake(t, "the step's completion at "+commit, applyFacts(t, pool, engine)(fmt.Sprintf("%s-%s-%s-%d", role, verdict, commit, version), fact))
}

// takenEnd applies an owner's or an architect's end of a review step, fact, and fails unless it is
// taken.
func takenEnd(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) {
	t.Helper()
	mustTake(t, id, applyFacts(t, pool, engine)(id, fact))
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
// acceptance:owner tester, the owner's acceptance, with no pull request record: the acceptance the
// architect above may end as the owner does, and no step before which holds a commit.
func acceptanceAboveChild(t *testing.T) (*pgxpool.Pool, *Engine) {
	t.Helper()
	owner := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	tester := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	pool := childStandsAt(t, phase.Accepting, 1, nil, []string{"acceptance:owner", "tester"}, []claim.Token{owner, tester})
	dropPullRequest(t, pool, "LEGION-209")
	return pool, returnEngine()
}

// signOffWith is the sign_off of key by by, on the contract that added commit (required), naming
// commit ("" for none). It carries the task and generation of the open run the route read.
func signOffWith(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, by claim.Token, commit string, required bool) intake.SignOff {
	t.Helper()
	_, generation, entry := treeArchitectsRead(t, pool, engine, key)
	return intake.SignOff{Issue: key, Task: entry.Place.Task, By: by, Generation: generation, Entry: entry, Commit: commit, Direct: true, CommitRequired: required}
}

// A review step the owner does is told, at its next run, the commit its run before read, as a
// reviewer's later round is told the commit the round before it read: the line ` Last reviewed
// commit: X.` stands in the task of the step's second owner-step.
//
//   - reviewer:owner: the commit its complete_step fail named.
//   - acceptance:owner, its fail by complete_step: the commit the report named, though a push moved
//     the pull request's head before the report.
//   - The default acceptance: the commit the fail named. The store holds a converted default task
//     for a started default run; the test uses that default task and step 5, not a plan a of its own.
//   - acceptance:owner, a direct move after a push: the nearest earlier reported commit, not the
//     pull request's head at the move.
//   - critic:owner: the commit its fail named, and no review round counted.
//   - tester:owner: no reviewed commit, since it is a step of another type.
//
// With no pull request, the tester's Z never replaces an explicit owner report's X; a direct move
// with no commit records the tester's X; and an acceptance reporting Y hands Y to the following
// owner reviewer, whose direct move records Y and whose next run names it after the tester reports
// Z. The same propagation holds with a pull request and a later push. At an acceptance with no
// earlier commit, both the owner's and an ancestor's calls on the new contract must name it:
// omission refuses OWNER_COMMIT_REQUIRED and writes no evidence, a named X is recorded, and an
// older caller's omitted commit is taken without recording one.
//
// The controls are the original's: clearing ReviewedHead between runs; recording a current PR head
// or an earlier source in place of explicit evidence; counting an owner's review fail as a round;
// writing reviewed history for another step type; recording nothing with no PR; passing an earlier
// step's commit instead of the acceptance's; and requiring commits from older clients. Each is
// asserted separately below. The no-PR reviewer/acceptance/critic rows of the adapted candidate
// remain as additional rows rather than replacing these cases.
func TestAReviewStepOfTheOwnerGetsTheCommitItsRunBeforeRead(t *testing.T) {
	t.Parallel()
	t.Run("reviewer:owner", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := ownerAtReviewStep(t, pool, engine)
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleReviewer); got != "" {
			t.Fatalf("the reviewer's row before the owner's first run ended holds %q, want no commit read", got)
		}
		takenEnd(t, pool, engine, "fail", ownersReview(t, pool, engine, root.Key, "fail", 1))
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
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner")
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleAcceptance); got != "" {
			t.Fatalf("the acceptance's first row holds %q, want no commit read", got)
		}
		pushTo(t, pool, engine, root.Key, "head-y")
		fail := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the migration is not tested")
		fail.ReturnTo, fail.Commit = 1, reportedCommit
		takenEnd(t, pool, engine, "owner-fails", fail)
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 || told[1].Role != claim.RoleAcceptance {
			t.Fatalf("the owner was told %+v, want two owner-steps of the acceptance", told)
		}
		namesReviewed(t, told[1], reportedCommit)
	})
	t.Run("the source-default acceptance, its fail by complete_step", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		// The run's default plan stands at its reviewer's step, as a run that walked there wrote it.
		seedAt(t, pool, root, phase.Reviewing)
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		if got := issueAt(t, pool, root.Key); got != phase.Accepting {
			t.Fatalf("%s stands at %s after the approval, want accepting", root.Key, got)
		}
		// The approval opened the owner's run of the default acceptance, step 5 of the task default,
		// under its claim; the source default's acceptance raises no worker's entry, so its run is
		// read where its place is (featureRun), not by an entry.
		before := featureRun(t, pool, engine, root.Key, plan.DefaultTask, 5)
		if before.Ref.Task().String() != plan.DefaultTask || before.Ref.Position() != 5 || before.Mark != record.RunOpen {
			t.Fatalf("the default acceptance run = %+v, want default step 5 open", before)
		}
		pushTo(t, pool, engine, root.Key, "head-y")
		fail := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the migration is not tested")
		fail.Commit = reportedCommit
		takenEnd(t, pool, engine, "owner-fails", fail)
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
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner")
		reported := record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: reportedCommit, Summary: "implemented"}
		seedPhase(t, pool, reported)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, reported)
		first := ownerSteps(t, pool, root.Key)
		if len(first) != 1 || !strings.Contains(first[0].Reason, "Handoff commit: "+reportedCommit+".") {
			t.Fatalf("the first acceptance owner-step = %+v, want the implementer's commit: this case proves nothing", first)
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
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"critic": plan.TypeReview}, "implementer", "critic:owner")
		firstStep(t, pool, engine, root.Key)
		mustTake(t, "implementation", featureReport(t, pool, engine, "implemented", root.Key, "a", claim.RoleImplementer, 1, "", stepHead))
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
		fail := ownerReportAt(t, pool, engine, root.Key, owner, "critic", 2, "")
		fail.Verdict, fail.ReturnTo, fail.Commit, fail.HandoffVersion = "fail", 1, ownersReviewCommit, 0
		takenEnd(t, pool, engine, "fail", fail)
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of step 2", told)
		}
		namesReviewed(t, told[1], ownersReviewCommit)
		if rounds := taskCounts(t, pool, engine, root.Key, root.Generation).Rounds; rounds != 0 {
			t.Fatalf("task a counts %d review rounds after the owner's critic fail, want 0", rounds)
		}
	})
	t.Run("tester:owner", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester:owner")
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
		fail := ownerReportAt(t, pool, engine, root.Key, owner, claim.RoleTester, 2, "test-1")
		fail.Verdict, fail.ReturnTo, fail.Commit = "fail", 1, ownersReviewCommit
		takenEnd(t, pool, engine, "fail", fail)
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 2 {
			t.Fatalf("the owner was told %+v, want two owner-steps of the tester's step", told)
		}
		if label := reviewround.CommitLabel + ": "; strings.Contains(told[1].Reason, label) {
			t.Fatalf("the tester's second task is %q, want no %q: the step reviews nothing", told[1].Reason, label)
		}
		if got := reviewedHead(t, pool, engine, root.Key, claim.RoleTester); got != "" {
			t.Fatalf("the tester's row at the second run holds %q, want no reviewed commit", got)
		}
	})
	t.Run("tester acceptance:owner, explicit fail at X after tester Z", func(t *testing.T) {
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
		back := rootsMoveBack(t, pool, engine, key, phase.Testing, "the migration is not tested")
		back.Direct, back.CommitRequired = true, true
		takenEnd(t, pool, engine, "the owner's direct move", back)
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
			t.Errorf("the reviewer's task tells %q, want Handoff commit: %s., not X", line, commitY)
		}
		back := rootsMoveBack(t, pool, engine, key, phase.Testing, "the review found a gap")
		back.Direct, back.CommitRequired = true, true
		takenEnd(t, pool, engine, "the owner's direct move at the review", back)
		reportsCommit(t, pool, engine, key, claim.RoleTester, "pass", commitZ, 2, 0)
		again := rootsSignOff(t, pool, engine, key)
		again.Commit, again.Summary, again.CommitRequired = commitZ, "accepted at Z", true
		takenEnd(t, pool, engine, "the owner's second pass", again)
		namesReviewed(t, lastOwnerStep(t, pool, key, claim.RoleReviewer), commitY)
	})
	t.Run("implementer acceptance:owner reviewer:owner, with a pull request", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner", "reviewer:owner")
		reported := record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: commitX, Summary: "implemented"}
		seedPhase(t, pool, reported)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, reported)
		pass := rootsSignOff(t, pool, engine, root.Key)
		pass.Commit, pass.Summary, pass.CommitRequired = commitY, "accepted at Y", true
		takenEnd(t, pool, engine, "the owner's pass", pass)
		if line := handoffCommitLine(lastOwnerStep(t, pool, root.Key, claim.RoleReviewer).Reason); line != "Handoff commit: "+commitY+"." {
			t.Errorf("the reviewer's task tells %q, want Handoff commit: %s.", line, commitY)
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
		pool, engine := migratedPool(t), returnEngine()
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
			t.Fatalf("the ancestor's sign_off naming no commit = %+v, want 409 OWNER_COMMIT_REQUIRED", result.Refusal)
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
		pool, engine := migratedPool(t), returnEngine()
		root := acceptingFirst(t, pool, engine, "acceptance:owner", "tester")
		pass := rootsSignOff(t, pool, engine, root.Key)
		pass.Commit, pass.Summary, pass.CommitRequired = commitX, "accepted at X", true
		takenEnd(t, pool, engine, "the owner's pass", pass)
		reportsCommit(t, pool, engine, root.Key, claim.RoleTester, "fail", commitY, 1, 1)
		namesReviewed(t, lastOwnerStep(t, pool, root.Key, claim.RoleAcceptance), commitX)
	})
	t.Run("acceptance:owner tester, an older caller's sign_off naming no commit", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := acceptingFirst(t, pool, engine, "acceptance:owner", "tester")
		owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
		takenEnd(t, pool, engine, "the older caller's sign_off", signOffWith(t, pool, engine, root.Key, owner, "", false))
		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		noCommitRecorded(t, pool, engine, root.Key)
	})
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleAcceptance, "critic"} {
		t.Run("no PR: "+string(role), func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			removeFeaturePR(t, pool, root.Key)
			if role == "critic" {
				seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"critic": plan.TypeReview}, "tester", "critic:owner")
			} else {
				seedStepsPlan(t, pool, root.Key, root.Generation, "tester", string(role)+":owner")
			}
			firstStep(t, pool, engine, root.Key)
			mustTake(t, "test", featureReport(t, pool, engine, "tested", root.Key, "a", claim.RoleTester, 1, "pass", stepHead))
			run := featureRun(t, pool, engine, root.Key, "a", 2)
			fail := intake.HandoffComplete{Issue: root.Key, Task: "a", Generation: root.Generation, Role: role, Claim: run.Claim,
				OwnerRun: run.Ref, Entry: run.Entry.Entry, Summary: "The rollback path is missing.", Verdict: "fail", ReturnTo: 1, Commit: stepHead}
			if role == claim.RoleReviewer {
				fail.HandoffRecord, fail.HandoffVersion = "review-1", 1
			}
			mustTake(t, "owner fail", applyFacts(t, pool, engine)("owner-fail", fail))
			mustTake(t, "new test", featureReport(t, pool, engine, "tested-again", root.Key, "a", claim.RoleTester, 1, "pass", "c0de0000000000000000000000000000000000aa"))
			notices := ownerSteps(t, pool, root.Key)
			if len(notices) != 2 {
				t.Fatalf("the owner was told %+v, want two owner-steps", notices)
			}
			namesReviewed(t, notices[1], stepHead)
		})
	}
}
