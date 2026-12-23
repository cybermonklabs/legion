package workflow

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	replayAuthorA = "maintainer"
	replayAuthorB = "another-maintainer"
	replayAuthorC = "third-maintainer"
)

type authorReplayDecision struct {
	state  string
	id     int64
	head   string
	author string
}

func wantAuthorReplayDecision(t *testing.T, checkpoint string, got *record.ReviewDecision, want authorReplayDecision) {
	t.Helper()
	if want.id == 0 {
		if decisionWords(got) != "none" {
			t.Fatalf("%s: decision = %+v, want none", checkpoint, got)
		}
		return
	}
	if got == nil || got.State != want.state || got.ReviewID != want.id || got.Head != want.head || got.Author != want.author || !got.Person {
		t.Fatalf("%s: decision = %+v, want %s/%d@%s by %s (person)", checkpoint, got, want.state, want.id, want.head, want.author)
	}
}

func authorReplayPull(t *testing.T, pool *pgxpool.Pool, pr record.PullRequest) *record.PullRequest {
	t.Helper()
	got := storedPullRequest(t, pool, pr.Repo, pr.Number)
	if got == nil {
		t.Fatalf("no stored pull request %s#%d", pr.Repo, pr.Number)
	}
	return got
}

func wantAuthorReplayPhase(t *testing.T, pool *pgxpool.Pool, checkpoint string, want phase.Phase) {
	t.Helper()
	if got := issuePhase(t, pool); got != want {
		t.Fatalf("%s: phase = %s, want %s", checkpoint, got, want)
	}
}

func authorReplayReview(base intake.PullRequestReview, number int, id int64, head, author, state string, offset time.Duration) intake.PullRequestReview {
	review := writerReview(base, number, id, head, offset)
	review.Author, review.State = author, state
	return review
}

func replayVotesAuthors(t *testing.T) {
	t.Run("R01", replayIndependentAuthors)
	t.Run("R02", replayOneAuthorsLatestReview)
	t.Run("R03", replayReviewEdits)
	t.Run("R04", replayOwnApprovalsAcrossHeads)
	t.Run("R05", replayLinkedRequestAcrossHeads)
}

func replayIndependentAuthors(t *testing.T) {
	request100 := authorReplayDecision{"changes_requested", 100, linkedOldHead, replayAuthorA}
	approval200 := authorReplayDecision{"approved", 200, linkedOldHead, replayAuthorB}
	approval300 := authorReplayDecision{"approved", 300, linkedOldHead, replayAuthorC}
	for _, tc := range []struct {
		name      string
		labels    []string
		remaining authorReplayDecision
	}{
		{"dismissed-runner-up", []string{"A100-", "B200+", "C300+", "D200"}, authorReplayDecision{}},
		{"no-dismissal", []string{"A100-", "B200+", "C300+"}, approval200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replayOrders(t, tc.labels, func(t *testing.T, order []int) {
				_, _, base, pool := dismissalFixture(t, false, false)
				linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
				apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
				a, b, c := authorReplayThreeWriters(base, linked.Number)
				events := []intake.PullRequestReview{a, b, c, dismissalOf(b)}
				for _, i := range order {
					mustTake(t, tc.labels[i], apply(tc.labels[i], events[i]))
				}
				wantAuthorReplayPhase(t, pool, "draft holds round open", phase.Reviewing)
				wantAuthorReplayDecision(t, "A blocks despite the approvals", authorReplayPull(t, pool, linked).ReviewDecision, request100)

				// Reveal the hidden approvals through the real dismissal path. Even when the
				// request came first, C must have been recorded, and B must be absent only
				// if D200 was delivered. A displayed request alone cannot prove either fact.
				mustTake(t, "D100", apply("D100", dismissalOf(a)))
				wantAuthorReplayDecision(t, "after dismissing A", authorReplayPull(t, pool, linked).ReviewDecision, approval300)
				mustTake(t, "D300", apply("D300", dismissalOf(c)))
				wantAuthorReplayDecision(t, "after dismissing A and C", authorReplayPull(t, pool, linked).ReviewDecision, tc.remaining)
			})
		})
	}
	t.Run("ready-checkpoint", func(t *testing.T) {
		_, _, base, pool := dismissalFixture(t, false, false)
		linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
		apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
		a, b, c := authorReplayThreeWriters(base, linked.Number)
		mustTake(t, "A100-", apply("A100-", a))
		mustTake(t, "D200", apply("D200", dismissalOf(b)))
		mustTake(t, "B200+", apply("B200+", b))
		mustTake(t, "C300+", apply("C300+", c))
		wantAuthorReplayDecision(t, "before ready", authorReplayPull(t, pool, linked).ReviewDecision, request100)
		wantAuthorReplayPhase(t, pool, "before ready", phase.Reviewing)
		mustTake(t, "ready", apply("ready", intake.PullRequestDraft{Repo: linked.Repo, Number: linked.Number,
			HeadSHA: linkedOldHead, UpdatedAt: base.SubmittedAt.Add(10 * time.Minute)}))
		if authorReplayPull(t, pool, linked).Draft {
			t.Fatal("ready event left the linked pull request a draft")
		}
		wantAuthorReplayPhase(t, pool, "ready link's request returns the work", phase.Implementing)
	})
}

