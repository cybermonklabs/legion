package workflow

import (
	"context"
	"maps"
	"slices"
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

// workBackEngine is the engine the work-back proofs drive: the review round cap and the hooks
// each proof configures, and the review App's login, since a review that requests changes is one
// of the moves back they make.
func workBackEngine(reviewRoundCap int, hooks ...Hook) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: reviewRoundCap,
		Linger: time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, Hooks: hooks,
		Clock: func() time.Time { return time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC) },
	}, nil)
}

// seedWorkBackIssue puts the issue in implementing with an open pull request at head and the
// implementer's phases row naming its own claim, the claim of its step's run (seedAt). Every move
// back below starts there; this fixture's counts are kept on its one plan task.
func seedWorkBackIssue(t *testing.T, pool *pgxpool.Pool, head string) {
	t.Helper()
	standsIn(t, pool, phase.Implementing, "in_progress")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)})
}

// backwardMoves is the count of the issue's moves back, each under the "<from>-<to>" pair it was
// made by, on its one task where the workflow keeps them (record.ReturnCounts.BackwardMoves,
// returnCountsOf).
func backwardMoves(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").BackwardMoves
}

// testerFails is the tester's round named ending on a check that fails at the head, which sends
// the work back from testing: the state event of the fail, then the tester's completion naming
// that head, the one the pull request on record stands at, as the head it tested, under the
// tester's own claim, the claim of its step's run (seedAt): once a move back into testing has
// raised the tester's entry, its row stands on its step, and only that run's claim reports the
// step. The tester's row is seeded afresh each time because the transition before it cleared the
// handoff the completion writes (clearHandoff).
func testerFails(t *testing.T, pool *pgxpool.Pool, engine *Engine, round string) {
	t.Helper()
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	standsIn(t, pool, phase.Testing, "testing")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	head := recordedPR(t, pool, "LEGION-208").HeadSHA
	testedAs(t, pool, engine, "LEGION-208", head, false)
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: tester, Summary: "the fix is not in", Commit: head,
		HandoffRecord: "test-" + round, HandoffVersion: 1, StatesSerial: new(int64(0))})
}

// reviewerRequestsChanges is the review App's request for changes at head on a review round the
// reviewer has completed, which sends the work back from reviewing: the issue stands in reviewing,
// the reviewer's row holds its completed round, and the review App decides it
// (reviewAppRequestsChanges).
func reviewerRequestsChanges(t *testing.T, pool *pgxpool.Pool, engine *Engine, round, head string) {
	t.Helper()
	standsIn(t, pool, phase.Reviewing, "needs_review")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		HandoffCommit: "review-" + round})
	reviewAppRequestsChanges(t, pool, engine, round, head)
}

// reviewAppRequestsChanges is the review App's request for changes at head, the half that ends a
// review round the reviewer has completed, on the reviewer's row as it stands. Its body carries the
// Legion footer naming the head it read, which is what lets a review-App review decide a round at
// all (refusesRound).
func reviewAppRequestsChanges(t *testing.T, pool *pgxpool.Pool, engine *Engine, round, head string) {
	t.Helper()
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
		State: "changes_requested", CommitID: head, HeadSHA: head, Author: testReviewApp,
		Body: reviewBody("the round "+round+" findings", head)})
}

// architectMovesBack is the architect's own move of the issue out of accepting, the one phase it
// holds, back to the phase named.
func architectMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, to phase.Phase) {
	t.Helper()
	standsIn(t, pool, phase.Accepting, "needs_review")
	applyRefusingNothing(t, pool, engine, rootsMoveBack(t, pool, engine, "LEGION-208", to, "the work does not stand"))
}

// mergerMovesBack is the merger's own move of the issue out of merging, the one phase it holds,
// back to reviewing: a worker's own backward move (request_backward_move) made from the far end
// of the line, for a head it would not merge.
func mergerMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	standsIn(t, pool, phase.Merging, "retro")
	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208",
		Requester: claim.RoleMerger, To: phase.Reviewing,
		Reason: "the head GitHub shows is not the head this merger read"})
}

// marksConflicting is the daemon's two reads of GitHub, a minute apart, that judge head, the pull
// request's own recorded head, conflicting with its base: the confirmed conflict
// (record.PullRequest.ConflictingHead). The reads carry a base that requires no check and is not
// strict, and the issue stands short of accepting, so the conflict is recorded and nothing is
// asked or moved (workflow's mergeability, classify.ConflictNeedsMerge). The mark alone excuses no
// move from any count: only an open merge request of the head does (asksMergeAfterTechnicalReview).
func marksConflicting(t *testing.T, pool *pgxpool.Pool, engine *Engine, head string) {
	t.Helper()
	read := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
		Mergeable: record.MergeabilityConflicting, Rules: &record.BaseRules{}}
	applyRefusingNothing(t, pool, engine, read)
	read.ReadAt = engine.now().Add(conflictConfirmWait)
	applyRefusingNothing(t, pool, engine, read)
}

