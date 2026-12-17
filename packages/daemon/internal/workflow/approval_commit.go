package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// liveApproval is the one record of the review decision on pr where s's task stands: the
// reviewer row's decision for the task's own pull request, and pr's own for a pull request the
// issue links (record.PullRequest.ReviewDecision). An entry into reviewing clears both
// (clearHandoff, clearLinkedDecisions), so no round reads an earlier round's decision.
func (e *Engine) liveApproval(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (*record.ReviewDecision, record.PhaseRow, bool, error) {
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return nil, record.PhaseRow{}, false, err
	}
	own, err := e.ownOfTask(ctx, tx, s, pr)
	if err != nil {
		return nil, record.PhaseRow{}, false, err
	}
	if own {
		return row.Decision, row, true, nil
	}
	return pr.ReviewDecision, row, false, nil
}

// ApprovalOf is the live approval of pr where its task stands (liveApproval), nil for none: what a
// read of GitHub's review list matches a dismissal against.
func (e *Engine) ApprovalOf(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (*record.ReviewDecision, error) {
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, pr)
	if err != nil {
		return nil, err
	}
	decision, _, _, err := e.liveApproval(ctx, tx, s, pr)
	return decision, err
}

// storeApproval writes decision as the live record liveApproval reads.
func (e *Engine) storeApproval(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, row record.PhaseRow, own bool, decision record.ReviewDecision) error {
	if own {
		row.Decision = &decision
		return e.store.PutPhase(ctx, tx, row)
	}
	pr.ReviewDecision = &decision
	return e.putPullRequest(ctx, tx, *pr)
}

// approving is decision where it is an approval that has not ended.
func approving(decision *record.ReviewDecision) bool {
	return decision != nil && decision.State == "approved" && decision.EndedReason == ""
}

// decidePastReview takes decision, a deciding review of pr after the review, where the merge still
// needs an approval (approvalCarries). A review given there outside a run of the review step decides
// nothing, except a request for changes, which ends the approval (R13, R27's "A review at the
// merge"): it replaces the live approval and is judged at once (revalidateApproval), so the merger
// hears that no approval stands. An approval given there brings no ended approval back; a run of the
// review step at the merge, which comes with the rerun of a stale step there, would take it.
func (e *Engine) decidePastReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, decision record.ReviewDecision) error {
	if decision.State != "changes_requested" {
		return nil
	}
	live, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil {
		return err
	}
	if live != nil {
		decision.MergeHold = live.MergeHold
	}
	if err := e.storeApproval(ctx, tx, pr, row, own, decision); err != nil {
		return err
	}
	return e.revalidateApproval(ctx, tx, s, pr)
}

func (e *Engine) dismissApproval(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, fact intake.PullRequestReview) error {
	decision, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || !approving(decision) || !dismisses(fact, e.reviewHead(fact), e.byReviewApp(fact.Author), *decision) {
		return err
	}
	ended := *decision
	ended.State, ended.EndedReason = "dismissed", "the approving review was dismissed"
	if err := e.storeApproval(ctx, tx, pr, row, own, ended); err != nil {
		return err
	}
	if s.reviewRoundOpen() {
		return e.reaskRound(ctx, tx, s, pr, *pr, byOtherReview)
	}
	return e.revalidateApproval(ctx, tx, s, pr)
}

// dismisses says whether fact, the dismissal of a review of head, dismisses decision: the review
// the approval records by its id; or, for an approval an earlier release stored with no review id,
// a review of the head it approved by the approver - the review App's own review for the App's
// approval (byApp, whether fact's author is the review App), and for a person's, a review by that
// person where the decision names its login, or by a person, never the App, where it names none.
// Another reviewer's review of the same head dismisses nothing.
func dismisses(fact intake.PullRequestReview, head string, byApp bool, decision record.ReviewDecision) bool {
	if decision.ReviewID != 0 {
		return fact.ID != 0 && fact.ID == decision.ReviewID
	}
	if head == "" || head != decision.Head {
		return false
	}
	if !decision.Person {
		return byApp
	}
	return !byApp && (decision.Login == "" || classify.SameLogin(fact.Author, decision.Login))
}