func authorReplayThreeWriters(base intake.PullRequestReview, number int) (a, b, c intake.PullRequestReview) {
	return authorReplayReview(base, number, 100, linkedOldHead, replayAuthorA, "changes_requested", 0),
		authorReplayReview(base, number, 200, linkedOldHead, replayAuthorB, "approved", time.Minute),
		authorReplayReview(base, number, 300, linkedOldHead, replayAuthorC, "approved", 2*time.Minute)
}

func replayOneAuthorsLatestReview(t *testing.T) {
	request18 := authorReplayDecision{"changes_requested", 18, linkedOldHead, replayAuthorA}
	for _, tc := range []struct {
		name   string
		labels []string
		want   authorReplayDecision
	}{
		{"time-then-id", []string{"A31-", "A17+", "A18-"}, request18},
		{"dismiss-latest", []string{"A31-", "A17+", "A18-", "D18"}, authorReplayDecision{}},
		{"dismiss-older", []string{"A31-", "A17+", "A18-", "D31"}, request18},
		{"dismiss-latest-keeps-B", []string{"A31-", "A17+", "A18-", "D18", "B50+"}, authorReplayDecision{"approved", 50, linkedOldHead, replayAuthorB}},
		{"later-approval-replaces-dismissed-review", []string{"A31-", "A17+", "A18-", "D18", "A19+"}, authorReplayDecision{"approved", 19, linkedOldHead, replayAuthorA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replayOrders(t, tc.labels, func(t *testing.T, order []int) {
				_, _, base, pool := dismissalFixture(t, false, false)
				linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
				apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
				a31 := authorReplayReview(base, linked.Number, 31, linkedOldHead, replayAuthorA, "changes_requested", 0)
				a17 := authorReplayReview(base, linked.Number, 17, linkedOldHead, replayAuthorA, "approved", time.Minute)
				a18 := authorReplayReview(base, linked.Number, 18, linkedOldHead, replayAuthorA, "changes_requested", time.Minute)
				events := map[string]intake.PullRequestReview{
					"A31-": a31, "A17+": a17, "A18-": a18, "D18": dismissalOf(a18), "D31": dismissalOf(a31),
					"B50+": authorReplayReview(base, linked.Number, 50, linkedOldHead, replayAuthorB, "approved", -time.Minute),
					"A19+": authorReplayReview(base, linked.Number, 19, linkedOldHead, replayAuthorA, "approved", 2*time.Minute),
				}
				for _, i := range order {
					label := tc.labels[i]
					mustTake(t, label, apply(label, events[label]))
				}
				wantAuthorReplayDecision(t, "after all deliveries", authorReplayPull(t, pool, linked).ReviewDecision, tc.want)
				wantAuthorReplayPhase(t, pool, "draft holds round open", phase.Reviewing)
			})
		})
	}
}

