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
			first := fact(1, "changes_requested", "first-reviewer", raised.Add(2*time.Minute))
			implementationApproval := fact(4, "approved", "first-reviewer", raised.Add(32*time.Minute))
			engine.cfg.Clock = func() time.Time { return raised.Add(35 * time.Minute) }
			if tc.push {
				mustTake(t, "another approval", apply("another approval", fact(3, "approved", "third-reviewer", raised.Add(time.Minute))))
			}
			if tc.request {
				mustTake(t, "round-one request", apply("round-one request", first))
			}
			if tc.sameAuthorApproves {
				mustTake(t, "first reviewer approves", apply("first reviewer approves", implementationApproval))
			}
			var linked intake.PullRequestReview
			if tc.request {
				pr := seedDismissalLink(t, pool, own.Repo)
				linked = fact(10, "approved", "first-reviewer", raised)
				linked.Number, linked.CommitID = pr.Number, pr.HeadSHA
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := record.NewStore().UpsertReviewFact(t.Context(), tx, record.ReviewFact{Repo: linked.Repo, Number: linked.Number,
						ReviewID: linked.ID, Author: linked.Author, State: linked.State, Head: linked.CommitID, CanWrite: true,
						SubmittedAt: linked.SubmittedAt, RecordedAt: raised, Dismissed: true})
					return err
				})
				if d := storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision; d != nil {
					t.Fatalf("setup: the linked pull request must have no displayed decision before the round starts; got %+v", d)
				}
			}
			engine.cfg.Clock = func() time.Time { return stepClock }
			taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			if tc.request {
				if old := mustStoreReview(t, pool, first); old.Dismissed {
					t.Errorf("starting a new round changed the earlier own request: %+v", old)
				}
				if tc.sameAuthorApproves {
					mustStoreReview(t, pool, implementationApproval)
				}
				if old := mustStoreReview(t, pool, linked); !old.Dismissed || old.Head != linked.CommitID {
					t.Errorf("starting a new round changed the linked approval's reviewed head or dismissal: %+v", old)
				}
				if d := storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision; d != nil {
					t.Errorf("starting a new round restored the dismissed linked approval: %+v", d)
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
	// The older daemon removed the displayed approval and kept its dismissal ID.
	execSQL(t, pool, `update pull_requests set review_decision = null, dismissed_review_ids = array[200]::bigint[]
		where lower(repo) = lower($1) and number = $2`, linked.Repo, linked.Number)
	other := writerReview(base, linked.Number, 100, linkedOldHead, 0)
	other.Author = "another-maintainer"
	mustTake(t, "other approval", apply("other approval", other))
	if got, want := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision), "approved/100@"+linkedOldHead; got != want {
		t.Errorf("linked pull request's decision = %s, want %s after the older daemon dismissed review 200", got, want)
	}
	// Upgrade must have adopted that ID before the older approval is redelivered.
	mustTake(t, "the dismissed approval is redelivered", apply("approval-redelivered", approved))
	if got := mustStoreReview(t, pool, approved); !got.Dismissed {
		t.Errorf("the older daemon's dismissal is missing from review 200: %+v", got)
	}
	if got, want := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision), "approved/100@"+linkedOldHead; got != want {
		t.Errorf("redelivering review 200 changed the linked decision to %s, want %s", got, want)
	}
}

func TestPerReviewerVoteIsPullRequestNews(t *testing.T) {
	t.Parallel()
	_, _, base, pool := dismissalFixture(t, false, false)
	linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
	engine := testEngine(config.DesignGateRootIssues, nil)
	at := issueRecord(t, pool, linked.Issue).MovedAt.Add(time.Minute)
	engine.cfg.Clock = func() time.Time { return at }
	apply := githubFacts(t, pool, engine)
	newer := writerReview(base, linked.Number, 200, linkedOldHead, time.Minute)
	apply("newer approval", newer)
	before := issueRecord(t, pool, linked.Issue).MovedAt
	if !before.Equal(at) {
		t.Fatalf("setting up the newer approval marked the issue at %v, want %v", before, at)
	}
	at = at.Add(time.Minute)
	older := writerReview(base, linked.Number, 100, linkedOldHead, 0)
	older.Author = "another-maintainer"
	apply("older approval by another writer", older)
	mustStoreReview(t, pool, older)
	if got := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision); got != "approved/200@"+linkedOldHead {
		t.Fatalf("the runner-up changed the linked decision to %s, want approval 200 still selected", got)
	}
	moved := issueRecord(t, pool, linked.Issue).MovedAt
	if !moved.Equal(at) {
		t.Fatalf("adding the runner-up marked the issue at %v, want %v", moved, at)
	}
	at = at.Add(time.Minute)
	apply("same older approval under a new delivery id", older)
	if got := issueRecord(t, pool, linked.Issue).MovedAt; !got.Equal(moved) {
		t.Errorf("redelivering the runner-up marked the issue at %v, want it to stay at %v", got, moved)
	}
}
