package workflow

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// personApprovalAt is a person's approval of head - an account with write access to the
// repository, delivered by its webhook, with no Legion footer - submitted at submitted.
func personApprovalAt(head string, submitted time.Time) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: head,
		Author: "a-writer", AuthorCanWrite: true, Body: "Approved by an agent on its owner's account.", SubmittedAt: submitted}
}

// reviewerCompletesAt is the reviewer's completion of its round, naming commit as the head it
// read ("" for none).
func reviewerCompletesAt(commit string) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", Commit: commit, HandoffRecord: "review-1", HandoffVersion: 1}
}

// A person's approval ends the review round only once the reviewer has completed the round at the
// approved head. An agent can submit an approval on a person's account, and it reads as the
// person's: had it ended the round before the reviewer completed, a head the reviewer never
// approved would go on to accepting, or to the retro and the merge where no acceptance step
// follows. So the approval waits in reviewing, and neither a clean read of the head by GitHub nor
// the pull request's merge ends the round. The reviewer's own review that follows is the newest
// deciding one, so it decides the round: its request for changes sends the work back, and its
// approval ends the round with no completion. The reviewer's completion at the approved head with
// no review of its own ends the round on the person's approval.
func TestAPersonsApprovalEndsTheRoundOnlyOnceTheReviewerCompletes(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// waiting is what comes after the approval and leaves the round waiting.
		waiting []intake.Fact
		then    intake.Fact
		want    phase.Phase
	}{
		{name: "the reviewer completes", then: reviewerCompletesAt(headOne), want: phase.Accepting},
		{name: "the reviewer requests changes", then: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "changes_requested",
			CommitID: headOne, Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headOne), SubmittedAt: submitted.Add(time.Minute)}, want: phase.Implementing},
		{name: "the reviewer approves", then: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "approved",
			CommitID: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: submitted.Add(time.Minute)}, want: phase.Accepting},
		{name: "the pull request merges, then the reviewer completes",
			waiting: []intake.Fact{intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: headOne}},
			then:    reviewerCompletesAt(headOne), want: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			apply("a person's approval", personApprovalAt(headOne, submitted))
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after a person's approval of the head the issue is in %s, want reviewing: the reviewer has not completed", got)
			}
			if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne || !got.Person {
				t.Fatalf("the round's decision = %+v, want the person's approval of %s", got, headOne)
			}
			waiting := append([]intake.Fact{intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}}, tc.waiting...)
			for i, fact := range waiting {
				apply("a fact the round waits through", fact)
				if got := issuePhase(t, pool); got != phase.Reviewing {
					t.Fatalf("after the fact %d the round waits through (%T) the issue is in %s, want reviewing: the reviewer has not completed", i, fact, got)
				}
			}
			apply(tc.name, tc.then)
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after %s the issue is in %s, want %s", tc.name, got, tc.want)
			}
		})
	}
}

// A completion counts for a person's approval only where it names the approved head: the reviewer
// read head A, a push moved the pull request to B, and a person approved B. The reviewer's own
// review of A is set aside, since its footer names a head the pull request has left, and a
// completion at A, or at no head, says the reviewer never read B. So the round stays in reviewing,
// stuck on code the reviewer has not read, and the architect is told once, with both heads. The
// reviewer's own approval of B then ends the round.
func TestAPersonsApprovalOfAHeadTheReviewerDidNotReadStaysStuck(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		commit string
		told   string
	}{
		{name: "the reviewer completes at the head before the push", commit: headOne, told: "completed its round at " + headOne},
		{name: "the reviewer completes at no head", commit: "", told: "completed its round at no head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			apply("the push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"})
			apply("the new head", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})
			apply("a person's approval of the new head", personApprovalAt(headTwo, submitted))
			apply("the reviewer's approval of the head it read", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "approved",
				CommitID: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: submitted.Add(time.Minute)})
			complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(tc.commit))
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the reviewer completed at %q the issue is in %s, want reviewing: the reviewer never read %s", tc.commit, got, headTwo)
			}
			told := reviewStuckNotices(t, pool)
			if len(told) != 1 || !strings.Contains(told[0].Reason, "a person approved head "+headTwo) || !strings.Contains(told[0].Reason, tc.told) {
				t.Fatalf("review-stuck notices %+v, want one naming the person's approval of %s and %q", told, headTwo, tc.told)
			}
			apply("the reviewer's approval of the new head", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 3, State: "approved",
				CommitID: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo), SubmittedAt: submitted.Add(2 * time.Minute)})
			apply("GitHub's clean read of the new head", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after the reviewer's approval of %s the issue is in %s, want accepting", headTwo, got)
			}
		})
	}
}

// A person's approval that comes after the reviewer completed at the approved head ends the round
// at once. One of a head GitHub answers `behind` for, with the head's own checks not concluded,
// tells nobody before the completion, and the completion leaves it waiting on GitHub as any
// approval of that head waits.
func TestAPersonsApprovalAfterTheCompletionEndsTheRoundAndOneOfABehindHeadWaits(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	t.Run("the reviewer completed first", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		apply("a person's approval", personApprovalAt(headOne, submitted))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after the completion and then a person's approval the issue is in %s, want accepting", got)
		}
	})
	t.Run("GitHub answers behind while the approval waits", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		apply("a person's approval", personApprovalAt(headOne, submitted))
		apply("GitHub's read of the head", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind})
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("review-stuck notices %+v before the completion, want none: the approval waits for the reviewer", told)
		}
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("after the completion the issue is in %s, want reviewing: GitHub answers the head behind", got)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("review-stuck notices %+v after the completion, want none: the head's own checks have not concluded, so the round waits quietly", told)
		}
	})
}