func replayReviewEdits(t *testing.T) {
	labels := []string{"A3+", "B4-", "E3", "E4", "D3"}
	approval3 := authorReplayDecision{"approved", 3, linkedOldHead, replayAuthorA}
	request4 := authorReplayDecision{"changes_requested", 4, linkedOldHead, replayAuthorB}
	replayOrders(t, labels, func(t *testing.T, order []int) {
		pool := migratedPool(t)
		seedReview(t, pool, "green")
		base := intake.PullRequestReview{Repo: reviewRoot().Repo, SubmittedAt: reviewTestedAt}
		linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
		engine := testEngine(config.DesignGateRootIssues, nil)
		repo := ghrepo.MustParse(base.Repo)
		publish := streamPublisherWith(t, pool, engine, []intake.LinkedPullRequest{{Issue: linked.Issue, Repo: linked.Repo, Number: linked.Number, Branch: linked.Branch}}, intake.ConsumerSpec{
			Project: reviewRoot().Project, Repositories: []ghrepo.Repository{repo},
			ReviewPermission: func(_ context.Context, review intake.PullRequestReview) (bool, error) {
				return review.Author == replayAuthorA || review.Author == replayAuthorB, nil
			},
		})
		a := authorReplayReview(base, linked.Number, 3, linkedOldHead, replayAuthorA, "approved", 0)
		b := authorReplayReview(base, linked.Number, 4, linkedOldHead, replayAuthorB, "changes_requested", time.Minute)
		a.Body, b.Body = "original approval", "original request"
		events := []intake.PullRequestReview{a, b, a, b, dismissalOf(a)}
		actions := []string{"submitted", "submitted", "edited", "edited", "dismissed"}
		subject := fmt.Sprintf("%s.pr.%d.review", intake.GitHubRepositoryPrefix(repo), linked.Number)
		ctx, txPool := t.Context(), testpg.ForProject(pool)
		send := func(action string, review intake.PullRequestReview) string {
			t.Helper()
			return publish(subject, "github", map[string]any{
				"kind": "review", "action": action, "repo": review.Repo, "number": strconv.Itoa(review.Number),
				"parent_kind": "pr", "state": review.State, "commit_id": review.CommitID, "head_sha": review.HeadSHA,
				"author": review.Author, "body": review.Body, "review_id": strconv.FormatInt(review.ID, 10),
				"submitted_at": review.SubmittedAt.Format(time.RFC3339),
			})
		}
		var aDelivery string
		var submittedA, submittedB, dismissedA bool
		for _, i := range order {
			review, action := events[i], actions[i]
			if action == "edited" {
				review.Body = "edited body, same review"
			}
			id := send(action, review)
			marked, err := intake.Applied(ctx, txPool, "github", []string{id})
			if err != nil || marked[id] != (action != "edited") {
				t.Fatalf("%s: transaction recorded = %t, error = %v; only submissions and dismissals should apply", labels[i], marked[id], err)
			}
			switch i {
			case 0:
				aDelivery, submittedA = id, true
			case 1:
				submittedB = true
			case 4:
				dismissedA = true
			}
			var want authorReplayDecision
			if submittedB {
				want = request4
			} else if submittedA && !dismissedA {
				want = approval3
			}
			wantAuthorReplayDecision(t, labels[i], authorReplayPull(t, pool, linked).ReviewDecision, want)
		}

		// Same delivery key is a retry; another key with the same review ID must not
		// resurrect A either. Dismissing B exposes an erroneously restored approval.
		result, err := intake.ApplyFact(ctx, txPool, "github", aDelivery, a, engine, admissionStub{})
		if err != nil || !result.Duplicate {
			t.Fatalf("same-key retry = %+v, %v, want duplicate", result, err)
		}
		send("submitted", a)
		wantAuthorReplayDecision(t, "after both retries", authorReplayPull(t, pool, linked).ReviewDecision, request4)
		send("dismissed", dismissalOf(b))
		wantAuthorReplayDecision(t, "after dismissing B", authorReplayPull(t, pool, linked).ReviewDecision, authorReplayDecision{})
		wantAuthorReplayPhase(t, pool, "draft holds round open", phase.Reviewing)
	})
}

// A vote on H1 can remain visible or be cleared on a move to H2. It must not
// turn into an approval of H2, and no other decision may take its place here.
func wantOnlyOldAuthorReplayApproval(t *testing.T, checkpoint string, got *record.ReviewDecision, old authorReplayDecision) {
	t.Helper()
	if decisionWords(got) != "none" {
		wantAuthorReplayDecision(t, checkpoint, got, old)
	}
}

