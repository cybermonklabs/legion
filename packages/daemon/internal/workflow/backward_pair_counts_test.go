package workflow

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func workBackEngine(hooks ...Hook) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, Hooks: hooks,
		Clock: func() time.Time { return time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC) },
	}, nil, testCore)
}

func seedWorkBackIssue(t *testing.T, pool *pgxpool.Pool, head string) {
	t.Helper()
	standsIn(t, pool, phase.Implementing, "in_progress")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)})
}

func backwardMoves(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").BackwardMoves
}

func testerFails(t *testing.T, pool *pgxpool.Pool, engine *Engine, round string) {
	t.Helper()
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	standsIn(t, pool, phase.Testing, "testing")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: tester, Summary: "the fix is not in", Verdict: "fail",
		HandoffRecord: "test-" + round, HandoffVersion: 1})
}

func reviewerRequestsChanges(t *testing.T, pool *pgxpool.Pool, engine *Engine, round, head string) {
	t.Helper()
	standsIn(t, pool, phase.Reviewing, "needs_review")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		HandoffCommit: "review-" + round})
	reviewAppRequestsChanges(t, pool, engine, round, head)
}

func reviewAppRequestsChanges(t *testing.T, pool *pgxpool.Pool, engine *Engine, round, head string) {
	t.Helper()
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
		State: "changes_requested", CommitID: head, HeadSHA: head, Author: testReviewApp,
		Body: "the round " + round + " findings", Submitted: reviewerSubmitted(head)})
}

func returnsFromAcceptedReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, round, head string) {
	t.Helper()
	standsIn(t, pool, phase.Reviewing, "needs_review")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		HandoffCommit: "review-" + round})
	seen := recordedPR(t, pool, "LEGION-208").ReviewSeen
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: seen.ID + 1, State: "changes_requested",
		CommitID: head, HeadSHA: head, Author: testReviewApp, Submitted: reviewerSubmitted(head),
		Body: "the round " + round + " findings", SubmittedAt: reviewTestedAt.Add(time.Duration(seen.ID) * time.Minute)}
	observeReviewWithoutMoving(t, pool, engine, "review-"+round, review)
	row := reviewerRow(t, pool)
	row.Decision = &record.ReviewDecision{State: review.State, Head: review.CommitID, Body: review.Body, ReviewID: review.ID}
	move(t, pool, engine, "LEGION-208", TriggerReviewRejected, record.TaskPlace{}, row)
}

func architectMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, to phase.Phase) {
	t.Helper()
	standsIn(t, pool, phase.Accepting, "needs_review")
	applyRefusingNothing(t, pool, engine, rootsMoveBack(t, pool, engine, "LEGION-208", to, "the work does not stand"))
}

func mergerMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	standsIn(t, pool, phase.Merging, "retro")
	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208",
		Requester: claim.RoleMerger, To: phase.Reviewing,
		Reason: "the head GitHub shows is not the head this merger read"})
}

func marksConflicting(t *testing.T, pool *pgxpool.Pool, engine *Engine, head string) {
	t.Helper()
	read := conflictingRead()
	read.HeadSHA = head
	applyRefusingNothing(t, pool, engine, read)
	read.ReadAt = engine.now().Add(conflictConfirmWait)
	applyRefusingNothing(t, pool, engine, read)
}

func TestEveryBackwardMoveIsCountedByItsPair(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine()
	seedWorkBackIssue(t, pool, headOne)

	testerFails(t, pool, engine, "1")
	returnsFromAcceptedReview(t, pool, engine, "1", headOne)
	architectMovesBack(t, pool, engine, phase.Planning)
	architectMovesBack(t, pool, engine, phase.Implementing)

	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the four moves back the issue is in %s, want implementing: each of them hands the work to the implementer or the planner", got)
	}
	moves := backwardMoves(t, pool)
	for _, want := range []struct {
		pair  string
		count int
		by    string
	}{
		{pair: "testing-implementing", count: 1, by: "the tester's fail"},
		{pair: "reviewing-implementing", count: 1, by: "the reviewer's accepted request for changes"},
		{pair: "accepting-implementing", count: 1, by: "the architect's move back to the implementer"},
		{pair: "accepting-planning", count: 1, by: "the architect's move back to the plan"},
	} {
		if moves[want.pair] != want.count {
			t.Fatalf("the moves back counted under %s = %d, want %d, from %s; the whole count is %v",
				want.pair, moves[want.pair], want.count, want.by, moves)
		}
	}
	if pass := implementerPass(t, pool); pass != 4 {
		t.Fatalf("after the four moves back the implementer's row counts %d passes, want 4: every move back raises the pass, whatever kind it is", pass)
	}

	marksConflicting(t, pool, engine, headOne)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != headOne {
		t.Fatalf("before the review, conflict = %q, want %s", pr.ConflictingHead, headOne)
	}
	returnsFromAcceptedReview(t, pool, engine, "2", headOne)

	if pass := implementerPass(t, pool); pass != 5 {
		t.Fatalf("after the request for changes at a conflicting head, the implementer's row counts %d passes, want 5", pass)
	}
	conflicted := backwardMoves(t, pool)
	if conflicted["reviewing-implementing"] != 2 {
		t.Fatalf("reviewing-implementing moves = %d, want 2: a confirmed conflict does not change how a request for changes counts", conflicted["reviewing-implementing"])
	}
	counted := 0
	for _, count := range conflicted {
		counted += count
	}
	if counted != 5 {
		t.Fatalf("the pairs add up to %d moves back, want 5; the whole count is %v", counted, conflicted)
	}
}

func reviewerMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, to phase.Phase) {
	t.Helper()
	standsIn(t, pool, phase.Reviewing, "needs_review")
	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: to,
		Reason: "the change needs another pass first"})
}

func TestAReviewersOwnMoveBackCountsItsPair(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine()
	seedWorkBackIssue(t, pool, headOne)

	reviewerMovesBack(t, pool, engine, phase.Testing)
	reviewerMovesBack(t, pool, engine, phase.Implementing)
	reviewerMovesBack(t, pool, engine, phase.Planning)

	if got, want := backwardMoves(t, pool), map[string]int{"reviewing-testing": 1, "reviewing-implementing": 1, "reviewing-planning": 1}; !maps.Equal(got, want) {
		t.Fatalf("the moves back counted = %v, want %v: each of the reviewer's own moves counts its own pair", got, want)
	}
	if pass := implementerPass(t, pool); pass != 3 {
		t.Fatalf("after the reviewer's three moves back the implementer's row counts %d passes, want 3", pass)
	}
}

func taskCounts(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, generation uint64) record.ReturnCounts {
	t.Helper()
	var counts record.ReturnCounts
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		counts, err = engine.store.ReturnCounts(ctx, tx, key, generation, "a")
		return err
	})
	return counts
}

func testerMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, to phase.Phase) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: key, Requester: claim.RoleTester, To: to, Reason: "the review missed a case"})
}

func TestAReturnInAnyOrderCountsItsPair(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	if counts := taskCounts(t, pool, engine, root.Key, root.Generation); counts.Pass != 0 || len(counts.BackwardMoves) != 0 {
		t.Fatalf("after the approval of reviewing into testing the task counts %+v, want nothing: the approval moves it on", counts)
	}
	testerMovesBack(t, pool, engine, root.Key, phase.Reviewing)
	if counts := taskCounts(t, pool, engine, root.Key, root.Generation); counts.Pass != 1 || !maps.Equal(counts.BackwardMoves, map[string]int{"testing-reviewing": 1}) {
		t.Fatalf("after the tester's move back to reviewing the task counts %+v, want pass 1 and testing-reviewing 1", counts)
	}
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{})
	if counts := taskCounts(t, pool, engine, root.Key, root.Generation); counts.Pass != 2 ||
		!maps.Equal(counts.BackwardMoves, map[string]int{"testing-reviewing": 1, "testing-implementing": 1}) {
		t.Fatalf("after the tester's fail the task counts %+v, want pass 2, testing-reviewing 1 and testing-implementing 1", counts)
	}

	todays := migratedPool(t)
	seedWorkBackIssue(t, todays, headOne)
	move(t, todays, engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, todays, engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	if moves := backwardMoves(t, todays); len(moves) != 0 {
		t.Fatalf("on today's plan the tester's pass into reviewing counted %v, want nothing", moves)
	}
	applyRefusingNothing(t, todays, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Testing, Reason: "test it again"})
	if moves := backwardMoves(t, todays); !maps.Equal(moves, map[string]int{"reviewing-testing": 1}) {
		t.Fatalf("on today's plan the reviewer's move back to testing counted %v, want reviewing-testing 1", moves)
	}
}

func TestAHookNamesAMoveOfAnyOrderAtItsFifthReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	testerMovesBack(t, pool, engine, root.Key, phase.Reviewing)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	for range 3 {
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		if prompts := hookPrompts(t, pool); len(prompts) != 0 {
			t.Fatalf("the hook fired %+v before the fifth move back", prompts)
		}
		testerMovesBack(t, pool, engine, root.Key, phase.Reviewing)
	}
	prompts := hookPrompts(t, pool)
	if want := []string{"implementer", "tester", "reviewer"}; !sameStrings(promptRoles(prompts), want) {
		t.Fatalf("the hook prompted %v at the fifth move back, want %v", promptRoles(prompts), want)
	}
	for _, prompt := range prompts {
		if prompt.Hook != "work-back" || prompt.Count != 5 || prompt.From != phase.Testing || prompt.To != phase.Reviewing {
			t.Fatalf("the %s's prompt = %+v, want work-back fired at the fifth move back, testing to reviewing", prompt.Role, prompt)
		}
		if message := prompt.Message(root.Key); !strings.Contains(message, "Counts by move: testing-implementing=1, testing-reviewing=4.") {
			t.Fatalf("the %s's message lists other counts than testing-implementing=1, testing-reviewing=4:\n%s", prompt.Role, message)
		}
	}
}
