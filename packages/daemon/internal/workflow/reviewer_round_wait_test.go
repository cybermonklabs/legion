package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestRedTeam2AHeldApprovalKeepsItsVoteAcrossARejoin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rejoin bool
	}{
		{"dismiss after the second rejoin", true},
		{"dismiss before the second rejoin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-c", "head-c")
			f, apply, key := r.f, r.apply, r.f.issue.Key
			mustTake(t, "maintainer requests changes", apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
			if mid := tasksOf(t, f.pool, f.engine, key); mid["a"].State != record.TaskRunning || mid["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("after the request, A = %s and C waits %q; want A implementing and C waiting for attestation", mid["a"].State, mid["c"].StepWait)
			}
			mustTake(t, "maintainer approves", apply("review-3", r.review(3, "head-c", "approved", "Fixed now.")))
			if tc.rejoin {
				rejoinReviewerAfterInputPasses(t, r)
			}
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/3@head-c" {
				t.Fatalf("before the second approval C's row holds %s; want the held approval approved/3@head-c", got)
			}
			other := r.review(4, "head-c", "approved", "Also fine.")
			other.Author = "another-maintainer"
			mustTake(t, "other reviewer approves", apply("review-4", other))
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/4@head-c" {
				t.Fatalf("before dismissal C's row holds %s; want the other approval approved/4@head-c", got)
			}
			mustTake(t, "GitHub dismisses the other approval", apply("review-4-dismissed", dismissalOf(other)))
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/3@head-c" {
				t.Errorf("after the other approval was dismissed C's row holds %s; want approved/3@head-c", got)
			}
		})
	}
}

func TestRedTeam2AReviewOfTheEndedRoundDeliveredInTheWaitDecidesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{"delivered in the next round's wait", true},
		{"delivered before the next round begins", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raised := stepClock.Add(-time.Hour)
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "c")
			k := agentClaim(t, root.Key, "k")
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2})
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 2}, k,
				record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: c. Phase: reviewing. Pull request: #44."}, raised, true)
			seedClaimSession(t, pool, k, "ses-reviewer")
			own := storedPullRequest(t, pool, root.Repo, 44)
			request := func(id int64, login string, at time.Time) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: id, State: "changes_requested", CommitID: own.HeadSHA,
					Author: login, AuthorCanWrite: true, Body: "Rename the widget.", SubmittedAt: at}
			}
			apply := applyFacts(t, pool, engine)
			slow := request(1, "slow-reviewer", raised.Add(time.Minute))
			mustTake(t, "round one's request", apply("round-one-request", request(2, "first-reviewer", raised.Add(2*time.Minute))))
			if !tc.late {
				mustTake(t, "slow request before the move", apply("slow-request", slow))
			}
			taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			if tc.late {
				mustTake(t, "slow request in the wait", apply("slow-request", slow))
			}
			row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", 2)
			if got := decisionWords(row.Decision); got != "none" {
				t.Errorf("C's reviewer's row in the next round holds %s; want none: the request was submitted in round one", got)
			}
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			if fact := mustStoreReview(t, pool, slow); fact.Dismissed {
				t.Errorf("the late review was not dismissed on GitHub: %+v", fact)
			}
		})
	}
}

func rejoinReviewerAfterInputPasses(t *testing.T, r rejoinedReviewer) {
	t.Helper()
	f, key := r.f, r.f.issue.Key
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	done := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	done.Commit, done.HandoffRecord = "head-c", "a-third"
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A passes again", r.apply("a-third", done))
	c := tasksOf(t, f.pool, f.engine, key)["c"]
	if c.StepWait != record.StepWaitNone || c.JoinAttempt <= r.before.JoinAttempt {
		t.Fatalf("after A passed, C waits %q at attempt %d; want a direct rejoin after attempt %d", c.StepWait, c.JoinAttempt, r.before.JoinAttempt)
	}
}

func TestAnEarlierReviewDecidesNothingDuringAJoin(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-c", "head-c")
	f, key := r.f, r.f.issue.Key
	mustTake(t, "a request sends A back", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
	mustTake(t, "maintainer approves", r.apply("review-3", r.review(3, "head-c", "approved", "Fixed now.")))
	f.engine.cfg.Clock = func() time.Time { return stepClock.Add(10 * time.Minute) }
	entry := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer)
	rejoinReviewerAfterInputPasses(t, r)
	c := tasksOf(t, f.pool, f.engine, key)["c"]
	slow := r.review(4, "head-c", "changes_requested", "Still needs work.")
	slow.Author = "slow-reviewer"
	if c.ReviewRoundStartedAt == nil || !slow.SubmittedAt.Before(c.ReviewRoundStartedAt.Add(-answerSkew)) || slow.SubmittedAt.Before(entry.StartedAt) {
		t.Fatalf("setup: review at %v must be after the old entry at %v but before the rejoined round at %v", slow.SubmittedAt, entry.StartedAt, c.ReviewRoundStartedAt)
	}
	mustTake(t, "earlier request arrives in the current join wait", r.apply("slow-before-join", slow))
	if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/3@head-c" {
		t.Errorf("C's row holds %s; the current join must not use a review submitted before it began", got)
	}
	if fact := mustStoreReview(t, f.pool, slow); fact.Dismissed {
		t.Errorf("the earlier request was not dismissed on GitHub: %+v", fact)
	}
}