// headlessApprovalLine is the line the workflow logs once for a person's approval whose webhook
// carried no commit_id (refusesRound).
const headlessApprovalLine = "workflow: a review decides nothing: a person's approval names no commit"

// storedReviewerDecision is the reviewer's decision column of LEGION-208 as stored, "" for none,
// read without the record's decoder.
func storedReviewerDecision(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var cell string
	if err := pool.QueryRow(t.Context(), `select coalesce(decision::text, '') from phases where issue = 'LEGION-208' and role = 'reviewer'`).Scan(&cell); err != nil {
		t.Fatalf("read the reviewer's stored decision: %v", err)
	}
	return cell
}

// assertStoredHeadlessRefusal fails t unless cell, a decision column as stored, is the refusal of a
// person's approval that names no commit: an empty state, no body, head or person, and the reason
// record.HeadlessApprovalRefused. It reads the JSON itself, since the record's decoder reads a
// stored approval at no head as that same refusal.
func assertStoredHeadlessRefusal(t *testing.T, cell, of string) {
	t.Helper()
	var stored map[string]any
	if err := json.Unmarshal([]byte(cell), &stored); err != nil {
		t.Fatalf("%s's stored decision %q is no JSON object: %v", of, cell, err)
	}
	if stored["state"] != "" || stored["refused"] != record.HeadlessApprovalRefused {
		t.Errorf("%s's stored decision = %s, want an empty state and the refusal %q", of, cell, record.HeadlessApprovalRefused)
	}
	for _, key := range []string{"body", "head", "person"} {
		if _, held := stored[key]; held {
			t.Errorf("%s's stored decision = %s, want no %s", of, cell, key)
		}
	}
}

// A person's approval whose webhook carries no commit_id names no head, so it approves no code. It
// decides nothing, as a review the review App posted at a head the pull request has left decides
// nothing, and the workflow logs one line for it. The round keeps no decision, so the reviewer's
// completion is taken, and the round that completion leaves undecided is stuck on that: one notice
// tells the architect, naming the approval set aside. A person's approval of the head, its commit_id
// given, then ends the round. The control is that same approval with its commit_id from the start:
// it decides the round, which ends at the reviewer's completion.
func TestAPersonsApprovalThatNamesNoCommitDecidesNothing(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		commit string
	}{
		{name: "the approval names no commit", commit: ""},
		{name: "the approval names the head", commit: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			var logs testlog.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
			apply := applyFacts(t, pool, engine)
			mustTake(t, "a person's approval", apply("a person's approval", personApprovalAt(tc.commit, submitted)))
			got := reviewerDecision(t, pool)
			logged := strings.Count(logs.String(), headlessApprovalLine)
			if tc.commit != "" {
				if got == nil || got.State != "approved" || got.Head != headOne || !got.Person || logged != 0 {
					t.Fatalf("the round's decision = %+v and %d set-aside lines, want the person's approval of %s and none", got, logged, headOne)
				}
				if result := complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne)); result.Refusal != nil {
					t.Fatalf("the reviewer's completion at %s is refused: %+v", headOne, result.Refusal)
				}
				if at := issuePhase(t, pool); at != phase.Accepting {
					t.Fatalf("after the reviewer's completion the issue is in %s, want accepting: the person approved the head it read", at)
				}
				return
			}
			if got != nil && (got.State != "" || got.Head != "" || got.Person) {
				t.Errorf("the round's decision = %+v, want none: an approval that names no commit approves no head", got)
			}
			assertStoredHeadlessRefusal(t, storedReviewerDecision(t, pool), "the reviewer's row")
			if got == nil || !strings.Contains(got.Refused, "a person's approval names no commit") {
				t.Errorf("the round's decision = %+v, want the approval's refusal kept for the stuck notice", got)
			}
			if logged != 1 {
				t.Errorf("logs = %s, want one line %q", logs.String(), headlessApprovalLine)
			}
			if result := complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne)); result.Refusal != nil {
				t.Fatalf("the reviewer's completion at %s is refused: %+v", headOne, result.Refusal)
			}
			if at := issuePhase(t, pool); at != phase.Reviewing {
				t.Fatalf("after the reviewer's completion the issue is in %s, want reviewing: nothing approved the head", at)
			}
			told := reviewStuckNotices(t, pool)
			if len(told) != 1 || !strings.Contains(told[0].Reason, "with no review that decides it") ||
				!strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") {
				t.Errorf("review-stuck notices %+v, want one telling that no review decides the round and naming the approval set aside", told)
			}
			if logged = strings.Count(logs.String(), headlessApprovalLine); logged != 1 {
				t.Errorf("%d set-aside lines after the completion, want the one the approval logged", logged)
			}
			again := personApprovalAt(headOne, submitted.Add(time.Minute))
			again.ID = 2
			apply("a person's approval of the head", again)
			if at := issuePhase(t, pool); at != phase.Accepting {
				t.Fatalf("after a person's approval of %s the issue is in %s, want accepting", headOne, at)
			}
		})
	}
}

