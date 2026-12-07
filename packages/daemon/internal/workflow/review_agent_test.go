package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// Three commits the reviewer's reviews read across its two review steps, in the order it reads them.
const (
	firstRead  = "1111111111111111111111111111111111111111"
	secondRead = "5555555555555555555555555555555555555555"
	thirdRead  = "3333333333333333333333333333333333333333"
)

// reviewPRAt puts LEGION-208's pull request #42 at head, open with nothing against it.
func reviewPRAt(t *testing.T, pool *pgxpool.Pool, head string) {
	t.Helper()
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: head, Failing: []string{}})
}

// reviewsAs submits, as the review App from session, a review in state of head where the pull
// request stands, its Legion footer naming head and the entry the reviewer's row stands on: a
// deciding review of the reviewer's own session, which records head as the commit it read
// (workflow's review).
func reviewsAs(t *testing.T, pool *pgxpool.Pool, engine *Engine, id int64, state, head, session string) {
	t.Helper()
	reviewPRAt(t, pool, head)
	entry := roleRowNow(t, pool, "LEGION-208", claim.RoleReviewer).Entry
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: state, CommitID: head, Author: testReviewApp,
		Body: reviewBodyOfEntry("the review", session, head, entry), SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute)}
	if result := applyFacts(t, pool, engine)(fmt.Sprintf("review-%d", id), review); result.Refusal != nil {
		t.Fatalf("the review %d was refused: %+v", id, result.Refusal)
	}
}

// agentRReviewsAtStepFourAndReturns walks `implementer:a reviewer:r tester reviewer:r` of LEGION-208
// with deciding reviews of the reviewer's own: step 2 approves firstRead, step 4 requests changes at
// secondRead, and the task returns to step 1 and walks to step 2 again. At step 4's first entry it
// checks the round names firstRead, step 2's commit carried to the step; then answers step 2's row.
func agentRReviewsAtStepFourAndReturns(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.PhaseRow {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer:r", "tester", "reviewer:r")
	keyA := agentToken(t, "implementer")
	seedClaimSession(t, pool, agentToken(t, "reviewer"), "ses-r")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reviewPRAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleImplementer, keyA, "implement", 1, firstRead)
	reviewsAs(t, pool, engine, 1, "approved", firstRead, "ses-r")
	reviewPRAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleTester, agentToken(t, "tester"), "test", 1, firstRead)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
	if four := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}]; !strings.HasSuffix(four.EntryTask, reviewround.Sentences(firstRead, four.Entry)) {
		t.Fatalf("step 4's first round task = %q, want it to end %q, step 2's reviewed commit carried to the step's first run (phaseHandoff.onto)",
			four.EntryTask, reviewround.Sentences(firstRead, four.Entry))
	}
	reviewsAs(t, pool, engine, 2, "changes_requested", secondRead, "ses-r")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	reviewPRAt(t, pool, secondRead)
	completesAs(t, pool, engine, claim.RoleImplementer, keyA, "implement", 2, secondRead)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	return rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 2}]
}

// The commit a reviewer step is named is the role's newest deciding review on the task, at
// whichever of its steps the review was made: in `implementer:a reviewer:r tester reviewer:r`,
// after step 4 requested changes at secondRead, step 2's next round names secondRead, carried onto
// step 2's row from the role's latest row when the step is raised again (stepRunRow).
func TestAnEarlierReviewerStepsNextRoundIsNamedItsAgentsNewerCommitOfALaterStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	two := agentRReviewsAtStepFourAndReturns(t, pool, engine)
	if !strings.HasSuffix(two.EntryTask, reviewround.Sentences(secondRead, two.Entry)) {
		t.Fatalf("step 2's next round task = %q, want it to end %q, the reviewer's newest commit, step 4's",
			two.EntryTask, reviewround.Sentences(secondRead, two.Entry))
	}
}