func replayOwnApprovalsAcrossHeads(t *testing.T) {
	first := authorReplayDecision{"approved", 100, headOne, replayAuthorA}
	second := authorReplayDecision{"approved", 200, headTwo, replayAuthorB}
	for cut := 0; cut <= 2; cut++ {
		t.Run(fmt.Sprintf("push-after-%d-deliveries", cut), func(t *testing.T) {
			labels := []string{"A100+@H1", "B200+@H2"}
			replayOrders(t, labels, func(t *testing.T, order []int) {
				_, _, base, pool := dismissalFixture(t, false, false)
				apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
				own := *authorReplayPull(t, pool, record.PullRequest{Repo: base.Repo, Number: base.Number})
				events := []intake.PullRequestReview{
					authorReplayReview(base, own.Number, 100, headOne, replayAuthorA, "approved", 0),
					authorReplayReview(base, own.Number, 200, headTwo, replayAuthorB, "approved", time.Minute),
				}
				var beforePush authorReplayDecision
				var haveB bool
				for _, i := range order[:cut] {
					mustTake(t, labels[i], apply(labels[i], events[i]))
					if i == 0 {
						beforePush = first
					} else {
						haveB = true
						if beforePush.id == 0 {
							beforePush = second // B is recorded but cannot approve H1.
						}
					}
				}
				wantAuthorReplayDecision(t, "before synchronize", reviewerDecision(t, pool), beforePush)
				synchronizeTo(t, apply, own, "synchronize-H2", headOne, headTwo, base.SubmittedAt.Add(30*time.Second))
				if got := authorReplayPull(t, pool, own).HeadSHA; got != headTwo {
					t.Fatalf("synchronize: own head = %s, want H2 %s", got, headTwo)
				}
				if haveB {
					wantAuthorReplayDecision(t, "at H2 with B already delivered", reviewerDecision(t, pool), second)
				} else if cut == 0 {
					wantAuthorReplayDecision(t, "at H2 before either delivery", reviewerDecision(t, pool), authorReplayDecision{})
				} else {
					wantOnlyOldAuthorReplayApproval(t, "at H2 before B arrives", reviewerDecision(t, pool), first)
					wantAuthorReplayDecision(t, "at H2 before B arrives, A still votes on H1", reviewerDecision(t, pool), first)
				}
				for _, i := range order[cut:] {
					mustTake(t, labels[i], apply(labels[i], events[i]))
				}
				wantAuthorReplayDecision(t, "after synchronize and both reviews", reviewerDecision(t, pool), second)
				mustTake(t, "D200", apply("D200", dismissalOf(events[1])))
				wantOnlyOldAuthorReplayApproval(t, "at H2 after dismissing B200", reviewerDecision(t, pool), first)
				wantAuthorReplayDecision(t, "at H2 with only A's off-head vote", reviewerDecision(t, pool), first)
				mustTake(t, "D100", apply("D100", dismissalOf(events[0])))
				wantAuthorReplayDecision(t, "both reviewers dismissed", reviewerDecision(t, pool), authorReplayDecision{})
				wantAuthorReplayPhase(t, pool, "no reviewer completion", phase.Reviewing)
			})
		})
	}
}