// A person's approval that names no commit changes no decision the round already holds, whatever
// came before it, and is told apart from a review set aside for its author. After a person's
// approval of the head it leaves that approval standing, so the reviewer's completion ends the
// round. After the reviewer's completion, which told the architect the round is undecided, it tells
// nothing again and keeps only its refusal, so a person's approval of the head then ends the round.
// A stranger's approval that names no commit is set aside for its author, not as one that names no
// commit, and the stuck notice names no review set aside.
func TestAPersonsApprovalThatNamesNoCommitChangesNoDecisionTheRoundHolds(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	headless := personApprovalAt("", submitted.Add(time.Minute))
	headless.ID = 2
	t.Run("after a person's approval of the head", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		var logs testlog.Buffer
		engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
		apply := applyFacts(t, pool, engine)
		apply("a person's approval of the head", personApprovalAt(headOne, submitted))
		mustTake(t, "a person's approval that names no commit", apply("a person's approval that names no commit", headless))
		if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne || !got.Person || got.Refused != "" {
			t.Fatalf("the round's decision = %+v, want the person's approval of %s, with no refusal", got, headOne)
		}
		if logged := strings.Count(logs.String(), headlessApprovalLine); logged != 1 {
			t.Errorf("logs = %s, want one line %q", logs.String(), headlessApprovalLine)
		}
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		if at := issuePhase(t, pool); at != phase.Accepting {
			t.Fatalf("after the reviewer's completion the issue is in %s, want accepting: a person approved the head it read", at)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Errorf("review-stuck notices %+v, want none", told)
		}
	})
	t.Run("after the reviewer's completion", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		var logs testlog.Buffer
		engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
		apply := applyFacts(t, pool, engine)
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		if told := reviewStuckNotices(t, pool); len(told) != 1 {
			t.Fatalf("review-stuck notices %+v after the completion, want one: no review decides the round", told)
		}
		mustTake(t, "a person's approval that names no commit", apply("a person's approval that names no commit", headless))
		if at := issuePhase(t, pool); at != phase.Reviewing {
			t.Fatalf("after a person's approval that names no commit the issue is in %s, want reviewing", at)
		}
		if got := reviewerDecision(t, pool); got == nil || got.State != "" || got.Head != "" || got.Person ||
			!strings.Contains(got.Refused, "a person's approval names no commit") {
			t.Errorf("the round's decision = %+v, want no decision and the approval's refusal", got)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 1 {
			t.Errorf("review-stuck notices %+v, want still the one: the round is stuck as it was", told)
		}
		if logged := strings.Count(logs.String(), headlessApprovalLine); logged != 1 {
			t.Errorf("logs = %s, want one line %q", logs.String(), headlessApprovalLine)
		}
		again := personApprovalAt(headOne, submitted.Add(2*time.Minute))
		again.ID = 3
		apply("a person's approval of the head", again)
		if at := issuePhase(t, pool); at != phase.Accepting {
			t.Fatalf("after a person's approval of %s the issue is in %s, want accepting", headOne, at)
		}
	})
	t.Run("a stranger's", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		var logs testlog.Buffer
		engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
		apply := applyFacts(t, pool, engine)
		stranger := headless
		stranger.AuthorCanWrite = false
		mustTake(t, "a stranger's approval that names no commit", apply("a stranger's approval that names no commit", stranger))
		if got := reviewerDecision(t, pool); got != nil {
			t.Errorf("the round's decision = %+v, want none", got)
		}
		if logged := strings.Count(logs.String(), headlessApprovalLine); logged != 0 ||
			!strings.Contains(logs.String(), "a review decides nothing: its author is neither the review App nor an account with write access") {
			t.Errorf("logs = %s, want the line for its author and none %q", logs.String(), headlessApprovalLine)
		}
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		if told := reviewStuckNotices(t, pool); len(told) != 1 || strings.Contains(told[0].Reason, "set aside") {
			t.Errorf("review-stuck notices %+v, want one that names no review set aside", told)
		}
	})
}

// A review the review App submitted decides on the head the daemon posted it at, never on GitHub's
// commit_id, so the reviewer's own approval whose webhook carries no commit_id still ends the round,
// and it is not set aside as a person's approval that names no commit.
func TestTheReviewersOwnApprovalWithNoCommitIDDecidesOnTheDaemonsRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	var logs testlog.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	apply := applyFacts(t, pool, engine)
	apply("the reviewer's approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", Author: testReviewApp,
		Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if at := issuePhase(t, pool); at != phase.Accepting {
		t.Fatalf("after the reviewer's own approval the issue is in %s, want accepting", at)
	}
	if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne || got.Person || got.Refused != "" {
		t.Errorf("the round's decision = %+v, want the reviewer's approval of %s", got, headOne)
	}
	if logged := strings.Count(logs.String(), headlessApprovalLine); logged != 0 {
		t.Errorf("logs = %s, want no line %q", logs.String(), headlessApprovalLine)
	}
}

// A person's approval that names no commit decides nothing on a linked pull request either: the
// linked pull request keeps the approval's refusal as its own decision, written so in its row and
// not as an approval the record reads as a refusal, the reviewer's completion leaves the round
// stuck with one notice that names that pull request and the approval set aside, and a person's
// approval of the linked head, its commit_id given, then ends the round.
func TestAPersonsApprovalThatNamesNoCommitOnALinkedPullRequestDecidesNothing(t *testing.T) {
	t.Parallel()
	pool, engine, apply, root := reviewingWithLink(t)
	submitted := time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC)
	mustTake(t, "a person's approval of the own head", apply("own", personApprovalAt(headOne, submitted)))
	linked := personApprovalAt("", submitted.Add(time.Minute))
	linked.Repo, linked.Number, linked.ID = deployLink.Repo, deployLink.Number, 2
	mustTake(t, "a person's approval of "+linkedPR+" that names no commit", apply("linked-headless", linked))
	if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.State != "" ||
		pr.ReviewDecision.Head != "" || pr.ReviewDecision.Person || !strings.Contains(pr.ReviewDecision.Refused, "a person's approval names no commit") {
		t.Errorf("%s = %+v, want no decision and the approval's refusal", linkedPR, pr)
	}
	var cell string
	if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
		deployLink.Repo, deployLink.Number).Scan(&cell); err != nil {
		t.Fatalf("read %s's stored decision: %v", linkedPR, err)
	}
	assertStoredHeadlessRefusal(t, cell, linkedPR)
	mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
	stillOpen(t, pool, root.Key, phase.Reviewing, "the reviewer's completion with no decision of "+linkedPR)
	if told := reviewStuckNotices(t, pool); len(told) != 1 || !strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") ||
		!strings.Contains(told[0].Reason, linkedPR) {
		t.Errorf("review-stuck notices %+v, want one naming %s and the approval set aside", told, linkedPR)
	}
	linked.CommitID, linked.ID, linked.SubmittedAt = reviewLinkedHead, 3, submitted.Add(2*time.Minute)
	mustTake(t, "a person's approval of "+linkedPR+"'s head", apply("linked-headed", linked))
	stillOpen(t, pool, root.Key, phase.Accepting, "a person's approval of both heads")
}

