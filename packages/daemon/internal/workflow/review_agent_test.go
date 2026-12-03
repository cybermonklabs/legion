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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// Two commits a review of the task read: step 2's review, and the review of the reviewer at step 4.
const (
	stepTwoRead  = "2222222222222222222222222222222222222222"
	stepFourRead = "4444444444444444444444444444444444444444"
	firstRead    = "1111111111111111111111111111111111111111"
	secondRead   = "5555555555555555555555555555555555555555"
	thirdRead    = "3333333333333333333333333333333333333333"
)

// recordReviewRead writes commit as the head the reviewer's step at place last read
// (record.PhaseRow.ReviewedHead), as the workflow's review writes it for a deciding review of the
// step's own session.
func recordReviewRead(t *testing.T, pool *pgxpool.Pool, key string, place int, commit string) {
	t.Helper()
	execSQL(t, pool, `update phases set reviewed_head = $1 where issue = $2 and role = 'reviewer' and step_place = $3`, commit, key, place)
}

// reviewerStepFour walks LEGION-208 to its reviewer's step 4 for the round-th time, the reviewer at
// step 2 having read stepTwoRead and the tester completing step 3, and answers step 4's row.
func reviewerStepFour(t *testing.T, pool *pgxpool.Pool, engine *Engine, tester claim.Token, round int) record.PhaseRow {
	t.Helper()
	key := "LEGION-208"
	if round == 1 {
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	}
	completesAs(t, pool, engine, claim.RoleImplementer, agentToken(t, "implementer"), "implement", round, "head")
	recordReviewRead(t, pool, key, 2, stepTwoRead)
	move(t, pool, engine, key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleTester, tester, "test", round, "head")
	assertWalksAt(t, pool, engine, key, phase.Reviewing, stepPlace(4))
	return rolesRows(t, pool, key, claim.RoleReviewer)[rowStep{"a", 4}]
}

// A reviewer step is named the commit its role's reviews read at any of its review steps, so a role
// that stands at two review steps reads across both the commit it read before. In
// `implementer:a reviewer:r tester reviewer:r`, step 2's review read stepTwoRead, so step 4's first
// round names it: a raised step row carries the role's latest row, its reviewed commit among it, so
// step 4's row holds step 2's and its task names it. After step 4's own
// review read stepFourRead, a return to step 1 and the walk back to step 4 names stepFourRead, its
// own step's, which its row holds.
func TestAReviewerStepsFirstRoundIsNamedItsAgentsOwnCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer:r", "tester", "reviewer:r")

	first := reviewerStepFour(t, pool, engine, agentToken(t, "tester"), 1)
	if first.ReviewedHead != stepTwoRead || !strings.HasSuffix(first.EntryTask, reviewround.Sentences(stepTwoRead, first.Entry)) {
		t.Fatalf("step 4's first round = commit %q, task %q; want step 2's commit and a task ending %q",
			first.ReviewedHead, first.EntryTask, reviewround.Sentences(stepTwoRead, first.Entry))
	}

	recordReviewRead(t, pool, root.Key, 4, stepFourRead)
	move(t, pool, engine, root.Key, TriggerReviewRejected, stepPlace(1), record.PhaseRow{})
	second := reviewerStepFour(t, pool, engine, agentToken(t, "tester"), 2)
	if !strings.HasSuffix(second.EntryTask, reviewround.Sentences(stepFourRead, second.Entry)) {
		t.Fatalf("step 4's second round task = %q, want it to end %q",
			second.EntryTask, reviewround.Sentences(stepFourRead, second.Entry))
	}
}

