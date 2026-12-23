package workflow

import (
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

func TestReviewVotesDoNotCrossRoundBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                     string
		request, sameAuthorApproves, push, start bool
	}{
		{name: "another reviewer approves while the next round waits", request: true},
		{name: "the first reviewer approves during implementation", request: true, sameAuthorApproves: true},
		{name: "a push without a new review", request: true, push: true},
		{name: "an approval during the wait survives the start", start: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raised := stepClock.Add(-time.Hour)
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			place := stepPlace(1)
			if tc.request {
				place = stepPlace(2)
			}
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: place},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "c")
			k := agentClaim(t, root.Key, "k")
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2})
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 2}, k,
				record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: c. Phase: reviewing. Pull request: #44."}, raised, tc.request)
			seedClaimSession(t, pool, k, "ses-reviewer")
			own := storedPullRequest(t, pool, root.Repo, 44)
			fact := func(id int64, state, login string, at time.Time) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: id, State: state, CommitID: own.HeadSHA,
					Author: login, AuthorCanWrite: true, Body: "Review the widget.", SubmittedAt: at}
			}
			apply := applyFacts(t, pool, engine)
			if tc.push {
				mustTake(t, "another approval", apply("another approval", fact(3, "approved", "third-reviewer", raised.Add(time.Minute))))
			}
			if tc.request {
				mustTake(t, "round-one request", apply("round-one request", fact(1, "changes_requested", "first-reviewer", raised.Add(2*time.Minute))))
			}
			if tc.sameAuthorApproves {
				mustTake(t, "first reviewer approves", apply("first reviewer approves", fact(4, "approved", "first-reviewer", raised.Add(90*time.Minute))))
			}
			var linked *record.PullRequest
			if tc.request {
				link := seedDismissalLink(t, pool, own.Repo)
				linked = storedPullRequest(t, pool, link.Repo, link.Number)
				order := record.ReviewOrder{ID: 10, SubmittedAt: raised}
				linked.ReviewerReviews = map[string]record.ReviewerReview{"first-reviewer": {
					Seen: order, Applied: order, Direct: &record.DirectReview{Order: order, Head: linked.HeadSHA}, Dismissed: true,
				}}
				seedPR(t, pool, *linked)
			}
			taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			if linked != nil {
				old := storedPullRequest(t, pool, own.Repo, own.Number).ReviewerReviews["first-reviewer"]
				if old.Seen.ID == 0 || old.Decision != nil || old.Dismissed {
					t.Errorf("own pull request's vote after reset = %+v; want order without a vote", old)
				}
				fenced := storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewerReviews["first-reviewer"]
				if fenced.Seen.ID != 10 || fenced.Applied.ID != 10 || fenced.Direct == nil || fenced.Decision != nil || fenced.Dismissed {
					t.Errorf("linked pull request's vote after reset = %+v; want order and direct review without a vote or dismissal", fenced)
				}
			}
			want := "none"
			if tc.push {
				synchronizeTo(t, apply, *own, "push during the wait", own.HeadSHA, "head-c-2", raised.Add(2*time.Hour))
			} else {
				mustTake(t, "approval during the wait", apply("approval during the wait", fact(2, "approved", "second-reviewer", raised.Add(2*time.Hour))))
				want = "approved/2@" + own.HeadSHA
			}
			assertDecision := func() {
				t.Helper()
				row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", 2)
				if got := decisionWords(row.Decision); got != want {
					t.Errorf("reviewer's decision = %s, want %s in the new round", got, want)
				}
			}
			assertDecision()
			if tc.start {
				taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
				assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitNone)
				if run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"c", 2}]; run.Entry.Entry != 2 {
					t.Fatalf("review entry = %d, want 2", run.Entry.Entry)
				}
				other := fact(5, "approved", "third-reviewer", raised.Add(3*time.Hour))
				mustTake(t, "approval after the start", apply("approval after the start", other))
				mustTake(t, "dismiss the later approval", apply("dismiss the later approval", dismissalOf(other)))
				assertDecision()
			}
		})
	}
}

const (
	linkedOldHead = "4444444444444444444444444444444444444444"
	linkedNewHead = "5555555555555555555555555555555555555555"
)

