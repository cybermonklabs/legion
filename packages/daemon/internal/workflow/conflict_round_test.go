package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// The cap bounds a loop of rejected work. Only an open, unwithdrawn merge request at the
// current head excuses a round. recordPass uses the same rule for the work-back pair.
//
// The conflict is a confirmed one, two CONFLICTING reads of the head a minute apart
// (marksConflicting), and it moves no issue (dispatch://INFRA-4374 R1): every move at the
// conflicting head is a role's. Three are made here: a worker's own backward move
// (TriggerBackward, request_backward_move), here the architect's from accepting, a tester's fail
// at that same head, and the review App's request for changes at it, made after the reviewer's
// technical review there and the read after it asked the implementer to merge main forward
// (asksMergeAfterTechnicalReview). Each raises the implementer's pass, because a completion's key
// is built from that number (record.PhaseRow.Pass, api/handoff.go), and the review's is the only
// one of the three that opens a review round at all - the cap counts rounds, which a review that
// requested changes opens, as does the fail of a step of the type review whose agent is not the
// owner (recordRound). That round is a conflict round, so with review_round_cap=3 and two counted
// rounds already behind the issue the three moves write no cap message and no pr-blocked notice.
//
// The move into implementing drops the merge request, and the implementer's forward merge moves
// the recorded head. The review App's request for changes at the new head is the first counted
// round since: no merge request is open, so nothing excuses it, it is the third counted round,
// and the cap's message names both numbers.
//
// The issue then stands at the cap, where a conflict round still costs nothing: it posts no
// second message and no second pr-blocked notice, since a notice is how a round counts - the
// architect is woken to decide it - and the counted number the round leaves is the one the
// message already on the issue names. The counted round after it posts no message and prompts
// nobody, since the cap's message and its prompts go once for each value review_round_cap holds
// (recordRound, record.PhaseRow.CapTold) and this row told the value 3 when it reached it; it is
// counted, and so it sends the architect a second pr-blocked notice, which names no prompt.
func TestConflictRoundsCostTheCapNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(3)
	seedWorkBackIssue(t, pool, conflictedHead)
	// Two rounds a reviewer asked for stand behind the issue already, so the cap is one counted
	// round away: anything the three moves at the conflicting head counted would reach it.
	seedReturnCounts(t, pool, "LEGION-208", record.ReturnCounts{Rounds: 2})

	// The daemon's two reads of GitHub confirm the head conflicting while the issue stands in
	// implementing, and the architect's own move back from accepting is the first move at it.
	marksConflicting(t, pool, engine, conflictedHead)
	if got := conflictingHead(t, pool); got != conflictedHead {
		t.Fatalf("the record holds %q conflicting, want %q: the moves below are made at the confirmed conflict", got, conflictedHead)
	}
	architectMovesBack(t, pool, engine, phase.Implementing)
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("the architect's move back left the issue in %s, want implementing", got)
	}

	// A tester's fail at that same head, and the review App's request for changes at it once the
	// reviewer's technical review has asked the implementer to merge main forward. The first opens
	// no review round, the second opens one and it is a conflict round.
	testerFails(t, pool, engine, "1")
	asksMergeAfterTechnicalReview(t, pool, engine, "1", conflictedHead)
	reviewAppRequestsChanges(t, pool, engine, "1", conflictedHead)

	if pass := implementerPass(t, pool); pass != 3 {
		t.Fatalf("the three moves at the conflicting head counted %d passes, want 3: every move back raises the pass, a conflict round among them", pass)
	}
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 3 || conflicts != 1 {
		t.Fatalf("rounds = %d of which %d conflict rounds, want the seeded two plus the review's own round, that one excused by the open merge request: the architect's move and the tester's fail open no review round at all", rounds, conflicts)
	}
	if messages, blocked := capPosts(t, pool); len(messages) != 0 || blocked != 0 {
		t.Fatalf("the moves at the conflicting head posted %q and %d pr-blocked notices, want neither: two rounds are counted, and the cap is 3", messages, blocked)
	}

	// The move into implementing dropped the merge request, and the implementer answers the
	// conflict with one forward merge, which moves the recorded head. Nothing writes the mark here,
	// and no merge request is open to excuse the next round.
	mergesForward(t, pool, engine, conflictedHead, mergedHead, time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC))
	if got := recordedHead(t, pool); got != mergedHead {
		t.Fatalf("after the forward merge the record holds head %q, want %q", got, mergedHead)
	}
	if got := conflictingHead(t, pool); got != conflictedHead {
		t.Fatalf("after the forward merge the record holds %q conflicting, want the old head %q kept: nothing writes the mark when the head moves", got, conflictedHead)
	}
	if forward := recordedPR(t, pool, "LEGION-208").MergeForward; forward != nil {
		t.Fatalf("after the move into implementing the record holds the merge request %+v, want none: the move into implementing drops it", forward)
	}

	reviewerRequestsChanges(t, pool, engine, "2", mergedHead)
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("the review App's request for changes left the issue in %s, want implementing", got)
	}
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 4 || conflicts != 1 {
		t.Fatalf("rounds = %d of which %d conflict rounds, want 4 and the same 1: the round at the merged head is counted", rounds, conflicts)
	}
	counts := capCounts(3, 3, 1)
	messages, blocked := capPosts(t, pool)
	if len(messages) != 1 || !strings.HasPrefix(messages[0], counts) || blocked != 1 {
		t.Fatalf("the cap posted %q and %d pr-blocked notices, want one message opening with %q and one notice", messages, blocked, counts)
	}

	// The issue now stands at the cap. A conflict round made there costs nothing either: it posts
	// nothing, because the counted number it leaves is the one the message above already names,
	// and a second pr-blocked notice would wake the architect to decide a round nobody spent.
	marksConflicting(t, pool, engine, mergedHead)
	asksMergeAfterTechnicalReview(t, pool, engine, "3", mergedHead)
	reviewAppRequestsChanges(t, pool, engine, "3", mergedHead)
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 5 || conflicts != 2 {
		t.Fatalf("rounds = %d of which %d conflict rounds, want 5 and 2: a conflict round made at the cap is excused like the one before it", rounds, conflicts)
	}
	if messages, blocked := capPosts(t, pool); len(messages) != 1 || blocked != 1 {
		t.Fatalf("the conflict round made at the cap posted %q and %d pr-blocked notices, want only the one message and the one notice the counted round before it wrote", messages, blocked)
	}

	// The next counted round is counted: it posts no second message, since the cap's message goes
	// once for each value review_round_cap holds and this row told the value 3 on the round that
	// reached it, and it sends the architect a second pr-blocked notice, one for each counted round
	// at or above the cap, whose reason names the rounds counted and no prompt.
	mergesForward(t, pool, engine, mergedHead, remergedHead, time.Date(2026, 9, 24, 1, 0, 0, 0, time.UTC))
	reviewerRequestsChanges(t, pool, engine, "4", remergedHead)
	if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 6 || conflicts != 2 {
		t.Fatalf("rounds = %d of which %d conflict rounds, want 6 and the same 2: the round at the remerged head is counted", rounds, conflicts)
	}
	posted := messages
	messages, blocked = capPosts(t, pool)
	if !slices.Equal(messages, posted) || blocked != 2 {
		t.Fatalf("the counted round after the conflict round posted %q and %d pr-blocked notices, want still the one message %q and a second notice: the cap's message goes once for each value it holds, and a notice at each counted round at or above it", messages, blocked, posted)
	}
	second := "task default: Issue reached review_round_cap=3: 4 rounds counted, 2 conflict rounds not counted. " + stalledWorkWords
	if notices := noticesOf(t, pool, "LEGION-208", "pr-blocked"); len(notices) != 2 || notices[1].Reason != second {
		t.Fatalf("the pr-blocked notices = %+v, want the second carrying %q: four rounds counted, the two conflict rounds left out, and no prompt named", notices, second)
	}
	if pass := implementerPass(t, pool); pass != 6 {
		t.Fatalf("the six moves back counted %d passes, want 6: the pass rises on every one of them, counted or excused", pass)
	}
}