// asksMergeAfterTechnicalReview drives the one merge request this daemon makes in reviewing, of a
// head the record already holds in a confirmed conflict (marksConflicting). The reviewer completes
// its technical review at head with no decision, which asks for a read of GitHub's merge state
// before anyone is told (settleRound, askMergeState). The read finds head still CONFLICTING with a
// base that requires ci, which has no result at head, so the implementer is asked to merge main
// forward and the issue stays in reviewing (classify.ConflictNeedsMerge, mergeForward). The
// request stays open until its merge lands; a move into testing or reviewing withdraws it, and a
// move into implementing drops it (mergeForwardOnEntry). The completion is applied through engine
// with a merge-state reader, as the daemon runs it, so it asks for the read the daemon would make.
func asksMergeAfterTechnicalReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, round, head string) {
	t.Helper()
	if held := recordedPR(t, pool, "LEGION-208").ConflictingHead; held != head {
		t.Fatalf("the record holds %q conflicting, want %q: the merge request is asked of a confirmed conflict", held, head)
	}
	standsIn(t, pool, phase.Reviewing, "needs_review")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"})
	var reads []PullRequestKey
	reading := engine.cfg
	reading.ReadMergeState = func(pr PullRequestKey, _ bool) { reads = append(reads, pr) }
	applyRefusingNothing(t, pool, New(engine.store, reading, engine.log), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleReviewer, Claim: "review-claim", Summary: "technical review finished; the required ci cannot run on the conflicting head",
		Commit: head, HandoffRecord: "review-" + round, HandoffVersion: 1})
	if !slices.Equal(reads, []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}) {
		t.Fatalf("the technical review at %s asked for reads of %v, want one read of sjawhar/legion#42", head, reads)
	}
	applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded,
		Rules: &record.BaseRules{Required: []string{"ci"}}})
	asked, open := record.OpenMergeForward(recordedPR(t, pool, "LEGION-208"))
	if !open || asked.Withdrawn || asked.Asked() != claim.RoleImplementer || asked.Phase != phase.Reviewing || asked.Why != record.ConflictCheckNotGreen {
		t.Fatalf("after the technical review at %s and the read, the merge request = %+v (open %t), want the implementer's open request of that head, asked in reviewing for %s",
			head, asked, open, record.ConflictCheckNotGreen)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the merge request left the issue in %s, want reviewing: a merge request moves no issue", got)
	}
}

// Every move back is counted under its own "<from>-<to>" pair, and the pass the daemon has always
// kept rises with all of them.
//
// Four moves are driven here, each of a different pair: a tester's fail (testing-implementing),
// the review App's request for changes (reviewing-implementing), the architect's own move back to
// the implementer (accepting-implementing) and the architect's move back to the plan
// (accepting-planning). Each pair's count is read on its own, so a build that kept one number for
// every move back reads 4 under the first pair and nothing under the others, and a build that
// counted only the moves that end in implementing reads nothing under accepting-planning. The
// architect's two moves are the same role's, made from the same phase: what tells them apart is
// the phase they send the work to, which is half of what a pair is.
//
// The fifth move is the review App's request for changes, made while the daemon's merge request
// of the head is open: the reviewer completed its technical review at the confirmed conflict, and
// the read after it asked the implementer to merge main forward (asksMergeAfterTechnicalReview).
// It raises no pair (recordPass). The pass still rises because the phase completion key uses it.
//
// The review rounds review_round_cap bounds are counted apart from the pairs, and only a review
// that requested changes opens one (recordRound): of the five moves here the two reviews' are the
// only rounds, and the one made while the merge request is open is a conflict round, which the cap
// does not count.
func TestEveryBackwardMoveIsCountedByItsPair(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	// The cap is set above every round this proof opens: what it posts is another test's subject
	// (TestArchitectNoticesFollowCountedRounds), and a cap reached here would say nothing about the
	// counts.
	engine := workBackEngine(50)
	seedWorkBackIssue(t, pool, headOne)

	testerFails(t, pool, engine, "1")
	reviewerRequestsChanges(t, pool, engine, "1", headOne)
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
		{pair: "reviewing-implementing", count: 1, by: "the review App's request for changes"},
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
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 1 || conflicts != 0 {
		t.Fatalf("after the four moves back the implementer's row counts %d review rounds of which %d conflict rounds, want the one review's round and no conflict round: of these moves a review that requested changes alone opens a round (recordRound), and none of these was made at a conflicting head", rounds, conflicts)
	}

	marksConflicting(t, pool, engine, headOne)
	asksMergeAfterTechnicalReview(t, pool, engine, "2", headOne)
	reviewAppRequestsChanges(t, pool, engine, "2", headOne)

	if pass := implementerPass(t, pool); pass != 5 {
		t.Fatalf("after the request for changes made while the merge request is open the implementer's row counts %d passes, want 5: the pass rises on a move no pair counts, since the completion key is built from it", pass)
	}
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 2 || conflicts != 1 {
		t.Fatalf("after the request for changes made while the merge request is open the implementer's row counts %d review rounds of which %d conflict rounds, want the two reviews' rounds of which 1: the open merge request excuses the second from the cap (recordRound)", rounds, conflicts)
	}
	conflicted := backwardMoves(t, pool)
	if conflicted["reviewing-implementing"] != 1 {
		t.Fatalf("the moves back counted under reviewing-implementing = %d, want the 1 the first review left: a move made while the merge request is open raises no pair; the whole count is %v",
			conflicted["reviewing-implementing"], conflicted)
	}
	counted := 0
	for _, count := range conflicted {
		counted += count
	}
	if counted != 4 {
		t.Fatalf("the pairs add up to %d moves back, want the 4 moves made with no merge request open, of the 5 passes the implementer's row counts; the whole count is %v", counted, conflicted)
	}
}