// Keep literal stored JSON independent of the current encoder so the test checks the storage format.
const legacyHeadlessApproval = `{"body": "Approved by an agent on its owner's account.", "state": "approved", "person": true}`

func TestAPersonsApprovalAnEarlierReleaseStoredAtNoHeadDecidesNothing(t *testing.T) {
	t.Parallel()
	t.Run("on the reviewer's row", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		if tag, err := pool.Exec(t.Context(), `update phases set decision = $1::jsonb where issue = 'LEGION-208' and role = 'reviewer'`, legacyHeadlessApproval); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store the earlier release's decision: %v, %d rows", err, tag.RowsAffected())
		}
		if got := reviewerDecision(t, pool); got == nil || got.State != "" || got.Head != "" || got.Person || got.Body != "" ||
			!strings.Contains(got.Refused, "a person's approval names no commit") {
			t.Errorf("the round's decision = %+v, want no decision and the approval's refusal", got)
		}
		mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
		if at := issuePhase(t, pool); at != phase.Reviewing {
			t.Fatalf("after the reviewer's completion the issue is in %s, want reviewing: nothing approved the head", at)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 1 || !strings.Contains(told[0].Reason, "with no review that decides it") ||
			!strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") {
			t.Errorf("review-stuck notices %+v, want one telling that no review decides the round and naming the approval set aside", told)
		}
		assertStoredHeadlessRefusal(t, storedReviewerDecision(t, pool), "the reviewer's row after the completion")
		again := personApprovalAt(headOne, time.Date(2026, 9, 23, 0, 2, 0, 0, time.UTC))
		again.ID = 2
		mustTake(t, "a person's approval of the head", applyFacts(t, pool, engine)("headed", again))
		if at := issuePhase(t, pool); at != phase.Accepting {
			t.Fatalf("after a person's approval of %s the issue is in %s, want accepting", headOne, at)
		}
	})
	t.Run("on a linked pull request", func(t *testing.T) {
		pool, engine, apply, root := reviewingWithLink(t)
		submitted := time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC)
		mustTake(t, "a person's approval of the own head", apply("own", personApprovalAt(headOne, submitted)))
		if tag, err := pool.Exec(t.Context(), `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`,
			legacyHeadlessApproval, deployLink.Repo, deployLink.Number); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store the earlier release's decision of %s: %v, %d rows", linkedPR, err, tag.RowsAffected())
		}
		if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.State != "" ||
			pr.ReviewDecision.Person || !strings.Contains(pr.ReviewDecision.Refused, "a person's approval names no commit") {
			t.Errorf("%s = %+v, want no decision and the approval's refusal", linkedPR, pr)
		}
		mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
		stillOpen(t, pool, root.Key, phase.Reviewing, "the reviewer's completion with no decision of "+linkedPR)
		if told := reviewStuckNotices(t, pool); len(told) != 1 || !strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") ||
			!strings.Contains(told[0].Reason, linkedPR) {
			t.Errorf("review-stuck notices %+v, want one naming %s and the approval set aside", told, linkedPR)
		}
		headed := personApprovalAt(reviewLinkedHead, submitted.Add(time.Minute))
		headed.Repo, headed.Number, headed.ID = deployLink.Repo, deployLink.Number, 2
		mustTake(t, "a person's approval of "+linkedPR+"'s head", apply("linked-headed", headed))
		stillOpen(t, pool, root.Key, phase.Accepting, "a person's approval of both heads")
	})
}