// The mirror of the test above: after step 2's next round approves thirdRead, step 4's next round
// names thirdRead, the reviewer's newest commit, which step 2's review read, carried onto step 4's
// row when the step is raised again.
func TestALaterReviewerStepsNextRoundIsNamedItsAgentsNewerCommitOfAnEarlierStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	agentRReviewsAtStepFourAndReturns(t, pool, engine)
	reviewsAs(t, pool, engine, 3, "approved", thirdRead, "ses-r")
	reviewPRAt(t, pool, thirdRead)
	completesAs(t, pool, engine, claim.RoleTester, agentToken(t, "tester"), "test", 2, thirdRead)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Reviewing, stepPlace(4))
	four := rolesRows(t, pool, "LEGION-208", claim.RoleReviewer)[rowStep{"a", 4}]
	if !strings.HasSuffix(four.EntryTask, reviewround.Sentences(thirdRead, four.Entry)) {
		t.Fatalf("step 4's next round task = %q, want it to end %q, the reviewer's newest commit, step 2's", four.EntryTask, reviewround.Sentences(thirdRead, four.Entry))
	}
}

// Each agent of the reviewer is named only a commit its own reviews read (stepRunRow). In
// `implementer reviewer implementer reviewer`, its agents named as register_plan names them
// (record.NameAgents), step 3 runs as implementer-2 and step 4 as reviewer-2, a second agent of
// each role. reviewer-1 requests changes at step 2 at firstRead, the implementer completes, and
// reviewer-1 approves at secondRead; implementer-2 completes step 3, and step 4's first entry names
// no commit and its row holds none, so reviewer-2 reviews the whole change. reviewer-2 then
// requests changes at thirdRead, the task returns to step 1, and the implementer completes:
// reviewer-1's next round at step 2 names secondRead, its own, not reviewer-2's thirdRead. Its
// control is the role-wide carry (stepRunRow's carried row read as record.PhaseRowOf(rows, role)),
// under which step 4's first entry names secondRead.
func TestEachAgentOfTheReviewerIsNamedOnlyTheCommitItsOwnReviewsRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	words, err := plan.ParseSteps("implementer reviewer implementer reviewer")
	if err != nil {
		t.Fatal(err)
	}
	seedPlanSteps(t, pool, root.Key, root.Generation,
		record.NameAgents(nil, nil, nil, planSteps(plan.Deployment{Roles: plan.BuiltinRoles()}, root.Key, root.Generation, "a", words)))
	implementer := agentToken(t, "implementer")
	seedClaimSession(t, pool, agentToken(t, "reviewer"), "ses-r")
	seedClaimSession(t, pool, agentToken(t, "reviewer-2"), "ses-r2")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reviewPRAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, firstRead)
	reviewsAs(t, pool, engine, 1, "changes_requested", firstRead, "ses-r")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	reviewPRAt(t, pool, secondRead)
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 2, secondRead)
	reviewsAs(t, pool, engine, 2, "approved", secondRead, "ses-r")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(3))
	reviewPRAt(t, pool, thirdRead)
	completesAs(t, pool, engine, claim.RoleImplementer, agentToken(t, "implementer-2"), "implement", 3, thirdRead)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
	four := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}]
	if worker, err := rowWorker(issueOf(t, pool, engine, root.Key), claim.RoleReviewer, four); err != nil || worker != agentToken(t, "reviewer-2") {
		t.Fatalf("step 4's row names the worker %q (%v), want %s: the case's premise", worker, err, agentToken(t, "reviewer-2"))
	}
	if !strings.HasSuffix(four.EntryTask, reviewround.Sentences("", four.Entry)) || four.ReviewedHead != "" {
		t.Fatalf("step 4's first round task = %q and its row's commit %q, want the task to end %q and no commit: reviewer-2 read no commit, and reviewer-1's is not its own",
			four.EntryTask, four.ReviewedHead, reviewround.Sentences("", four.Entry))
	}
	reviewsAs(t, pool, engine, 3, "changes_requested", thirdRead, "ses-r2")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 4, thirdRead)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	two := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 2}]
	if !strings.HasSuffix(two.EntryTask, reviewround.Sentences(secondRead, two.Entry)) {
		t.Fatalf("step 2's next round task = %q, want it to end %q, reviewer-1's newest commit, not reviewer-2's",
			two.EntryTask, reviewround.Sentences(secondRead, two.Entry))
	}
}