// standsAt puts LEGION-208's pull request #42 at head, open with nothing against it.
func standsAt(t *testing.T, pool *pgxpool.Pool, head string) {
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
	standsAt(t, pool, head)
	entry := roleRowNow(t, pool, "LEGION-208", claim.RoleReviewer).Entry
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: state, CommitID: head, Author: testReviewApp,
		Body: reviewBodyOfEntry("the review", session, head, entry), SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute)}
	if result := applyFacts(t, pool, engine)(fmt.Sprintf("review-%d", id), review); result.Refusal != nil {
		t.Fatalf("the review %d was refused: %+v", id, result.Refusal)
	}
}

// agentHolds fails the test, going on, unless each of the role's two review-step rows of LEGION-208
// holds want as the commit its reviews read: at one agent per role, the role's step rows are its one
// agent's and share one commit (shareReviewedHead). The claim that would read apart two agents of
// one role waits for INFRA-4112.
func agentHolds(t *testing.T, pool *pgxpool.Pool, role claim.Role, want, when string) {
	t.Helper()
	held := map[int]string{}
	for _, row := range rolesRows(t, pool, "LEGION-208", role) {
		if row.StepTask != "" {
			held[row.StepPlace] = row.ReviewedHead
		}
	}
	if len(held) < 2 {
		t.Errorf("%s, the %s step rows are %v; want one at each of its two steps", when, role, held)
		return
	}
	for place, commit := range held {
		if commit != want {
			t.Errorf("%s, the %s step rows hold %v; want %s at each, place %d among them", when, role, held, want, place)
			return
		}
	}
}

// agentRReviewsAtStepFourAndReturns walks `implementer:a reviewer:r tester reviewer:r` of LEGION-208
// with deciding reviews of the reviewer's own: step 2 approves firstRead, step 4 requests changes at
// secondRead, and the task returns to step 1 and walks to step 2 again. It answers step 2's row.
func agentRReviewsAtStepFourAndReturns(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.PhaseRow {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer:r", "tester", "reviewer:r")
	keyA := agentToken(t, "implementer")
	seedClaimSession(t, pool, agentToken(t, "reviewer"), "ses-r")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	standsAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleImplementer, keyA, "implement", 1, firstRead)
	reviewsAs(t, pool, engine, 1, "approved", firstRead, "ses-r")
	standsAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleTester, agentToken(t, "tester"), "test", 1, firstRead)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
	reviewsAs(t, pool, engine, 2, "changes_requested", secondRead, "ses-r")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	agentHolds(t, pool, claim.RoleReviewer, secondRead, "after step 4's request for changes")
	standsAt(t, pool, secondRead)
	completesAs(t, pool, engine, claim.RoleImplementer, keyA, "implement", 2, secondRead)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	return rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 2}]
}

// The commit a reviewer step is named is the role's newest deciding review on the task, at
// whichever of its steps the review was made: in `implementer:a reviewer:r tester reviewer:r`,
// after step 4 requested changes at secondRead, step 2's next round names secondRead, and each
// review-step row of the reviewer holds it (shareReviewedHead).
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
// names thirdRead, the reviewer's newest commit, which step 2's review read, and each of its rows
// holds it.
func TestALaterReviewerStepsNextRoundIsNamedItsAgentsNewerCommitOfAnEarlierStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	agentRReviewsAtStepFourAndReturns(t, pool, engine)
	reviewsAs(t, pool, engine, 3, "approved", thirdRead, "ses-r")
	agentHolds(t, pool, claim.RoleReviewer, thirdRead, "after step 2's approval")
	standsAt(t, pool, thirdRead)
	completesAs(t, pool, engine, claim.RoleTester, agentToken(t, "tester"), "test", 2, thirdRead)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Reviewing, stepPlace(4))
	four := rolesRows(t, pool, "LEGION-208", claim.RoleReviewer)[rowStep{"a", 4}]
	if !strings.HasSuffix(four.EntryTask, reviewround.Sentences(thirdRead, four.Entry)) {
		t.Fatalf("step 4's next round task = %q, want it to end %q, the reviewer's newest commit, step 2's", four.EntryTask, reviewround.Sentences(thirdRead, four.Entry))
	}
}