// Remove notices emitted while arranging the completed-round fixture.
func dropReviewStuckNotices(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'notice' and payload->>'kind' = 'review-stuck'`); err != nil {
		t.Fatalf("drop the review-stuck notices: %v", err)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("review-stuck notices %+v after the drop, want none", told)
	}
}

// sweepAnHourOn runs the entry sweep twice on engine, its clock an hour on, past the completion's
// bound (classify.NullMergeableTellAfter), and says whether a sweep was due before each.
func sweepAnHourOn(t *testing.T, pool *pgxpool.Pool, engine *Engine, check func(sweep int)) (dueBefore [2]bool) {
	t.Helper()
	later := engine.now().Add(time.Hour)
	engine.cfg.Clock = func() time.Time { return later }
	apply := applyFacts(t, pool, engine)
	for sweep := range dueBefore {
		dueBefore[sweep] = deferredReviewDue(t, pool, record.NewStore(), engine.cfg.Project, later)
		mustTake(t, "the entry sweep", apply("sweep-"+string(rune('1'+sweep)), intake.EntrySweep{}))
		check(sweep)
	}
	return dueBefore
}

// The entry sweep tells, once, a round whose reviewer completed while a person's approval stored
// with no head held it, on the reviewer's row or on a linked pull request: the record reads that
// approval as set aside, so the round is stuck, and no fact tells it, since the read made it stuck
// before any fact came. The sweep writes the stored approval as the record reads it, so a second
// sweep reads nothing. The control is a round whose stored approval names its head: the sweep
// reads no such row and leaves it as stored.
func TestTheEntrySweepTellsARoundAStoredApprovalAtNoHeadHoldsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stored string
	}{
		{name: "on the reviewer's row", stored: legacyHeadlessApproval},
		{name: "the control: an approval of the head", stored: `{"body": "Approved.", "head": "` + headOne + `", "state": "approved", "person": true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
			dropReviewStuckNotices(t, pool)
			if tag, err := pool.Exec(t.Context(), `update phases set decision = $1::jsonb where issue = 'LEGION-208' and role = 'reviewer'`, tc.stored); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store the decision: %v, %d rows", err, tag.RowsAffected())
			}
			before := storedReviewerDecision(t, pool)
			control := tc.stored != legacyHeadlessApproval
			due := sweepAnHourOn(t, pool, engine, func(sweep int) {
				told := reviewStuckNotices(t, pool)
				switch {
				case control && len(told) != 0:
					t.Errorf("review-stuck notices %+v after sweep %d, want none", told, sweep+1)
				case !control && (len(told) != 1 || told[0].Summary != setAsideRoundSummary ||
					!strings.Contains(told[0].Reason, "with no review that decides it") ||
					!strings.Contains(told[0].Reason, "set aside - a person's approval names no commit")):
					t.Errorf("review-stuck notices %+v after sweep %d, want one naming the approval set aside", told, sweep+1)
				}
			})
			if want := [2]bool{!control, false}; due != want {
				t.Errorf("a sweep was due before each = %v, want %v", due, want)
			}
			if control {
				if after := storedReviewerDecision(t, pool); after != before {
					t.Errorf("the reviewer's stored decision = %s after the sweeps, want it as stored: %s", after, before)
				}
			} else {
				assertStoredHeadlessRefusal(t, storedReviewerDecision(t, pool), "the reviewer's row after the sweeps")
			}
			if at := issuePhase(t, pool); at != phase.Reviewing {
				t.Errorf("after the sweeps the issue is in %s, want reviewing", at)
			}
		})
	}
	t.Run("on a linked pull request", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := reviewingWithLink(t)
		mustTake(t, "a person's approval of the own head", apply("own", personApprovalAt(headOne, time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC))))
		mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
		dropReviewStuckNotices(t, pool)
		if tag, err := pool.Exec(t.Context(), `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`,
			legacyHeadlessApproval, deployLink.Repo, deployLink.Number); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store the decision of %s: %v, %d rows", linkedPR, err, tag.RowsAffected())
		}
		due := sweepAnHourOn(t, pool, engine, func(sweep int) {
			if told := reviewStuckNotices(t, pool); len(told) != 1 || told[0].Summary != setAsideRoundSummary ||
				!strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") || !strings.Contains(told[0].Reason, linkedPR) {
				t.Errorf("review-stuck notices %+v after sweep %d, want one naming %s and the approval set aside", told, sweep+1, linkedPR)
			}
		})
		if want := [2]bool{true, false}; due != want {
			t.Errorf("a sweep was due before each = %v, want %v", due, want)
		}
		var cell string
		if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
			deployLink.Repo, deployLink.Number).Scan(&cell); err != nil {
			t.Fatalf("read %s's stored decision: %v", linkedPR, err)
		}
		assertStoredHeadlessRefusal(t, cell, linkedPR+" after the sweeps")
		stillOpen(t, pool, root.Key, phase.Reviewing, "the sweeps")
	})
}

// A deferred technical-review notice that the entry sweep sends at its deadline retires, in the
// same transaction, each person's approval stored with no head on a pull request of the issue, so
// no later sweep, by this engine or one started afresh, tells the round a second time. The control
// is the deferred notice with no such approval: one notice too.
func TestADeferredNoticeRetiresAStoredLinkedApprovalAtNoHead(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		name := "a deferred notice alone"
		if stored {
			name = "a deferred notice and a stored linked approval"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine, apply, root := reviewingWithLink(t)
			engine.cfg.ReadMergeState = func(PullRequestKey) {}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, ConflictingHead: headOne, Failing: []string{}})
			mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
			if d := reviewerDecision(t, pool); d == nil || d.DeferredStuck == nil {
				t.Fatalf("the reviewer's decision = %+v after the completion, want a deferred notice", d)
			}
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("review-stuck notices %+v after the completion, want none: the notice waits", told)
			}
			if stored {
				if tag, err := pool.Exec(t.Context(), `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`,
					legacyHeadlessApproval, deployLink.Repo, deployLink.Number); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("store the decision of %s: %v, %d rows", linkedPR, err, tag.RowsAffected())
				}
			}
			later := engine.now().Add(time.Hour)
			engine.cfg.Clock = func() time.Time { return later }
			mustTake(t, "the first sweep", apply("sweep-1", intake.EntrySweep{}))
			if told := reviewStuckNotices(t, pool); len(told) != 1 || told[0].Summary != "the wait for a merge-state answer expired" {
				t.Errorf("review-stuck notices %+v after the first sweep, want the deferred one", told)
			}
			if stored {
				var cell string
				if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
					deployLink.Repo, deployLink.Number).Scan(&cell); err != nil {
					t.Fatalf("read %s's stored decision: %v", linkedPR, err)
				}
				assertStoredHeadlessRefusal(t, cell, linkedPR+" after the first sweep")
			}
			restarted := testEngine(config.DesignGateRootIssues, nil)
			restarted.cfg.Clock = func() time.Time { return later.Add(time.Minute) }
			mustTake(t, "a second sweep after a restart", applyFacts(t, pool, restarted)("sweep-2", intake.EntrySweep{}))
			if told := reviewStuckNotices(t, pool); len(told) != 1 {
				t.Errorf("review-stuck notices %+v after a second sweep, want still the one", told)
			}
		})
	}
}