func (e *Engine) retargetApproval(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, base string) error {
	decision, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || !approving(decision) {
		return err
	}
	ended := *decision
	if ended.Base == "" {
		ended.Base = base
	}
	ended.EndedReason = "the pull request's base changed"
	return e.storeApproval(ctx, tx, pr, row, own, ended)
}

// revalidateApproval judges the live approval of pr past the review, where its merge needs it
// (approvalCarries). One that stands, or is pending (approvalPending), tells the merger so
// (tellApprovalMerge). One that ended holds the merge: the merger is told no approval stands, once
// for each head and cause. An end that changed the task's work (approvalWorkChanged) moves the task
// back to the step of its type that judges it, from its merge too, so the steps after it run again
// at the new head before the merge. An end that changed no work leaves the task where it stands:
// the round is stuck, so the owner is told, once for each head and cause.
func (e *Engine) revalidateApproval(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if pr == nil || pr.State != record.PullRequestOpen || !approvalCarries(s) || s.reviewRoundOpen() {
		return nil
	}
	decision, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || decision == nil || decision.Head == "" {
		return err
	}
	copy := *pr
	copy.ReviewDecision = decision
	if decision.State == "approved" && classify.ApprovalStands(copy, decision.Head) {
		if decision.MergeHold != "" {
			return e.tellApprovalMerge(ctx, tx, s, pr, row, own, *decision, true)
		}
		return nil
	}
	if approvalPending(copy, *decision) {
		return e.tellApprovalMerge(ctx, tx, s, pr, row, own, *decision, false)
	}
	moves, why := approvalWorkChanged(copy, *decision)
	ended := *decision
	if ended.EndedReason == "" {
		ended.EndedReason = why
	}
	// The merger and the owner are told once for each head and cause: the mark names both.
	mark := "ended " + pr.HeadSHA + ": " + ended.EndedReason
	if ended.MergeHold != mark {
		if err := e.tellMerger(ctx, tx, s, fmt.Sprintf("The approval of %s ended: %s. No approval stands at head %s on base %s. Do not merge until the daemon says an approval stands at head %s.",
			decision.Head, ended.EndedReason, pr.HeadSHA, pr.Base, pr.HeadSHA)); err != nil {
			return err
		}
		if !moves {
			if err := e.tellApprovalEnded(ctx, tx, s, pr, decision.Head, ended.EndedReason); err != nil {
				return err
			}
		}
		ended.MergeHold = mark
	}
	if err := e.storeApproval(ctx, tx, pr, row, own, ended); err != nil {
		return err
	}
	if !moves {
		return nil
	}
	place, found := approvalReturn(s.walk, decision.State == "changes_requested")
	if !found {
		return nil
	}
	return e.transition(ctx, tx, s, TriggerBackward, place, row, pr,
		fmt.Sprintf("The approval of %s ended: %s. Approve head %s on base %s before merging.", decision.Head, ended.EndedReason, pr.HeadSHA, pr.Base))
}

// approvalPending says whether decision, the live approval of pr (whose ReviewDecision it is),
// is pending at pr's head rather than ended: an approval on pr's base, a push on its way to replace
// that head (classify.CodeOnItsWay), or a forward read of the move from the approved head still on
// its way (classify.ApprovalSetAside) or not yet queued (readMissing). The merge waits on it, and
// the merger's task and messages say so; revalidateApproval and the merger's start text
// (pullRequestPart) judge it the same way.
func approvalPending(pr record.PullRequest, decision record.ReviewDecision) bool {
	return approving(&decision) && (decision.Base == "" || decision.Base == pr.Base) &&
		(classify.CodeOnItsWay(pr) || !classify.ApprovalSetAside(pr, decision.Head) || readMissing(pr, decision.Head))
}

// tellApprovalEnded tells the owner of s's task that the approval of reviewed ended for why, with
// no change of the work, while the task stands past its review, so the round is stuck at pr's
// head (R27's "A stuck round"): the merge waits for a reviewer's approval of that head, which only
// the owner can now bring about. revalidateApproval's mark sends it once for each head and cause.
func (e *Engine) tellApprovalEnded(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reviewed, why string) error {
	return e.notice(ctx, tx, s.issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: s.at(),
		Summary: "the approval of " + reviewed + " ended",
		Reason: fmt.Sprintf("The approval of %s on %s ended: %s. No approval stands at head %s, so the merge waits; the work did not change, so nothing moves back. Only a new run of the review step can approve head %s: return the task to that step.",
			reviewed, prName(pr.Repo, pr.Number), why, pr.HeadSHA, pr.HeadSHA)})
}