// reviewerMovesBack is the reviewer's own move of the issue out of reviewing back to the phase
// named (request_backward_move): a move back from reviewing that is no review's request for
// changes.
func reviewerMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, to phase.Phase) {
	t.Helper()
	standsIn(t, pool, phase.Reviewing, "needs_review")
	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: to,
		Reason: "the change needs another pass first"})
}

// A move back out of reviewing is a review round only when a review requested changes
// (TriggerReviewRejected, recordRound). The other moves back from reviewing are the reviewer's own
// backward moves (TriggerBackward, request_backward_move), one to each phase before reviewing in
// today's line: planning, implementing and testing (backwardRows). Each counts a pass and its own
// pair (recordPass), and none counts a review round, so none is counted against review_round_cap:
// with a cap of 1, three such moves leave no round, no conflict round, no cap mark and no pr-blocked
// notice.
func TestAReviewersOwnMoveBackCountsItsPairAndNoReviewRound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(1)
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
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 0 || conflicts != 0 {
		t.Fatalf("after the reviewer's three moves back the implementer's row counts %d review rounds of which %d conflict rounds, want none: only a review that requested changes opens a round", rounds, conflicts)
	}
	if counts := returnCountsOf(t, pool, "LEGION-208"); counts.CapTold != 0 {
		t.Fatalf("the cap mark after the reviewer's three moves back = %d, want 0: no round reached review_round_cap 1", counts.CapTold)
	}
	if notices := noticesOf(t, pool, "LEGION-208", "pr-blocked"); len(notices) != 0 {
		t.Fatalf("the pr-blocked notices = %+v, want none: no move back reached review_round_cap", notices)
	}
}

// taskCounts is the counts of the returns of key's task a at generation, where recordPass keeps
// them (record.Store.ReturnCounts): on the task's plan_tasks row when key has plan rows at that
// generation, and on key's implementer's phases row when it has none (record.ImplementerCounts).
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

// testerMovesBack is the tester's own move of key out of testing back to the phase named
// (request_backward_move).
func testerMovesBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, to phase.Phase) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: key, Requester: claim.RoleTester, To: to, Reason: "the review missed a case"})
}

// A move back is counted by the task's own order, not by phase.Order: with the steps
// `implementer reviewer tester`, the reviewer's approval moves the task on from reviewing to
// testing and counts nothing, though testing comes before reviewing in phase.Order, and the
// tester's move back to reviewing is a move back of the task and counts its pair, testing-reviewing,
// and a pass. The tester's fail after it adds its own pair. The twin: an issue on today's plan
// (seedWorkBackIssue) walks today's line, where the tester's pass into reviewing counts nothing and
// the reviewer's move back to testing counts reviewing-testing.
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

	// The twin: an issue on today's plan counts by today's line.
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

// The hook a deployment that writes no `hooks:` key runs fires at the fifth move back of a task in
// another order, and its message lists each count under its own pair, the move back that is a
// forward pair of phase.Order among them: `testing-reviewing=4`. The fifth move is the tester's
// move back to reviewing, which the prompt names.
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