// A round that a person's approval of the head ended before the entry sweep gets no review-stuck
// notice from the sweep, though the reviewer's row held a person's approval stored with no head
// when the reviewer completed.
func TestARoundAHeadedApprovalEndedBeforeTheSweepGetsNoNotice(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
	dropReviewStuckNotices(t, pool)
	if tag, err := pool.Exec(t.Context(), `update phases set decision = $1::jsonb where issue = 'LEGION-208' and role = 'reviewer'`, legacyHeadlessApproval); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the decision: %v, %d rows", err, tag.RowsAffected())
	}
	mustTake(t, "a person's approval of the head", applyFacts(t, pool, engine)("headed", personApprovalAt(headOne, time.Date(2026, 9, 23, 0, 2, 0, 0, time.UTC))))
	if at := issuePhase(t, pool); at != phase.Accepting {
		t.Fatalf("after a person's approval of %s the issue is in %s, want accepting", headOne, at)
	}
	later := engine.now().Add(time.Hour)
	engine.cfg.Clock = func() time.Time { return later }
	mustTake(t, "the entry sweep", applyFacts(t, pool, engine)("sweep", intake.EntrySweep{}))
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Errorf("review-stuck notices %+v after the sweep, want none: a person approved the head", told)
	}
}

// The entry sweep tells no round that is stuck the same way, at the same head, as it was with the
// approval stored (settleRound, stuckAs). A round told stuck when its reviewer completed, with a
// person's approval stored with no head on a linked pull request, keeps the completion's one notice
// after two sweeps, and the stored approval is written back as the refusal.
func TestTheEntrySweepTellsNoRoundAlreadyToldTheSameWay(t *testing.T) {
	t.Parallel()
	pool, engine, _, root := reviewingWithLink(t)
	mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
	if told := reviewStuckNotices(t, pool); len(told) != 1 {
		t.Fatalf("review-stuck notices %+v after the completion, want one: no review decides the round", told)
	}
	if tag, err := pool.Exec(t.Context(), `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`,
		legacyHeadlessApproval, deployLink.Repo, deployLink.Number); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the decision of %s: %v, %d rows", linkedPR, err, tag.RowsAffected())
	}
	due := sweepAnHourOn(t, pool, engine, func(sweep int) {
		if told := reviewStuckNotices(t, pool); len(told) != 1 {
			t.Errorf("review-stuck notices %+v after sweep %d, want only the completion's", told, sweep+1)
		}
	})
	if want := [2]bool{true, false}; due != want {
		t.Errorf("a sweep was due before each = %v, want %v", due, want)
	}
	var cell string
	if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
		deployLink.Repo, deployLink.Number).Scan(&cell); err != nil {
		t.Fatalf("read %s's stored decision: %v", linkedPR, err)
	}
	assertStoredHeadlessRefusal(t, cell, linkedPR+" after the sweeps")
	stillOpen(t, pool, root.Key, phase.Reviewing, "the sweeps")
}