func seedReviewerVoteLink(t *testing.T, pool *pgxpool.Pool, repo string, draft bool, at time.Time) record.PullRequest {
	t.Helper()
	linked := seedDismissalLink(t, pool, repo)
	linked.HeadSHA = linkedOldHead
	seedPR(t, pool, linked)
	if draft {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().SetPullRequestDraft(t.Context(), tx, linked.Repo, linked.Number, true, at, at)
			return err
		})
	}
	return linked
}

func TestLinkedChangeRequestSurvivesHeadChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		draft bool
		steps []string
	}{
		{"approval of the new head arrived first", false, []string{"approve new", "request", "push"}},
		{"approval after push", false, []string{"request", "push", "approve new"}},
		{"approval after push to a draft", true, []string{"request", "push", "approve new"}},
		{"reopened draft with one reviewer", true, []string{"request", "close", "reopen"}},
		{"reopened draft with two reviewers", true, []string{"request", "approve old", "close", "reopen"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, base, pool := dismissalFixture(t, false, false)
			linked := seedReviewerVoteLink(t, pool, base.Repo, tc.draft, base.SubmittedAt.Add(-time.Hour))
			apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			request := writerReview(base, linked.Number, 100, linkedOldHead, 0)
			request.State = "changes_requested"
			approval := writerReview(base, linked.Number, 200, linkedNewHead, time.Minute)
			approval.Author = "another-maintainer"
			at := base.SubmittedAt.Add(5 * time.Minute)
			for _, step := range tc.steps {
				switch step {
				case "request":
					mustTake(t, step, apply(step, request))
				case "approve old":
					atOldHead := writerReview(base, linked.Number, 200, linkedOldHead, time.Minute)
					atOldHead.Author = approval.Author
					mustTake(t, step, apply(step, atOldHead))
				case "approve new":
					mustTake(t, step, apply(step, approval))
				case "push":
					synchronizeTo(t, apply, linked, step, linkedOldHead, linkedNewHead, base.SubmittedAt.Add(30*time.Second))
				case "close":
					mustTake(t, step, apply(step, intake.PullRequestClosed{Repo: linked.Repo, Number: linked.Number, HeadSHA: linkedOldHead, UpdatedAt: at, ClosedAt: at}))
				case "reopen":
					mustTake(t, step, apply(step, intake.PullRequestOpened{Repo: linked.Repo, Number: linked.Number, Branch: linked.Branch,
						Base: "main", HeadSHA: linkedNewHead, UpdatedAt: at.Add(time.Minute), Reopened: true}))
				}
			}
			got := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision)
			if want := "changes_requested/100@" + linkedOldHead; got != want {
				t.Errorf("linked pull request's decision = %s, want %s after %v", got, want, tc.steps)
			}
		})
	}
}

func TestReviewVoteDismissedByAnOlderDaemon(t *testing.T) {
	t.Parallel()
	_, _, base, pool := dismissalFixture(t, false, false)
	linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
	apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
	approved := writerReview(base, linked.Number, 200, linkedOldHead, time.Minute)
	mustTake(t, "approval", apply("approval", approved))
	row := storedPullRequest(t, pool, linked.Repo, linked.Number)
	row.DismissedReviewIDs = []int64{200}
	row.ReviewDecision = nil
	seedPR(t, pool, *row)
	other := writerReview(base, linked.Number, 100, linkedOldHead, 0)
	other.Author = "another-maintainer"
	mustTake(t, "other approval", apply("other approval", other))
	if got, want := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision), "approved/100@"+linkedOldHead; got != want {
		t.Errorf("linked pull request's decision = %s, want %s after the older daemon dismissed review 200", got, want)
	}
}

func TestPerReviewerVoteIsPullRequestNews(t *testing.T) {
	t.Parallel()
	before := record.PullRequest{HeadSHA: headOne, ReviewSeen: record.ReviewOrder{ID: 200}}
	after := before
	after.ReviewerReviews = map[string]record.ReviewerReview{
		"a-writer": {Seen: record.ReviewOrder{ID: 100}, Decision: &record.ReviewDecision{State: "changes_requested", ReviewID: 100, Head: headOne}},
	}
	if pullRequestNews(before, before) || !pullRequestNews(before, after) {
		t.Fatal("a review that leaves the aggregate submission mark unchanged must still be news")
	}
}
