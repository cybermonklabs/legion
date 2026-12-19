package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// githubReview is one review as GitHub lists a pull request's reviews (GET /pulls/{number}/reviews):
// its id, its author, its body, its state (APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED or
// PENDING), the commit it was written on, and when it was submitted, which a pending review has not
// been.
type githubReview struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// readReviews is the per-issue read's read of pr's reviews, whatever phase its issue is in. The
// daemon otherwise learns a decision only from its pull_request_review webhook, and a delivery
// that never reaches the notification stream leaves the decision on GitHub unread; a restart loses
// nothing, since the daemon's durable consumer replays what the stream holds, so the read is for
// the delivery the stream never got. It reads every page of the pull request's reviews with
// github, the implement App's client the read read the pull request with, and applies the review
// the workflow would hold as the newest had every webhook arrived (reviewToApply), as the
// intake.PullRequestReview fact the webhook would have carried, which the workflow decides as it
// decides the webhook's. One read costs one request per hundred of the pull request's reviews, on
// the installation the rest of the read uses, each asked on condition of the last answer for that
// page this process holds (etags), so a page GitHub has not changed since is GitHub's 304, which
// costs that installation's rate limit nothing while that answer is in the shared 16 MiB cache
// (etagBytes) and was read with the token this read uses (GitHub gives each token its own ETag); a
// last page holding a hundred reviews is asked whole each time, since GitHub can add a page after it
// without changing it (githubrest's getPage).
//
// It reads in every phase, not only while a review round is open, because the workflow records a
// deciding review as the pull request's newest (record.PullRequest.ReviewSeen) whatever phase the
// issue is in and lets it decide only an open round: a review submitted while the work is in
// implementing or testing, or in a round CI's red ended, that the read finds before the next round
// opens is recorded and decides nothing, so that round does not take it as its own decision. One the
// daemon first hears of after the next round opened - its webhook lost and the round opened before
// the next read of the issue - can still decide that round, as a webhook delivered late can; the
// read opens no window the webhook does not already have. A read made only while a round is open
// would apply every such review to the next round.
//
// Nothing beyond the workflow's own order keeps the read and the webhook from deciding twice. Both
// carry GitHub's review id and submission time, so whichever copy is applied first records the
// review as the pull request's newest deciding one, and the other is not after it and records
// nothing; facts apply one at a time (intake.ApplyFact), so the two copies never both pass that
// order.
//
// ctx bounds the apply, and read the reads before it. It answers the id of the deciding review it
// found that the record had not recorded and no read had applied, 0 for none, which the start read
// names as a fact no event brought (readIssuesAtStart); whether it could not read the reviews -
// GitHub's list of them failed, a review in it could not be judged, or whether that review was
// applied already could not be read - so a deciding review may have gone unseen, which the start
// read counts as failed (countStartRead); and whether the read must stop: ctx ended, or GitHub
// answered the reviews read with its rate limit, which every later read on the same installation
// meets. Each such failure is logged and applies nothing, and the next read of the issue asks
// again.
func (w *workflowRuntime) readReviews(ctx, read context.Context, github githubrest.Client, pr record.PullRequest) (review int64, unread, stop bool) {
	reviews, err := githubrest.GetPages[githubReview](read, github.WithETags(w.etags), fmt.Sprintf("/pulls/%d/reviews", pr.Number))
	if err != nil {
		if ctx.Err() != nil {
			return 0, false, true
		}
		return 0, true, w.logReadFailure(err,
			"read a pull request's reviews: GitHub's rate limit; this read asks GitHub no more",
			"read a pull request's reviews; a decision its webhook never delivered stays unread until a later read of the issue reads it",
			"repo", pr.Repo, "pullRequest", pr.Number)
	}
	deciding, ok, err := w.reviewToApply(read, github, pr, reviews)
	if err != nil {
		if ctx.Err() != nil {
			return 0, false, true
		}
		return 0, true, w.logReadFailure(err,
			"read what a pull request's listed reviews decide: GitHub's rate limit; this read asks GitHub no more",
			"apply none of a pull request's reviews this read; a later read of the issue reads them again",
			"repo", pr.Repo, "pullRequest", pr.Number)
	}
	if !ok {
		return 0, false, false
	}
	// A deciding review the pull request's record had not seen when this read looked it up: its
	// webhook was lost, or is still on its way, and whichever copy comes second records nothing. A
	// review an earlier read applied is not applied again.
	eventID := readEventID("review-read", w.dispatchProject, pr.Repo, pr.Number, strconv.FormatInt(deciding.ID, 10), clock(deciding.SubmittedAt))
	fresh, err := w.unapplied(ctx, eventID)
	if err != nil {
		return 0, ctx.Err() == nil, ctx.Err() != nil
	}
	if !fresh {
		return 0, false, false
	}
	w.log.Warn("workflow: GitHub holds a deciding review the daemon has not recorded; applying it as its webhook would",
		"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "review", deciding.ID, "author", deciding.Author, "state", deciding.State, "submitted_at", deciding.SubmittedAt)
	if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, deciding, w.handlers...); err != nil {
		w.log.Warn("apply a review read from GitHub", "repo", pr.Repo, "pullRequest", pr.Number, "review", deciding.ID, "error", err)
	}
	return deciding.ID, false, false
}

