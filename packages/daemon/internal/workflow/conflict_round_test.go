package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The heads a conflict round runs between: the head the daemon judged conflicting with its base,
// the head the implementer's forward merge leaves, which answers it, and the head a second
// forward merge leaves, after the issue has reached the cap. They are the package's own heads,
// spelled as whole commit SHAs, because a review-App review decides a round only when the head
// its Legion footer names is one (intake.PullRequestReview.LegionHead).
const (
	conflictedHead = headOne
	mergedHead     = headTwo
	remergedHead   = headThree
)

// implementerConflictRounds is how many of the implementer's rounds the record holds as conflict
// rounds, opened while the daemon's merge request of the head stood open (recordRound), which
// review_round_cap does not count.
func implementerConflictRounds(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").ConflictRounds
}

// conflictingHead is the head the record holds as conflicting with its base.
func conflictingHead(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var head string
	if err := pool.QueryRow(context.Background(), "select conflicting_head from pull_requests where issue = 'LEGION-208'").Scan(&head); err != nil {
		t.Fatalf("read the head the record holds conflicting: %v", err)
	}
	return head
}

// standsIn puts the issue back in the phase the next fact finds it in, as the work coming round
// again would (seedAt, on today's plan its first seed writes): the moves below are each made from a
// phase the one before it left, and nothing of the phases in between is what these tests are about.
// It keeps the generation the record holds, 1 before the first seed, so a test that raised the
// generation (clearsGeneration) goes on in the new one.
func standsIn(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string) {
	t.Helper()
	root := standingRoot(at, status)
	if stored := issueRecord(t, pool, root.Key); stored != nil {
		root.Generation = stored.Generation
	}
	seedAt(t, pool, root, at)
}

// standsInOn records the issue standing in at on the plan rows ownPlan writes once the issue is
// recorded, the plan of a test of a line of other steps, which places its task itself, and writes
// the copy of where those rows put it (standAsRows), which is at.
func standsInOn(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string, ownPlan func()) {
	t.Helper()
	seedIssue(t, pool, standingRoot(at, status))
	ownPlan()
	standAsRows(t, pool, "LEGION-208")
	if got := storedIssue(t, pool, "LEGION-208"); got.Phase != at {
		t.Fatalf("the plan rows put LEGION-208 at %s, want %s", got.Phase, at)
	}
}

// standingRoot is the record of LEGION-208, a root at generation 1, standing in at with Dispatch
// status status.
func standingRoot(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U"}
}

// mergesForward is the implementer's answer to a conflicting head: the forward merge that moves
// the pull request's own recorded head off the head the record holds conflicting. The move names
// the head it came from, so the arrival chains onto the recorded one and the head moves on this
// fact alone (classify.AdvancePullRequestHead).
func mergesForward(t *testing.T, pool *pgxpool.Pool, engine *Engine, from, to string, at time.Time) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Before: from, Sender: "implementer", HeadSHA: to, UpdatedAt: at})
}

// recordedHead is the pull request's own head as the record holds it.
func recordedHead(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var head string
	if err := pool.QueryRow(context.Background(), "select head_sha from pull_requests where issue = 'LEGION-208'").Scan(&head); err != nil {
		t.Fatalf("read the recorded head: %v", err)
	}
	return head
}

// The cap bounds a loop of returned work, whatever brought the work back: a tester's fail and a
// review's request for changes each open a round (recordRound), and so does a round opened at a
// head the record holds conflicting while the daemon's merge request of it stands open. A worker's
// own backward move opens none.
//
// The conflict is a confirmed one, two CONFLICTING reads of the head a minute apart
// (marksConflicting), and it moves no issue (dispatch://INFRA-4374 R1): every move at the
// conflicting head is a role's. With review_round_cap=3 and two rounds already behind the issue,
// the architect's move back from accepting counts nothing, the tester's fail is the third round
// and reaches the cap, which posts its message and the pr-blocked notice, and the review App's
// request for changes under the open merge request is the fourth, which sends the architect a
// second notice and posts no second message (record.ReturnCounts.CapTold).
func TestTesterFailsAndConflictRoundsCountTowardTheCap(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(3)
	seedWorkBackIssue(t, pool, conflictedHead)
	seedReturnCounts(t, pool, "LEGION-208", record.ReturnCounts{Rounds: 2})

	marksConflicting(t, pool, engine, conflictedHead)
	if got := conflictingHead(t, pool); got != conflictedHead {
		t.Fatalf("the record holds %q conflicting, want %q: the moves below are made at the confirmed conflict", got, conflictedHead)
	}
	architectMovesBack(t, pool, engine, phase.Implementing)
	if rounds := implementerRounds(t, pool); rounds != 2 {
		t.Fatalf("after the architect's own move back rounds = %d, want the seeded 2: a worker's own move back opens no round", rounds)
	}

	testerFails(t, pool, engine, "1")
	if rounds := implementerRounds(t, pool); rounds != 3 {
		t.Fatalf("after the tester's fail rounds = %d, want 3: a tester's fail opens a round", rounds)
	}
	counts := capCounts(3, 3)
	messages, blocked := capPosts(t, pool)
	if len(messages) != 1 || !strings.HasPrefix(messages[0], counts) || blocked != 1 {
		t.Fatalf("the tester's fail at the cap posted %q and %d pr-blocked notices, want one message opening with %q and one notice", messages, blocked, counts)
	}

	asksMergeAfterTechnicalReview(t, pool, engine, "1", conflictedHead)
	reviewAppRequestsChanges(t, pool, engine, "1", conflictedHead)
	if rounds := implementerRounds(t, pool); rounds != 4 {
		t.Fatalf("after the request for changes under the open merge request rounds = %d, want 4: a round at a conflicting head counts", rounds)
	}
	posted := messages
	messages, blocked = capPosts(t, pool)
	if !slices.Equal(messages, posted) || blocked != 2 {
		t.Fatalf("the round after the cap posted %q and %d pr-blocked notices, want still the one message %q and a second notice", messages, blocked, posted)
	}
	second := "task default: Issue reached review_round_cap=3: 4 rounds counted. " + stalledWorkWords
	if notices := noticesOf(t, pool, "LEGION-208", "pr-blocked"); len(notices) != 2 || notices[1].Reason != second {
		t.Fatalf("the pr-blocked notices = %+v, want the second carrying %q", notices, second)
	}
	if pass := implementerPass(t, pool); pass != 3 {
		t.Fatalf("the three moves back counted %d passes, want 3: the pass rises on every one of them", pass)
	}
}