// What ends the exemption, and what does not. The exemption is the merge request's, not the
// conflict mark's: a round is excused only while the record holds the open, unwithdrawn merge
// request of the pull request's own head (recordRound, record.OpenMergeForward). So the merge
// forward landing ends it, since it moves the recorded head off the head the request names, and so
// does a move into testing, which withdraws the implementer's request (mergeForwardOnEntry). A
// read that judges the head mergeable clears the mark. UNKNOWN preserves it. Neither ends the
// request or its exemption.
//
// Every row confirms the conflict from implementing, with a base that requires no check, where a
// confirmed conflict needs no merge, so the two reads record their judgement and ask and move
// nothing (workflow's mergeability, classify.ConflictNeedsMerge). The reviewer's technical review
// at the head and the read after it then ask the implementer for the merge
// (asksMergeAfterTechnicalReview). The round itself is the review App's request for changes,
// because that is what opens a review round at all in this release (recordRound).
func TestAConflictRoundIsExcusedOnlyWhileItsMergeRequestIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// clearing is what happens between the merge request and the round; no fact at all for
		// the row that pins a round under the open request itself as excused.
		clearing intake.Fact
		// head is the pull request's recorded head when the review requests changes, and excused
		// whether the round it opens is a conflict round.
		head    string
		excused bool
	}{
		{
			name: "the merge forward lands",
			clearing: intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
				Before: conflictedHead, Sender: "implementer", HeadSHA: mergedHead, UpdatedAt: time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC)},
			head: mergedHead,
		},
		{
			name: "the reviewer's own move back to testing, which withdraws the request",
			clearing: intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Testing,
				Reason: "the change needs another pass first"},
			head: conflictedHead,
		},
		{
			name:     "a read that judges the same head mergeable",
			clearing: intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictedHead, Mergeable: record.MergeabilityMergeable},
			head:     conflictedHead,
			excused:  true,
		},
		{
			name:     "a read of UNKNOWN between the merge request and the round",
			clearing: intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictedHead, Mergeable: record.MergeabilityUnknown},
			head:     conflictedHead,
			excused:  true,
		},
		{
			name:    "nothing: the round is opened under the open merge request itself",
			head:    conflictedHead,
			excused: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := workBackEngine(3)
			seedWorkBackIssue(t, pool, conflictedHead)

			marksConflicting(t, pool, engine, conflictedHead)
			asksMergeAfterTechnicalReview(t, pool, engine, "1", conflictedHead)
			if rounds := implementerRounds(t, pool); rounds != 0 {
				t.Fatalf("the reads, the technical review and the merge request counted %d rounds, want none: none of them moves the issue", rounds)
			}
			if tc.clearing != nil {
				applyRefusingNothing(t, pool, engine, tc.clearing)
			}
			if got := recordedHead(t, pool); got != tc.head {
				t.Fatalf("the recorded head is %q, want %q", got, tc.head)
			}

			reviewerRequestsChanges(t, pool, engine, "1", tc.head)
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("the review App's request for changes left the issue in %s, want implementing", got)
			}
			wantConflicts := 0
			if tc.excused {
				wantConflicts = 1
			}
			if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 1 || conflicts != wantConflicts {
				t.Fatalf("after the review App's request for changes rounds = %d of which %d conflict rounds, want 1 and %d", rounds, conflicts, wantConflicts)
			}
		})
	}
}
