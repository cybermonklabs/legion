package workflow

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// dropReviewStuckNotices deletes every review-stuck notice of the outbox: the round as a release
// that read a stored approval at no head as deciding left it, with no notice told.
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