func TestRollbackRetiresPerReviewerVotes(t *testing.T) {
	t.Parallel()
	_, _, base, pool := dismissalFixture(t, false, false)
	linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
	apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
	approval := writerReview(base, linked.Number, 100, linkedOldHead, 0)
	mustTake(t, "approval before rollback", apply("review-100", approval))
	dismissed := writerReview(base, linked.Number, 90, linkedOldHead, -time.Minute)
	mustTake(t, "dismissal before rollback", apply("dismiss-90", dismissalOf(dismissed)))
	const ownClock, otherClock = "LEGION-209", "OTHER-208"
	for _, probe := range []struct{ key, project, repo string }{
		{ownClock, "LEGION", "acme/widgets"}, {otherClock, "OTHER", "acme/other"},
	} {
		seedAt(t, pool, record.Issue{Key: probe.key, Tree: probe.key, Project: probe.project, Generation: 1,
			Repo: probe.repo, DefaultBranch: "main", GitHubRepo: probe.repo, Title: "round clock", Rank: "U", Status: "needs_review"}, phase.Reviewing)
		seedKeyed(t, pool, probe.key, 1, keyedTask{id: "a", steps: []string{"reviewer"}, state: record.TaskRunning, place: stepPlace(1)})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().SetReviewRoundStart(t.Context(), tx, probe.key, 1, "a", base.SubmittedAt,
				record.HeldReviewApproval{Author: "maintainer", Head: linkedOldHead})
		})
	}
	otherPull := record.PullRequest{Issue: otherClock, Repo: "acme/other", Number: linked.Number, HeadSHA: linkedOldHead,
		Branch: claim.IssueBranch(otherClock), State: record.PullRequestOpen}
	seedPR(t, pool, otherPull)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().UpsertReviewFact(t.Context(), tx, record.ReviewFact{
			Repo: otherPull.Repo, Number: otherPull.Number, ReviewID: 101, Author: "other-writer", State: "approved",
			Head: linkedOldHead, CanWrite: true, SubmittedAt: base.SubmittedAt, RecordedAt: base.SubmittedAt,
		})
		return err
	})
	before := storedPullRequest(t, pool, linked.Repo, linked.Number)
	facts := storedReviewFacts(t, pool, linked.Repo, linked.Number)
	unrelated := storedReviewFacts(t, pool, otherPull.Repo, otherPull.Number)
	mustStoreReview(t, pool, approval)
	if decisionWords(before.ReviewDecision) != "approved/100@"+linkedOldHead || len(facts) != 2 || len(unrelated) != 1 {
		t.Fatalf("setup: want displayed approval 100 and two project reviews, plus one unrelated review; got %+v, %+v, %+v",
			before.ReviewDecision, facts, unrelated)
	}
	wayBack, err := migrations.WayBack(20261222223202)
	if err != nil {
		t.Fatalf("read the review-fact rollback: %v", err)
	}
	run := func(project string) {
		t.Helper()
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), strings.ReplaceAll(wayBack, "<PROJECT>", project))
			return err
		})
	}
	project, _, _ := strings.Cut(linked.Issue, "-")
	run(project)
	run(project)
	if got := storedReviewFacts(t, pool, linked.Repo, linked.Number); len(got) != 0 {
		t.Errorf("rollback left project review facts: %+v", got)
	}
	if got := storedReviewFacts(t, pool, otherPull.Repo, otherPull.Number); !slices.Equal(got, unrelated) {
		t.Errorf("rollback changed the other project's review facts: %+v, want %+v", got, unrelated)
	}
	for _, key := range []string{ownClock, otherClock} {
		var start, held bool
		if err := pool.QueryRow(t.Context(), `select review_round_started_at is not null, review_round_held is not null
			from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, key).Scan(&start, &held); err != nil {
			t.Fatal(err)
		}
		want := key == otherClock
		if start != want || held != want {
			t.Errorf("after rollback %s has start=%t, held=%t, want both %t", key, start, held, want)
		}
	}
	var seen int64
	var seenAt time.Time
	var dismissedIDs []int64
	if err := pool.QueryRow(t.Context(), `select review_seen, review_seen_at, dismissed_review_ids from pull_requests
		where lower(repo) = lower($1) and number = $2`, linked.Repo, linked.Number).Scan(&seen, &seenAt, &dismissedIDs); err != nil {
		t.Fatal(err)
	}
	rolled := storedPullRequest(t, pool, linked.Repo, linked.Number)
	if seen != approval.ID || !seenAt.Equal(approval.SubmittedAt) || !slices.Equal(dismissedIDs, []int64{dismissed.ID}) ||
		decisionWords(rolled.ReviewDecision) != decisionWords(before.ReviewDecision) {
		t.Fatalf("rollback left old review fields: seen %d at %v, dismissed %v, decision %s; want review 100, dismissal 90 and the unchanged decision",
			seen, seenAt, dismissedIDs, decisionWords(rolled.ReviewDecision))
	}

	// An older daemon takes review 111 while rolled back. The next daemon must adopt it, not
	// resurrect the approval that its fact table held before the way back.
	execSQL(t, pool, `update pull_requests set review_seen = 111, review_applied = 111,
		review_seen_at = $3, review_applied_at = $3, review_applied_head = $4,
		review_decision = jsonb_build_object('reviewId', 111, 'state', 'changes_requested', 'person', true, 'author', 'maintainer', 'head', $4::text)
		where lower(repo) = lower($1) and number = $2`, linked.Repo, linked.Number, base.SubmittedAt.Add(time.Minute), linkedOldHead)
	newDelivery := writerReview(base, linked.Number, 120, linkedOldHead, 2*time.Minute)
	newDelivery.Author = "another-maintainer"
	mustTake(t, "roll forward and record a review", apply("review-120", newDelivery))
	if got := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision); got != "changes_requested/111@"+linkedOldHead {
		t.Errorf("after roll forward the decision is %s, want the older daemon's request 111", got)
	}
	for _, f := range storedReviewFacts(t, pool, linked.Repo, linked.Number) {
		if f.ReviewID == approval.ID {
			t.Errorf("roll forward resurrected the pre-rollback approval: %+v", f)
		}
	}
}