// The entry sweep tells no round that the stored approval is not of. In a plan of two tasks, task
// b's reviewer completed with no review of b's own pull request, and another pull request of the
// issue holds a person's approval stored with no head. The sweep reads b's row for that approval
// and writes it back, but b's round does not hold that pull request, so it is stuck as before and
// is told nothing.
func TestTheEntrySweepTellsNoRoundTheStoredApprovalIsNotOf(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", Base: "main", HeadSHA: ownTaskHeadB, Failing: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 46,
		Branch: "fix/other", Base: "main", HeadSHA: "head-other", Failing: []string{}})
	if tag, err := pool.Exec(t.Context(), `update pull_requests set review_decision = $1::jsonb where repo = 'sjawhar/legion' and number = 46`,
		legacyHeadlessApproval); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the decision of sjawhar/legion#46: %v, %d rows", err, tag.RowsAffected())
	}
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agentClaim(t, "LEGION-208", "rev-b"),
		StepTask: "b", StepPlace: 3, Entry: 1, CompletedAt: engine.now().Add(-classify.NullMergeableTellAfter - time.Minute),
		HandoffRecord: "review-b", HandoffVersion: 1})
	if !deferredReviewDue(t, pool, record.NewStore(), engine.cfg.Project, engine.now()) {
		t.Fatalf("no sweep is due: the sweep would not read task b's row")
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return engine.expireDeferredReviews(t.Context(), tx)
	}); err != nil {
		t.Fatalf("expireDeferredReviews: %v", err)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Errorf("review-stuck notices %+v after the sweep, want none: task b's round is stuck as before", told)
	}
	var cell string
	if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where repo = 'sjawhar/legion' and number = 46`).Scan(&cell); err != nil {
		t.Fatalf("read sjawhar/legion#46's stored decision: %v", err)
	}
	assertStoredHeadlessRefusal(t, cell, "sjawhar/legion#46 after the sweep")
}

// A round whose completion this release took with a person's approval stored with no head on a
// linked pull request is told once, at the completion, which writes that approval back as the
// refusal it read, so no entry sweep tells the round again.
func TestTheCompletionWritesBackAStoredLinkedApprovalItJudged(t *testing.T) {
	t.Parallel()
	pool, engine, apply, root := reviewingWithLink(t)
	mustTake(t, "a person's approval of the own head", apply("own", personApprovalAt(headOne, time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC))))
	if tag, err := pool.Exec(t.Context(), `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`,
		legacyHeadlessApproval, deployLink.Repo, deployLink.Number); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the decision of %s: %v, %d rows", linkedPR, err, tag.RowsAffected())
	}
	mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
	if told := reviewStuckNotices(t, pool); len(told) != 1 || !strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") {
		t.Fatalf("review-stuck notices %+v after the completion, want one naming the approval set aside", told)
	}
	var cell string
	if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
		deployLink.Repo, deployLink.Number).Scan(&cell); err != nil {
		t.Fatalf("read %s's stored decision: %v", linkedPR, err)
	}
	assertStoredHeadlessRefusal(t, cell, linkedPR+" after the completion")
	due := sweepAnHourOn(t, pool, engine, func(sweep int) {
		if told := reviewStuckNotices(t, pool); len(told) != 1 {
			t.Errorf("review-stuck notices %+v after sweep %d, want only the completion's", told, sweep+1)
		}
	})
	if want := [2]bool{false, false}; due != want {
		t.Errorf("a sweep was due before each = %v, want %v", due, want)
	}
	stillOpen(t, pool, root.Key, phase.Reviewing, "the sweeps")
}

// A round that a person's approval stored with no head on the reviewer's row holds open after the
// completion is told once, whichever comes first: the entry sweep, or a person's comment, which
// settles the round and writes the approval back. A person's comment and a second approval that
// names no commit tell nothing more, and no sweep tells it again.
func TestAStoredApprovalAtNoHeadAfterTheCompletionIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, sweepFirst := range []bool{true, false} {
		name := "a person's comment first"
		if sweepFirst {
			name = "the entry sweep first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
			dropReviewStuckNotices(t, pool)
			if tag, err := pool.Exec(t.Context(), `update phases set decision = $1::jsonb where issue = 'LEGION-208' and role = 'reviewer'`, legacyHeadlessApproval); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store the decision: %v, %d rows", err, tag.RowsAffected())
			}
			facts := func() {
				apply := applyFacts(t, pool, engine)
				comment := personApprovalAt(headOne, engine.now().Add(time.Minute))
				comment.ID, comment.State, comment.Body = 5, "commented", "any news on this round?"
				mustTake(t, "a person's comment", apply("comment", comment))
				headless := personApprovalAt("", engine.now().Add(2*time.Minute))
				headless.ID = 6
				mustTake(t, "a person's approval that names no commit", apply("headless", headless))
			}
			if !sweepFirst {
				facts()
			}
			sweepAnHourOn(t, pool, engine, func(int) {})
			if sweepFirst {
				facts()
			}
			if told := reviewStuckNotices(t, pool); len(told) != 1 || !strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") {
				t.Errorf("review-stuck notices %+v, want one naming the approval set aside", told)
			}
			assertStoredHeadlessRefusal(t, storedReviewerDecision(t, pool), "the reviewer's row")
			if at := issuePhase(t, pool); at != phase.Reviewing {
				t.Errorf("the issue is in %s, want reviewing", at)
			}
		})
	}
}

// A repeated reviewer's completion tells, once, a round that a person's approval stored with no
// head held open untold, on a linked pull request or on the reviewer's own row: the completion
// judges the round against the round as it stood with the approval stored, finds it stuck in a new
// way and tells it, and the stored approval is written back, so a freshly started engine's later
// sweeps tell nothing. The control runs the entry sweep before the repeated completion: the sweep
// tells the round, and the completion tells nothing more.
func TestARepeatedCompletionTellsAnUntoldStoredRoundOnce(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{true, false} {
		for _, sweepFirst := range []bool{false, true} {
			name := "on the reviewer's row"
			if linked {
				name = "on a linked pull request"
			}
			if sweepFirst {
				name += ", the entry sweep first"
			} else {
				name += ", the repeated completion first"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var pool *pgxpool.Pool
				var engine *Engine
				if linked {
					var apply func(string, intake.Fact) intake.Result
					pool, engine, apply, _ = reviewingWithLink(t)
					mustTake(t, "a person's approval of the own head", apply("own", personApprovalAt(headOne, time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC))))
				} else {
					pool, engine = migratedPool(t), testEngine(config.DesignGateRootIssues, nil)
					seedReviewOf(t, pool, headOne, "green")
				}
				mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
				dropReviewStuckNotices(t, pool)
				stored := `update phases set decision = $1::jsonb where issue = 'LEGION-208' and role = 'reviewer'`
				var args []any
				if linked {
					stored = `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`
					args = []any{deployLink.Repo, deployLink.Number}
				}
				if tag, err := pool.Exec(t.Context(), stored, append([]any{legacyHeadlessApproval}, args...)...); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("store the decision: %v, %d rows", err, tag.RowsAffected())
				}
				later := engine.now().Add(time.Hour)
				engine.cfg.Clock = func() time.Time { return later }
				if sweepFirst {
					mustTake(t, "the entry sweep", applyFacts(t, pool, engine)("sweep-first", intake.EntrySweep{}))
				}
				repeated := reviewerCompletesAt(headOne)
				repeated.HandoffRecord, repeated.Summary = "review-repeated", "review completion repeated"
				mustTake(t, "the repeated completion", complete(t, pool, engine, "repeated-completion", repeated))
				restarted := testEngine(config.DesignGateRootIssues, nil)
				restarted.cfg.Clock = func() time.Time { return later.Add(time.Minute) }
				for _, id := range []string{"sweep-after-1", "sweep-after-2"} {
					mustTake(t, "a sweep after the completion", applyFacts(t, pool, restarted)(id, intake.EntrySweep{}))
				}
				told := reviewStuckNotices(t, pool)
				if len(told) != 1 || told[0].Summary != setAsideRoundSummary || !strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") ||
					linked && !strings.Contains(told[0].Reason, linkedPR) {
					t.Errorf("review-stuck notices %+v, want one naming the approval set aside", told)
				}
				if linked {
					var cell string
					if err := pool.QueryRow(t.Context(), `select coalesce(review_decision::text, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
						deployLink.Repo, deployLink.Number).Scan(&cell); err != nil {
						t.Fatalf("read %s's stored decision: %v", linkedPR, err)
					}
					assertStoredHeadlessRefusal(t, cell, linkedPR+" after the sweeps")
				} else {
					assertStoredHeadlessRefusal(t, storedReviewerDecision(t, pool), "the reviewer's row after the sweeps")
				}
			})
		}
	}
}

