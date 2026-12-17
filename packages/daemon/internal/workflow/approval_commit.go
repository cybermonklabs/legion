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

// approving is decision where it is an approval that is yes (classify.Approved).
func approving(decision *record.ReviewDecision) bool {
	return classify.Approved(decision)
}

// noWithoutChange is decision where it is an approval a reset that changed no work set to no (a
// dismissal, approvalWorkChanged): a later commit is still judged (the owner's ruling of
// 2026-12-18), and a judgement that it is no forward merge of main is the change of the work.
func noWithoutChange(decision *record.ReviewDecision) bool {
	return decision != nil && decision.Head != "" && decision.EndedReason != "" && !approvalWorkChanged(*decision)
}

// The resets that set an approval to no when they happen (spec v129 R13, and the owner's answer of
// 2026-12-19), each the reason the record keeps (record.ReviewDecision.EndedReason): a move of the
// head that is not a forward merge of main, the approver's own commit, a dismissal and a later
// request for changes. A change of the base branch resets nothing. A dismissal changes no work;
// every other reset does (approvalWorkChanged).
const (
	resetDismissed = "the approving review was dismissed"
	resetChanges   = "a reviewer requested changes"
	resetApprover  = "the approver pushed a commit since its approval"
)

// resetNotForward is the reset of a move to head that is not a forward merge of main
// (classify.ForwardMerge): a rebase, a plain commit, a merge of another branch, or new commits
// beside a merge.
func resetNotForward(head string) string {
	return fmt.Sprintf("the move to %s is not a forward merge of main", head)
}

// resetEarlier is the reset of an approval given of head while the pull request stood at current:
// the review read code the branch no longer holds.
func resetEarlier(head, current string) string {
	return fmt.Sprintf("it approves %s, not the head %s", head, current)
}

// resetApproval sets the live approval of pr to no for reason, where it is yes, and says whether it
// did: the reset happens when its event does, and nothing later reads the approval back.
func (e *Engine) resetApproval(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reason string) (bool, error) {
	decision, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || !approving(decision) {
		return false, err
	}
	ended := *decision
	ended.EndedReason = reason
	return true, e.storeApproval(ctx, tx, pr, row, own, ended)
}

// resetForMore records that a move since the approved head is not a forward merge of main: an
// approval that is yes is set to no for reason, and one a reset that changes no work (a dismissal)
// set to no now names the change of the work instead, so the task returns to the step of its type
// that judges it (approvalWorkChanged). The move was owed while the approval was yes or no by that
// reset (moveReadOwed), so its judgement is the judgement of that move.
func (e *Engine) resetForMore(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reason string) error {
	decision, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || !approving(decision) && !noWithoutChange(decision) {
		return err
	}
	ended := *decision
	ended.EndedReason = reason
	return e.storeApproval(ctx, tx, pr, row, own, ended)
}

// judgeMove makes the one reset a move of pr's head from before makes at the move itself: the
// approver's own commit (classify.ApproverPushed). The merge-state read judges every other move
// (oweMoveRead, classify.ForwardMerge) by walking its commits against main, and a move that is not
// a forward merge of main resets the approval when its judgement arrives (judgeMoveReads).
func (e *Engine) judgeMove(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, before string) error {
	if before == "" || before == pr.HeadSHA {
		return nil
	}
	decision, _, _, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || !approving(decision) {
		return err
	}
	judged := *pr
	judged.ReviewDecision = decision
	if !classify.ApproverPushed(judged, before) {
		return nil
	}
	_, err = e.resetApproval(ctx, tx, s, pr, resetApprover)
	return err
}