// reviewToApply is the review of reviews, GitHub's list of pr's, that the workflow would hold as
// the pull request's newest deciding review had every webhook arrived, judged by the workflow's
// own rule rather than by a second one beside it: of the reviews that decide
// (intake.PullRequestReview.Decides) and are newer (intake.PullRequestReview.Order) than the
// newest the pull request's record holds (record.PullRequest.ReviewSeen), the newest the
// workflow refuses nothing in (workflow.Engine.RefusesRound). That one judgement answers both
// halves: who wrote the review - a review-App review read against the session recorded on the
// reviewer's claim (workflow.Engine.ReviewerSession, read once per pull request that has a
// candidate), anyone else's against the write access GitHub gives the account as a webhook's
// review reads it (intake.ResolveAuthorCanWrite with reviewerCanWrite) - and the head the
// review says it read, and it says of a refusal whether it stands at every head
// (workflow.RefusedAtEveryHead), which is what this read remembers one by.
//
// GitHub lists reviews in the order they were created, and a draft keeps its place when it is
// submitted later, so the list's order decides nothing. Its body is the review's whole body,
// where the webhook's envelope carries its first 2,048 characters. It says false when no review
// qualifies. A deciding review GitHub lists without an id or a submission time, which the
// workflow could not order, is an error, as is a failed permission read; either applies nothing.
//
// A candidate the judgement refuses is passed over and logged, and the read goes on to the one
// below it, so a newer review the rule refuses hides no older one it admits: GitHub's list
// holds every review the pull request has ever had, so a person's listed approval, or a
// review-App approval of a head the branch has left, would otherwise stand in front of the
// reviewer's own approval of the head on this read and on every read after it. The fact carries
// intake.PullRequestReview.ReadFromList, which is what has a person's listed review refused
// here: the list's commit_id is no evidence of the head a review read, since GitHub moves it to
// the pull request's current head (dispatch://INFRA-1557). That same person's review by webhook
// decides as it always has, on the commit_id the event carried.
//
// Nothing is applied for a review this passes over, so no event id of it is marked applied and
// the pull request's newest deciding review stands where it was: a review-App review refused
// because the record had not yet reached the head its footer names is judged again by the next
// read of the issue - the read the runtime makes as it starts, and the one a handoff of the issue
// queues, there being no other moment it reads one (readIssuePullRequest) - and decides the round
// once that head has arrived. So is one that waits because the reviewer's claim records no session
// yet (workflow.RefusedWhileNoSession), which that next read judges by the session recorded then.
// The refusal a reviewer's own mistake leaves on its row for the stuck notice
// (record.ReviewDecision.Refused) is the webhook's to record, and the reviewer's row carries it
// only for a review whose webhook arrived; a review this read alone saw leaves nothing on the row,
// so the stuck notice of its round carries its base reason and no refusal.
//
// A review is judged once per daemon process for the half of the judgement that stands at every
// head, as a webhook's review is judged once when it is delivered: a review whose author the
// workflow does not let decide - an account without write access, or the review App from a
// session that is not the reviewer's - and a person's review read from the list, whose commit_id
// is GitHub's own and no evidence of the code it read whatever head the record comes to hold, are
// kept as refused (refusedReviews) and not judged again by this process. So an account given
// write access after the read judged its review cannot turn that review into a later round's
// decision, which its webhook could not either, and a person's listed review costs one read of
// the author's write access and one refusal logged, not one of each per read of the issue. The
// set is held in memory, so after a restart the first read judges a review not yet recorded
// again, with the permission GitHub gives then. A read that failed judged nothing, and the next
// read of the issue asks again.
func (w *workflowRuntime) reviewToApply(ctx context.Context, github githubrest.Client, pr record.PullRequest, reviews []githubReview) (intake.PullRequestReview, bool, error) {
	var candidates []intake.PullRequestReview
	for _, listed := range reviews {
		review := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: listed.ID, SubmittedAt: listed.SubmittedAt,
			State: strings.ToLower(listed.State), CommitID: listed.CommitID, Author: listed.User.Login, Body: listed.Body, ReadFromList: true}
		if !review.Decides() {
			continue
		}
		if review.ID == 0 || review.SubmittedAt.IsZero() {
			return intake.PullRequestReview{}, false, fmt.Errorf("GitHub listed %s's %s review of pull request %s#%d with id %d and submission time %s, which no review can be ordered by",
				review.Author, review.State, pr.Repo, pr.Number, review.ID, listed.SubmittedAt)
		}
		if review.Order().After(pr.ReviewSeen) {
			candidates = append(candidates, review)
		}
	}
	slices.SortFunc(candidates, func(a, b intake.PullRequestReview) int {
		switch {
		case a.Order().After(b.Order()):
			return -1
		case b.Order().After(a.Order()):
			return 1
		}
		return 0
	})
	var reviewerSession string
	sessionRead := false
	for _, review := range candidates {
		if w.reviewRefused(review.ID) {
			continue
		}
		if !sessionRead {
			if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				reviewerSession, err = w.engine.ReviewerSession(ctx, tx, pr)
				return err
			}); err != nil {
				return intake.PullRequestReview{}, false, fmt.Errorf("read the session of %s's reviewer: %w", pr.Issue, err)
			}
			sessionRead = true
		}
		resolved, err := intake.ResolveAuthorCanWrite(ctx, review, w.reviewerCanWrite)
		if err != nil {
			return intake.PullRequestReview{}, false, fmt.Errorf("read whether %s may decide review %d: %w", review.Author, review.ID, err)
		}
		refusal := w.engine.RefusesRound(resolved, pr, reviewerSession)
		if refusal.Reason == "" {
			return resolved, true, nil
		}
		w.log.Warn("workflow: a review GitHub lists decides nothing; this read passes over it and reads the review below it",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "review", resolved.ID, "author", resolved.Author,
			"state", resolved.State, "refused", refusal.Reason, "footer_head", resolved.LegionHead(), "head", pr.HeadSHA)
		// Only a refusal that stands at every head is remembered: a review refused for the head
		// its footer names is refused at the head the record holds now, and the next read of the
		// issue judges it at the head the record holds then; one that waits for the reviewer's
		// session (workflow.RefusedWhileNoSession), by the session the reviewer's claim records then.
		if refusal.Lasts == workflow.RefusedAtEveryHead {
			w.refuseReview(review.ID)
		}
	}
	return intake.PullRequestReview{}, false, nil
}

// reviewRefused is whether this process has already judged the review GitHub lists under id and
// found the workflow refuses it at every head (workflow.RefusedAtEveryHead), and
// refuseReview records one it has. A review refused for the head it read, or one that waits for the
// reviewer's session, is in neither: it is judged again at the head the record holds, and by the
// session the reviewer's claim records, then (reviewToApply). The per-issue
// read (readIssuePullRequest) judges reviews on a goroutine of its own for each issue, so the set
// is kept under readMemoMu rather than by whichever read touched it last.
func (w *workflowRuntime) reviewRefused(id int64) bool {
	w.readMemoMu.Lock()
	defer w.readMemoMu.Unlock()
	return w.refusedReviews[id]
}

func (w *workflowRuntime) refuseReview(id int64) {
	w.readMemoMu.Lock()
	defer w.readMemoMu.Unlock()
	if w.refusedReviews == nil {
		w.refusedReviews = map[int64]bool{}
	}
	w.refusedReviews[id] = true
}