// storedHeadlessRound is a completed review round that a person's approval stored with no head
// holds open untold, on the reviewer's row or on a linked pull request, as an earlier release left
// it: the reviewer completed at the engine's clock, which the returned time holds, and no notice
// was told.
func storedHeadlessRound(t *testing.T, linked bool) (*pgxpool.Pool, *Engine, time.Time) {
	t.Helper()
	var pool *pgxpool.Pool
	var engine *Engine
	if linked {
		var apply func(string, intake.Fact) intake.Result
		pool, engine, apply, _ = reviewingWithLink(t)
		mustTake(t, "a person's approval of the own head", apply("own", personApprovalAt(headOne, time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC))))
	} else {
		pool, engine = migratedPool(t), testEngine(config.DesignGateRootIssues, nil)
		seedReviewOf(t, pool, headOne, "green")
	}
	at := engine.now()
	engine.cfg.Clock = func() time.Time { return at }
	mustTake(t, "the reviewer's completion", complete(t, pool, engine, "completion", reviewerCompletesAt(headOne)))
	dropReviewStuckNotices(t, pool)
	stored := `update phases set decision = $1::jsonb where issue = 'LEGION-208' and role = 'reviewer'`
	args := []any{legacyHeadlessApproval}
	if linked {
		stored = `update pull_requests set review_decision = $1::jsonb where lower(repo) = lower($2) and number = $3`
		args = append(args, deployLink.Repo, deployLink.Number)
	}
	if tag, err := pool.Exec(t.Context(), stored, args...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the decision: %v, %d rows", err, tag.RowsAffected())
	}
	return pool, engine, at
}

// A reviewer's completion is judged by the report the step accepted, not by its completion time,
// which two reports can share (the workflow core's time is milliseconds). Two more completions of a
// round a person's approval stored with no head holds open untold, the first at the same core time
// as the stored completion, tell the round once, and a freshly started engine's sweeps tell nothing
// more. The controls advance the first completion's clock, and store the approval on a linked pull
// request.
func TestACompletionAtTheSameCoreTimeTellsAnUntoldStoredRoundOnce(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{false, true} {
		for _, advance := range []bool{false, true} {
			name := "on the reviewer's row"
			if linked {
				name = "on a linked pull request"
			}
			if advance {
				name += ", the clock advanced"
			} else {
				name += ", at the same core time"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool, engine, at := storedHeadlessRound(t, linked)
				firstAt := at
				if advance {
					firstAt = at.Add(time.Hour)
				}
				engine.cfg.Clock = func() time.Time { return firstAt }
				first := reviewerCompletesAt(headOne)
				first.HandoffRecord, first.Summary = "review-second", "second accepted report"
				mustTake(t, "the second completion", complete(t, pool, engine, "completion-second", first))
				secondAt := firstAt.Add(time.Minute)
				engine.cfg.Clock = func() time.Time { return secondAt }
				second := reviewerCompletesAt(headOne)
				second.HandoffRecord, second.Summary = "review-third", "third accepted report"
				mustTake(t, "the third completion", complete(t, pool, engine, "completion-third", second))
				restarted := testEngine(config.DesignGateRootIssues, nil)
				restarted.cfg.Clock = func() time.Time { return secondAt.Add(time.Hour) }
				for _, id := range []string{"sweep-after-1", "sweep-after-2"} {
					mustTake(t, "a sweep after the completions", applyFacts(t, pool, restarted)(id, intake.EntrySweep{}))
				}
				if told := reviewStuckNotices(t, pool); len(told) != 1 || !strings.Contains(told[0].Reason, "set aside - a person's approval names no commit") {
					t.Errorf("review-stuck notices %+v, want one naming the approval set aside", told)
				}
				if at := issuePhase(t, pool); at != phase.Reviewing {
					t.Errorf("the issue is in %s, want reviewing", at)
				}
			})
		}
	}
}

// The engine's settlement of a round the workflow core completed untold, run twice and then the
// entry sweep in one transaction, tells the round once: the first settlement writes the stored
// approval back, so the later reads find nothing set aside. A freshly started engine's sweep tells
// nothing more.
func TestSettlingASetAsideRoundTwiceAndSweepingTellsOnce(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{false, true} {
		name := "on the reviewer's row"
		if linked {
			name = "on a linked pull request"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine, at := storedHeadlessRound(t, linked)
			engine.cfg.Clock = func() time.Time { return at.Add(time.Hour) }
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for range 2 {
					if err := engine.SettleSetAsideRound(t.Context(), tx, "LEGION-208", "", false); err != nil {
						return err
					}
				}
				return engine.expireDeferredReviews(t.Context(), tx)
			})
			if told := reviewStuckNotices(t, pool); len(told) != 1 {
				t.Fatalf("review-stuck notices %+v after the transaction, want one", told)
			}
			restarted := testEngine(config.DesignGateRootIssues, nil)
			restarted.cfg.Clock = func() time.Time { return at.Add(2 * time.Hour) }
			mustTake(t, "a sweep after a restart", applyFacts(t, pool, restarted)("restart-sweep", intake.EntrySweep{}))
			if told := reviewStuckNotices(t, pool); len(told) != 1 {
				t.Errorf("review-stuck notices %+v after a restart's sweep, want still one", told)
			}
		})
	}
}