// approvalWorkChanged says whether an ended approval of pr, decision, ended because the task's work
// changed, and why it ended: a request for changes, a commit by the approver, or commits
// that Dispatch read as more than a merge of the base, a rebase onto a new base among them (it does
// not descend from the approved head). A dismissal and a change of the base branch alone change no
// work; nor does a move no answered read speaks of yet (readMissing), nor a comparison Dispatch could
// not read, which is read again while the approval reads pending (classify's carryPending,
// forwardMergeComputed).
func approvalWorkChanged(pr record.PullRequest, decision record.ReviewDecision) (bool, string) {
	read := classify.ForwardReadOf(pr, decision.Head)
	switch {
	case decision.State == "changes_requested":
		return true, "a reviewer requested changes"
	case decision.Head != pr.HeadSHA && classify.ApproverPushed(pr, decision.Head):
		return true, "the approver pushed a commit since its approval"
	case read != nil && read.Answer != nil && read.Answer.Read && !read.Answer.Carries():
		return true, fmt.Sprintf("the commits since it do more than merge %s", pr.Base)
	}
	return false, "the head is not approved"
}

// readMissing says whether pr's head moved off reviewed with no forward read of that move recorded
// (classify.ForwardReadOf) where one can be made: the read is queued with the move
// (readForwardMerge), so until it is, the approval of reviewed reads pending, as while its answer is
// on its way, and the merge waits. A pull request that names no base reads nothing, so no read is
// on its way, and the approval is judged without one.
func readMissing(pr record.PullRequest, reviewed string) bool {
	return reviewed != pr.HeadSHA && pr.Base != "" && classify.ForwardReadOf(pr, reviewed) == nil
}

// approvalReturn is the step an ended approval's change of the work moves s's task back to: for a
// request for changes, the step of the type implementation, or else the first step that attests
// (testing, then review); for any other change, the testing step, or else the review step.
func approvalReturn(w Walk, changes bool) (record.TaskPlace, bool) {
	types := []plan.Type{plan.TypeTesting, plan.TypeReview}
	if changes {
		types = append([]plan.Type{plan.TypeImplementation}, types...)
	}
	for _, t := range types {
		for i, step := range w.Steps {
			if step.Type == t {
				return record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}, true
			}
		}
	}
	return record.TaskPlace{}, false
}

// tellMerger sends body to the merger of s's task while it stands in merging.
func (e *Engine) tellMerger(ctx context.Context, tx pgx.Tx, s TaskScope, body string) error {
	if s.at() != phase.Merging {
		return nil
	}
	worker, err := e.taskWorkerOf(ctx, tx, s, claim.RoleMerger)
	if err != nil || worker == "" {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, record.RoleMessage{Role: string(worker), Body: body})
}

func (e *Engine) tellApprovalMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, row record.PhaseRow, own bool, decision record.ReviewDecision, stands bool) error {
	mark := pr.HeadSHA
	body := fmt.Sprintf("The approval of %s is pending at head %s. Do not merge %s. Wait until the daemon says the approval stands at this head.", decision.Head, pr.HeadSHA, prName(pr.Repo, pr.Number))
	if stands {
		mark = ""
		body = fmt.Sprintf("The approval of %s stands at head %s after the forward-merge comparison passed. Merge only head %s once its required checks pass.", decision.Head, pr.HeadSHA, pr.HeadSHA)
		if decision.Head == pr.HeadSHA {
			body = fmt.Sprintf("The approval of %s stands. Merge only head %s once its required checks pass.", decision.Head, pr.HeadSHA)
		}
	}
	if decision.MergeHold == mark {
		return nil
	}
	if err := e.tellMerger(ctx, tx, s, body); err != nil {
		return err
	}
	decision.MergeHold = mark
	return e.storeApproval(ctx, tx, pr, row, own, decision)
}