func replayLinkedRequestAcrossHeads(t *testing.T) {
	request100 := authorReplayDecision{"changes_requested", 100, linkedOldHead, replayAuthorA}
	approval200 := authorReplayDecision{"approved", 200, linkedNewHead, replayAuthorB}
	oldApproval200 := authorReplayDecision{"approved", 200, linkedOldHead, replayAuthorB}
	for _, tc := range []struct {
		name  string
		steps []string
	}{
		{"approval-before-push-then-ready", []string{"B200+@H2", "A100-@H1", "push", "D200", "ready"}},
		{"approval-after-push-then-ready", []string{"A100-@H1", "push", "B200+@H2", "D200", "ready"}},
		{"reveal-approval-delivered-before-push-on-draft", []string{"B200+@H2", "A100-@H1", "push", "D100", "D200"}},
		{"reveal-approval-delivered-after-push-on-draft", []string{"A100-@H1", "push", "B200+@H2", "D100", "D200"}},
		{"reopen-with-one-reviewer", []string{"A100-@H1", "close", "reopen"}},
		{"reopen-with-two-reviewers", []string{"A100-@H1", "B200+@H1", "close", "reopen", "D200"}},
		{"old-approval-cannot-approve-reopened-head", []string{"A100-@H1", "B200+@H1", "close", "reopen", "D100"}},
		{"draft-approval-control", []string{"B200+@H2", "push", "D200"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, base, pool := dismissalFixture(t, false, false)
			// Keep the request observable while testing the head changes. Only the explicit
			// ready checkpoint may let it end the round.
			linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
			apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			a := authorReplayReview(base, linked.Number, 100, linkedOldHead, replayAuthorA, "changes_requested", 0)
			b := authorReplayReview(base, linked.Number, 200, linkedNewHead, replayAuthorB, "approved", time.Minute)
			at := base.SubmittedAt.Add(5 * time.Minute)
			var haveRequest bool
			for _, step := range tc.steps {
				switch step {
				case "A100-@H1":
					mustTake(t, step, apply(step, a))
					haveRequest = true
				case "B200+@H1":
					b.CommitID, b.HeadSHA = linkedOldHead, linkedOldHead
					mustTake(t, step, apply(step, b))
				case "B200+@H2":
					mustTake(t, step, apply(step, b))
				case "push":
					synchronizeTo(t, apply, linked, step, linkedOldHead, linkedNewHead, base.SubmittedAt.Add(30*time.Second))
				case "close":
					mustTake(t, step, apply(step, intake.PullRequestClosed{Repo: linked.Repo, Number: linked.Number,
						HeadSHA: linkedOldHead, UpdatedAt: at, ClosedAt: at}))
					if got := authorReplayPull(t, pool, linked).State; got != record.PullRequestClosed {
						t.Fatalf("close: linked pull request state = %s, want closed", got)
					}
					continue
				case "reopen":
					mustTake(t, step, apply(step, intake.PullRequestOpened{Repo: linked.Repo, Number: linked.Number, Branch: linked.Branch,
						Base: "main", HeadSHA: linkedNewHead, UpdatedAt: at.Add(time.Minute), Reopened: true}))
				case "D100":
					mustTake(t, step, apply(step, dismissalOf(a)))
					haveRequest = false
				case "D200":
					mustTake(t, step, apply(step, dismissalOf(b)))
				case "ready":
					wantAuthorReplayPhase(t, pool, "before ready", phase.Reviewing)
					mustTake(t, step, apply(step, intake.PullRequestDraft{Repo: linked.Repo, Number: linked.Number,
						HeadSHA: linkedNewHead, UpdatedAt: at.Add(2 * time.Minute)}))
					wantAuthorReplayPhase(t, pool, "ready link's request returns the work", phase.Implementing)
					continue
				}
				pr := authorReplayPull(t, pool, linked)
				if step == "push" || step == "reopen" {
					if pr.State != record.PullRequestOpen || pr.HeadSHA != linkedNewHead {
						t.Fatalf("%s: linked pull request state/head = %s/%s, want open at H2 %s", step, pr.State, pr.HeadSHA, linkedNewHead)
					}
				}
				if haveRequest {
					wantAuthorReplayDecision(t, step, pr.ReviewDecision, request100)
				} else if step == "D200" {
					wantAuthorReplayDecision(t, step, pr.ReviewDecision, authorReplayDecision{})
				} else if step == "D100" && b.CommitID == linkedOldHead {
					wantOnlyOldAuthorReplayApproval(t, "after dismissing A on the reopened head", pr.ReviewDecision, oldApproval200)
					wantAuthorReplayDecision(t, "B's off-head vote is still present", pr.ReviewDecision, oldApproval200)
				} else {
					wantAuthorReplayDecision(t, step, pr.ReviewDecision, approval200)
				}
			}
		})
	}
	t.Run("both reviewers at every synchronize cut", replayLinkedAuthorsAtEveryPushCut)
}

func replayLinkedAuthorsAtEveryPushCut(t *testing.T) {
	replayOrders(t, []string{"request-100", "approve-200", "synchronize"}, func(t *testing.T, order []int) {
		_, _, base, pool := dismissalFixture(t, false, false)
		pr := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
		apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
		request := authorReplayDecision{"changes_requested", 100, linkedOldHead, replayAuthorA}
		approval := authorReplayDecision{"approved", 200, linkedNewHead, replayAuthorB}
		a := authorReplayReview(base, pr.Number, request.id, request.head, request.author, request.state, 0)
		b := authorReplayReview(base, pr.Number, approval.id, approval.head, approval.author, approval.state, time.Minute)
		var want authorReplayDecision
		for _, step := range order {
			switch step {
			case 0:
				mustTake(t, "A's request", apply("request-100", a))
				mustStoreReview(t, pool, a)
				want = request
			case 1:
				mustTake(t, "B's approval", apply("approve-200", b))
				mustStoreReview(t, pool, b)
				if want.id == 0 {
					want = approval
				}
			case 2:
				synchronizeTo(t, apply, pr, "synchronize", linkedOldHead, linkedNewHead, base.SubmittedAt.Add(30*time.Second))
			}
			wantAuthorReplayDecision(t, "after each delivery", authorReplayPull(t, pool, pr).ReviewDecision, want)
		}
		mustTake(t, "dismiss A", apply("dismiss-100", dismissalOf(a)))
		wantAuthorReplayDecision(t, "B's standing approval", authorReplayPull(t, pool, pr).ReviewDecision, approval)
		mustTake(t, "dismiss B", apply("dismiss-200", dismissalOf(b)))
		wantAuthorReplayDecision(t, "both reviewers dismissed", authorReplayPull(t, pool, pr).ReviewDecision, authorReplayDecision{})
	})
}