// decidePastReview takes decision, a deciding review of pr after the review, where the merge still
// needs an approval (approvalCarries). A review given there outside a run of the review step decides
// nothing, except a request for changes, which is a reset (R13, R27's "A review at the merge"): it
// replaces the live approval and is judged at once (revalidateApproval), so the merger hears that
// no approval stands. An approval given there sets nothing to yes; a run of the review step at the
// merge, which comes with the rerun of a stale step there, would.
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
	decision.EndedReason = resetChanges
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
	ended.State, ended.EndedReason = "dismissed", resetDismissed
	prior, priorRow := *pr, row
	if err := e.storeApproval(ctx, tx, pr, row, own, ended); err != nil {
		return err
	}
	if s.reviewRoundOpen() {
		// The round's baseline is the approval as it stood before the dismissal, so the stuck round
		// the dismissal leaves is told (reaskRoundSince).
		var before *record.PhaseRow
		if own {
			before = &priorRow
		}
		return e.reaskRoundSince(ctx, tx, s, pr, prior, before, byOtherReview)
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

// revalidateApproval judges the live approval of pr past the review, where its merge needs it
// (approvalCarries). One that is yes and stands lets the merger merge; one that is yes while the
// merge waits (classify.ApprovalWaits) holds the merge, and the merger is told each (tellApprovalMerge).
// One that is yes at a move that is not a forward merge of main is set to no here too, where the
// judgement came before this release recorded the reset at its arrival. One that is no holds the merge:
// the merger is told no approval stands, once for each head and cause. A reset that changed the
// task's work (approvalWorkChanged) moves the task back to the step of its type that judges it, from
// its merge too, so the steps after it run again at the new head before the merge. One that changed
// no work leaves the task where it stands: the round is stuck, so the owner is told, once for each
// head and cause.
func (e *Engine) revalidateApproval(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if pr == nil || pr.State != record.PullRequestOpen || !approvalCarries(s) || s.reviewRoundOpen() {
		return nil
	}
	decision, row, own, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || decision == nil || decision.Head == "" {
		return err
	}
	judged := *pr
	judged.ReviewDecision = decision
	ended := *decision
	switch {
	case approving(decision) && classify.ApprovalStands(judged):
		if decision.MergeHold != "" {
			return e.tellApprovalMerge(ctx, tx, s, pr, row, own, *decision, true)
		}
		return nil
	case approving(decision) && classify.ApprovalWaits(judged):
		return e.tellApprovalMerge(ctx, tx, s, pr, row, own, *decision, false)
	case approving(decision):
		ended.EndedReason = resetNotForward(pr.HeadSHA)
	case ended.EndedReason == "" && ended.State == "changes_requested":
		ended.EndedReason = resetChanges
	case ended.EndedReason == "":
		return nil
	}
	moves := approvalWorkChanged(ended)
	// The merger and the owner are told once for each head and cause: the mark names both.
	mark := "ended " + pr.HeadSHA + ": " + ended.EndedReason
	if ended.MergeHold != mark {
		if err := e.tellMerger(ctx, tx, s, fmt.Sprintf("The approval of %s is no: %s. No approval stands at head %s on base %s. Do not merge until the daemon says an approval stands at head %s.",
			prName(pr.Repo, pr.Number), ended.EndedReason, pr.HeadSHA, pr.Base, pr.HeadSHA)); err != nil {
			return err
		}
		if !moves {
			if err := e.tellApprovalEnded(ctx, tx, s, pr, ended.EndedReason); err != nil {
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
	place, found := approvalReturn(s.walk, ended.State == "changes_requested")
	if !found {
		return nil
	}
	return e.transition(ctx, tx, s, TriggerBackward, place, row, pr,
		fmt.Sprintf("The approval of %s is no: %s. Approve head %s on base %s before merging.", prName(pr.Repo, pr.Number), ended.EndedReason, pr.HeadSHA, pr.Base))
}

// tellApprovalEnded tells the owner of s's task that the approval of pr was set to no for why, with
// no change of the work, while the task stands past its review, so the round is stuck at pr's head
// (R27's "A stuck round"): the merge waits for a reviewer's approval of that head, which only the
// owner can now bring about. revalidateApproval's mark sends it once for each head and cause.
func (e *Engine) tellApprovalEnded(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, why string) error {
	return e.notice(ctx, tx, s.issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: s.at(),
		Summary: "the approval of " + prName(pr.Repo, pr.Number) + " is no",
		Reason: fmt.Sprintf("The approval of %s is no: %s. No approval stands at head %s, so the merge waits; the work did not change, so nothing moves back. Only a new run of the review step can approve head %s: return the task to that step.",
			prName(pr.Repo, pr.Number), why, pr.HeadSHA, pr.HeadSHA)})
}

// approvalWorkChanged says whether the reset that set decision to no changed the task's work: every
// reset does but a dismissal.
func approvalWorkChanged(decision record.ReviewDecision) bool {
	return decision.State == "changes_requested" || decision.EndedReason != resetDismissed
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

// tellApprovalMerge tells the merger of s's task what the approval of pr, decision, which is yes,
// lets it do at pr's head: merge once the required checks pass where it stands, and wait where the
// merge waits on the judgement of a move since the approved head or a push on its way (classify.ApprovalWaits).
// decision.MergeHold marks the hold the merger was told, so each is told once.
func (e *Engine) tellApprovalMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, row record.PhaseRow, own bool, decision record.ReviewDecision, stands bool) error {
	mark := pr.HeadSHA
	body := fmt.Sprintf("The approval of %s is yes, and its merge waits on the daemon's read of the move to head %s. Do not merge it until the daemon says it may merge head %s.",
		prName(pr.Repo, pr.Number), pr.HeadSHA, pr.HeadSHA)
	if stands {
		mark = ""
		body = fmt.Sprintf("The approval of %s stands. Merge only head %s once its required checks pass.", prName(pr.Repo, pr.Number), pr.HeadSHA)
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
